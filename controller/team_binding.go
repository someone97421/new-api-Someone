package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const bindingContextKey = "team_binding"

type teamBindingSummary struct {
	model.TeamBinding
	model.TeamSummary
}

func teamResponse(c *gin.Context, data any, err error) {
	c.Header("Cache-Control", "no-store")
	if err == nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": data})
		return
	}
	status, code := http.StatusInternalServerError, "team_operation_failed"
	switch {
	case errors.Is(err, errTeamInput):
		status, code = http.StatusBadRequest, err.Error()
	case errors.Is(err, model.ErrTeamCredential):
		status, code = http.StatusUnauthorized, err.Error()
	case errors.Is(err, model.ErrTeamInactive):
		status, code = http.StatusForbidden, err.Error()
	case errors.Is(err, model.ErrTeamConflict), errors.Is(err, model.ErrTeamReplay), errors.Is(err, model.ErrTeamRefundConflict):
		status, code = http.StatusConflict, err.Error()
	case errors.Is(err, gorm.ErrRecordNotFound):
		status, code = http.StatusNotFound, "team_record_not_found"
	case errors.Is(err, model.ErrTeamSecret):
		status, code = http.StatusServiceUnavailable, err.Error()
	default:
		common.SysError(common.LogText("Team operation failed: %v", err))
	}
	c.AbortWithStatusJSON(status, gin.H{"success": false, "message": code, "code": code})
}

var errTeamInput = errors.New("invalid_team_request")

