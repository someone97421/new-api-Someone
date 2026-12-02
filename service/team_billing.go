package service

import (
	"context"
	"errors"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const BillingSourceTeam = "team"

type teamBilling struct {
	ctx      context.Context
	grant    model.TeamGrant
	call     model.TeamCall
	terminal bool
}

func preConsumeTeamBilling(c *gin.Context, info *relaycommon.RelayInfo, grant model.TeamGrant, quota int) *types.NewAPIError {
	session := &teamBilling{ctx: c.Request.Context(), grant: grant, call: model.TeamCall{ID: uuid.NewString(), RequestID: info.RequestId}}
	if err := session.ReserveBeforeSubmit(quota); err != nil {
		var apiErr *types.NewAPIError
		if errors.As(err, &apiErr) {
			return apiErr
		}
		return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
	}
	info.Billing, info.BillingSource, info.ProjectId = session, BillingSourceTeam, grant.Project.ProjectID
	info.FinalPreConsumedQuota = quota
	return nil
}

func (s *teamBilling) GetPreConsumedQuota() int { return int(s.call.ReservedQuota) }
func (s *teamBilling) NeedsRefund() bool        { return !s.terminal }
func (s *teamBilling) Reserve(quota int) error  { return s.ReserveBeforeSubmit(quota) }
func (s *teamBilling) ReserveBeforeSubmit(quota int) error {
	if err := model.ReserveTeamCall(s.ctx, s.grant, &s.call, quota); err != nil {
		switch {
		case errors.Is(err, model.ErrTeamBalance), errors.Is(err, model.ErrTeamProjectLimit), errors.Is(err, model.ErrTeamMemberLimit), errors.Is(err, model.ErrTeamInactive), errors.Is(err, model.ErrTeamCredential):
			return types.NewErrorWithStatusCode(err, types.ErrorCode(err.Error()), http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		default:
			return err
		}
	}
	return nil
}
func (s *teamBilling) Settle(actual int) error {
	s.terminal = true
	return model.FinishTeamCall(context.WithoutCancel(s.ctx), s.call.PayerUserID, s.call.ID, actual, false)
}
func (s *teamBilling) Refund(c *gin.Context) {
	if s.terminal {
		return
	}
	if err := model.FinishTeamCall(context.WithoutCancel(s.ctx), s.call.PayerUserID, s.call.ID, 0, true); err != nil {
		logger.LogError(c, common.LogText("team refund failed for call %s: %v", s.call.ID, err))
		return
	}
	s.terminal = true
}

func PersistRelayTask(c *gin.Context, info *relaycommon.RelayInfo, task *model.Task, omitColumns ...string) error {
	billing, ok := info.Billing.(*teamBilling)
	if !ok {
		return task.InsertWithContext(c.Request.Context(), omitColumns...)
	}
	task.PrivateData.TeamCallID = billing.call.ID
	return task.InsertWithTeamCall(c.Request.Context(), billing.call, omitColumns...)
}

func finishTeamTask(ctx context.Context, task *model.Task, actual int, refund bool) bool {
	if err := model.FinishTeamCall(context.WithoutCancel(ctx), task.UserId, task.PrivateData.TeamCallID, actual, refund); err != nil {
		logger.LogError(ctx, common.LogText("team settlement failed for task %s: %v", task.TaskID, err))
		return false
	}
	task.Quota = actual
	return true
}

func SettleSubmittedTask(c *gin.Context, info *relaycommon.RelayInfo, task *model.Task) error {
	if task.PrivateData.TeamCallID != "" {
		return nil
	}
	return SettleBilling(c, info, task.Quota)
}

func updatePolledTask(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, from model.TaskStatus, usage *relaycommon.TaskInfo) (bool, error) {
	if task.PrivateData.TeamCallID == "" || task.Status != model.TaskStatusSuccess && task.Status != model.TaskStatusFailure {
		return task.UpdateWithStatus(from)
	}
	if task.Status == model.TaskStatusFailure {
		return task.FinalizeTeamTask(ctx, from, 0)
	}
	actual := task.Quota
	applyTaskCompletionUsage(ctx, adaptor, task, usage, func(_ context.Context, _ *model.Task, quota int, _ *common.Message, clamps ...*common.QuotaClamp) {
		actual = quota
		for _, clamp := range clamps {
			if clamp != nil {
				logger.LogWarn(ctx, common.LogText("team task %s quota was clamped: %+v", task.TaskID, clamp))
			}
		}
	})
	return task.FinalizeTeamTask(ctx, from, actual)
}