func teamBearer(c *gin.Context) string {
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

func teamWriteKey(c *gin.Context) string {
	keys := c.Request.Header.Values("Idempotency-Key")
	if len(keys) != 1 || keys[0] == "" || !common.ValidProjectID(keys[0]) {
		return ""
	}
	return keys[0]
}

func CreateTeamBinding(c *gin.Context) {
	var body struct {
		Source string `json:"source_instance_id"`
		Parent string `json:"parent_id"`
		Payer  int    `json:"payer_user_id"`
	}
	key := teamWriteKey(c)
	if teamBearer(c) == "" {
		teamResponse(c, nil, model.ErrTeamCredential)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if c.ShouldBindJSON(&body) != nil || body.Payer <= 0 || key == "" || body.Source == "" || body.Parent == "" || !common.ValidProjectID(body.Source) || !common.ValidProjectID(body.Parent) {
		teamResponse(c, nil, errTeamInput)
		return
	}
	if c.GetInt("id") != body.Payer {
		teamResponse(c, nil, model.ErrTeamInactive)
		return
	}
	ctx := c.Request.Context()
	binding, err := model.CreateTeamBinding(ctx, body.Payer, body.Source, body.Parent, key)
	if err != nil {
		teamResponse(c, nil, err)
		return
	}
	secret, err := model.TeamCredential(model.TeamManagementPrefix, binding.ID)
	if err != nil {
		teamResponse(c, nil, err)
		return
	}
	summary, err := model.GetTeamSummary(ctx, binding, "", "")
	teamResponse(c, struct {
		teamBindingSummary
		ManagementToken string `json:"management_token"`
	}{teamBindingSummary{binding, summary}, secret}, err)
}

func ListTeamBindings(c *gin.Context) {
	ctx := c.Request.Context()
	bindings, err := model.ListPayerTeamBindings(ctx, c.GetInt("id"))
	if err != nil {
		teamResponse(c, nil, err)
		return
	}
	result := make([]teamBindingSummary, 0, len(bindings))
	for _, binding := range bindings {
		summary, err := model.GetTeamSummary(ctx, binding, "", "")
		if err != nil {
			teamResponse(c, nil, err)
			return
		}
		result = append(result, teamBindingSummary{binding, summary})
	}
	teamResponse(c, result, nil)
}

func TeamBindingAuth(c *gin.Context) {
	b, err := model.FindTeamBinding(c.Request.Context(), c.Param("binding_id"), teamBearer(c))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = model.ErrTeamCredential
	}
	if err != nil {
		teamResponse(c, nil, err)
		return
	}
	if !common.ValidProjectID(c.Param("project_id")) || !common.ValidProjectID(c.Param("member_id")) {
		teamResponse(c, nil, errTeamInput)
		return
	}
	c.Set(bindingContextKey, b)
	c.Next()
}

func GetTeamBindingSummary(c *gin.Context) {
	b := c.MustGet(bindingContextKey).(model.TeamBinding)
	s, err := model.GetTeamSummary(c.Request.Context(), b, c.Param("project_id"), c.Param("member_id"))
	if c.Param("project_id") == "" {
		teamResponse(c, teamBindingSummary{b, s}, err)
		return
	}
	teamResponse(c, s, err)
}

func PutTeamBindingLimit(c *gin.Context) {
	b := c.MustGet(bindingContextKey).(model.TeamBinding)
	var body struct {
		LimitQuota *int64 `json:"limit_quota"`
		Status     string `json:"status"`
		ActorID    string `json:"actor_id"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	key, member := teamWriteKey(c), c.Param("member_id")
	if c.ShouldBindJSON(&body) != nil || body.LimitQuota == nil || *body.LimitQuota < 0 || *body.LimitQuota > common.MaxWalletQuota || body.ActorID == "" || !common.ValidProjectID(body.ActorID) || key == "" {
		teamResponse(c, nil, errTeamInput)
		return
	}
	if body.Status == "" && member == "" {
		body.Status = model.TeamActive
	}
	if body.Status != model.TeamActive && body.Status != model.TeamDisabled {
		teamResponse(c, nil, errTeamInput)
		return
	}
	s, err := model.PutTeamLimit(c.Request.Context(), b, c.Param("project_id"), member, key, model.TeamLimitChange{LimitQuota: *body.LimitQuota, Status: body.Status, ActorID: body.ActorID})
	teamResponse(c, s, err)
}

func GetTeamMemberKey(c *gin.Context)    { issueTeamKey(c, false) }
func IssueTeamDelegation(c *gin.Context) { issueTeamKey(c, true) }

func issueTeamKey(c *gin.Context, delegated bool) {
	key := teamWriteKey(c)
	var body struct {
		ActorID string `json:"actor_id"`
	}
	if delegated {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		if c.ShouldBindJSON(&body) != nil || body.ActorID == "" || !common.ValidProjectID(body.ActorID) {
			teamResponse(c, nil, errTeamInput)
			return
		}
	}
	if key == "" {
		teamResponse(c, nil, errTeamInput)
		return
	}
	b := c.MustGet(bindingContextKey).(model.TeamBinding)
	raw, expires, err := model.IssueTeamCredential(c.Request.Context(), b, c.Param("project_id"), c.Param("member_id"), key, body.ActorID)
	teamResponse(c, gin.H{"key": raw, "expires_at": expires}, err)
}

func ListTeamProjectMembers(c *gin.Context) {
	b := c.MustGet(bindingContextKey).(model.TeamBinding)
	after, err := strconv.Atoi(c.DefaultQuery("after", "0"))
	if err != nil || after < 0 {
		teamResponse(c, nil, errTeamInput)
		return
	}
	rows, err := model.ListTeamMembers(c.Request.Context(), b, c.Param("project_id"), after, 100)
	teamResponse(c, rows, err)
}

func ListTeamBindingCalls(c *gin.Context) {
	b := c.MustGet(bindingContextKey).(model.TeamBinding)
	before := c.Query("before")
	if before != "" && !common.ValidProjectID(before) {
		teamResponse(c, nil, errTeamInput)
		return
	}
	rows, err := model.ListTeamCalls(c.Request.Context(), b, c.Param("project_id"), c.Param("member_id"), c.Param("call_id"), before, 100)
	if c.Param("call_id") != "" && err == nil {
		if len(rows) == 0 {
			teamResponse(c, nil, gorm.ErrRecordNotFound)
			return
		}
		teamResponse(c, rows[0], nil)
		return
	}
	teamResponse(c, rows, err)
}

func TeamTokenUsage(c *gin.Context) bool {
	grant, ok := common.GetContextKeyType[model.TeamGrant](c, model.TeamGrantContextKey)
	if !ok {
		return false
	}
	s, err := model.GetTeamSummary(c.Request.Context(), grant.Binding, grant.Project.ProjectID, grant.Member.MemberID)
	teamResponse(c, struct {
		model.TeamSummary
		Object         string `json:"object"`
		Team           bool   `json:"team"`
		BindingID      string `json:"binding_id"`
		ProjectID      string `json:"project_id"`
		MemberID       string `json:"member_id"`
		ActorID        string `json:"actor_id"`
		TotalAvailable int64  `json:"total_available"`
		TotalGranted   int64  `json:"total_granted"`
		TotalUsed      int64  `json:"total_used"`
	}{s, "token_usage", true, grant.Binding.ID, grant.Project.ProjectID, grant.Member.MemberID, grant.ActorID, s.AvailableQuota, s.LimitQuota, s.UsedQuota}, err)
	return true
}

func GetTeamTokenSettlement(c *gin.Context) {
	grant, ok := common.GetContextKeyType[model.TeamGrant](c, model.TeamGrantContextKey)
	if !ok {
		teamResponse(c, nil, model.ErrTeamCredential)
		return
	}
	taskID, requestID := c.Query("task_id"), c.Query("request_id")
	if (taskID == "") == (requestID == "") || !common.ValidProjectID(taskID) || !common.ValidProjectID(requestID) {
		teamResponse(c, nil, errTeamInput)
		return
	}
	call, err := model.FindTeamCall(c.Request.Context(), grant, taskID, requestID)
	settlement := "final"
	if call.Status == model.TeamCallReserved {
		settlement = "pending"
	}
	teamResponse(c, gin.H{"settlement": settlement, "quota": call.UsedQuota, "unit": "quota", "charge_refunded_quota": call.ChargeRefundedQuota}, err)
}

func RefundTeamBindingCall(c *gin.Context) {
	if teamBearer(c) == "" {
		teamResponse(c, nil, model.ErrTeamCredential)
		return
	}
	bindingID, bindingErr := uuid.Parse(c.Param("binding_id"))
	callID, callErr := uuid.Parse(c.Param("call_id"))
	key := teamWriteKey(c)
	var body struct {
		RefundedQuota int64 `json:"refunded_quota"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if bindingErr != nil || callErr != nil || key == "" || c.ShouldBindJSON(&body) != nil || body.RefundedQuota <= 0 || body.RefundedQuota > common.MaxQuota {
		teamResponse(c, nil, errTeamInput)
		return
	}
	call, err := model.RefundSettledTeamCall(c.Request.Context(), c.GetInt("id"), bindingID.String(), callID.String(), key, body.RefundedQuota)
	teamResponse(c, call, err)
}
