package model

import (
	"context"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTeamBindingSettlementAndDelegation(t *testing.T) {
	t.Setenv("CRYPTO_SECRET", "test-secret-for-team-binding-only")
	require.NoError(t, DB.AutoMigrate(&TeamBinding{}, &TeamProject{}, &TeamMember{}, &TeamOperation{}, &TeamDelegation{}, &TeamCall{}))
	ctx := context.Background()
	payer := User{Username: uuid.NewString()[:12], Quota: 1000, Status: common.UserStatusEnabled, AffCode: "team-payer"}
	require.NoError(t, DB.Create(&payer).Error)
	binding, err := CreateTeamBinding(ctx, payer.Id, "source", payer.Username, "bind")
	require.NoError(t, err)
	replay, err := CreateTeamBinding(ctx, payer.Id, "source", payer.Username, "bind")
	require.NoError(t, err)
	assert.Equal(t, binding.ID, replay.ID)
	bindings, err := ListPayerTeamBindings(ctx, payer.Id)
	require.NoError(t, err)
	require.Len(t, bindings, 1)
	assert.Equal(t, binding.ID, bindings[0].ID)
	_, err = CreateTeamBinding(ctx, payer.Id, "source", "other", "bind")
	require.ErrorIs(t, err, ErrTeamReplay)

	_, err = PutTeamLimit(ctx, binding, "p", "", "project", TeamLimitChange{LimitQuota: 800, Status: TeamActive, ActorID: "admin"})
	require.NoError(t, err)
	_, err = PutTeamLimit(ctx, binding, "p", "m", "member", TeamLimitChange{LimitQuota: 300, Status: TeamActive, ActorID: "admin"})
	require.NoError(t, err)
	key, _, err := IssueTeamCredential(ctx, binding, "p", "m", "delegation", "admin")
	require.NoError(t, err)
	grant, err := FindTeamGrant(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, "admin", grant.ActorID)
	call := TeamCall{ID: uuid.NewString(), RequestID: "request1"}
	require.NoError(t, ReserveTeamCall(ctx, grant, &call, 200))
	_, err = FindTeamGrant(ctx, key)
	require.ErrorIs(t, err, ErrTeamCredential)
	settlementGrant, err := FindTeamSettlementGrant(ctx, key)
	require.NoError(t, err)
	_, err = FindTeamCall(ctx, settlementGrant, "", "request1")
	require.NoError(t, err)
	duplicate := TeamCall{ID: uuid.NewString(), RequestID: "request2"}
	require.ErrorIs(t, ReserveTeamCall(ctx, grant, &duplicate, 50), ErrTeamCredential)
	pending, err := GetTeamSummary(ctx, binding, "p", "m")
	require.NoError(t, err)
	assert.EqualValues(t, 800, pending.BalanceQuota)
	assert.EqualValues(t, 200, pending.ReservedQuota)
	assert.EqualValues(t, 100, pending.AvailableQuota)

	require.NoError(t, FinishTeamCall(ctx, payer.Id, call.ID, 100, false))
	require.NoError(t, FinishTeamCall(ctx, payer.Id, call.ID, 100, false))
	final, err := GetTeamSummary(ctx, binding, "p", "m")
	require.NoError(t, err)
	assert.EqualValues(t, 900, final.BalanceQuota)
	assert.EqualValues(t, 100, final.UsedQuota)
	assert.EqualValues(t, 200, final.AvailableQuota)
	entry, err := FindTeamCall(ctx, grant, "", "request1")
	require.NoError(t, err)
	assert.Equal(t, TeamCallSettled, entry.Status)
	assert.Equal(t, "m", entry.MemberID)
	assert.Equal(t, "admin", entry.ActorID)
	other := TeamCall{ID: uuid.NewString(), RequestID: "unrelated"}
	memberKey, _, err := IssueTeamCredential(ctx, binding, "p", "m", "member-key", "")
	require.NoError(t, err)
	memberGrant, err := FindTeamGrant(ctx, memberKey)
	require.NoError(t, err)
	require.NoError(t, ReserveTeamCall(ctx, memberGrant, &other, 50))
	_, err = FindTeamCall(ctx, settlementGrant, "", other.RequestID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = RefundSettledTeamCall(ctx, payer.Id, binding.ID, other.ID, "pending-refund", 50)
	require.ErrorIs(t, err, ErrTeamRefundConflict)
	task := Task{TaskID: "task_" + other.ID, UserId: payer.Id, Status: TaskStatusSubmitted, Quota: 50}
	task.PrivateData.TeamCallID = other.ID
	require.NoError(t, task.InsertWithTeamCall(ctx, other))
	task.Status = TaskStatusSuccess
	won, err := task.FinalizeTeamTask(ctx, TaskStatusSubmitted, 50)
	require.NoError(t, err)
	require.True(t, won)
	foreign := User{Username: uuid.NewString()[:12], Status: common.UserStatusEnabled, AffCode: "team-foreign"}
	require.NoError(t, DB.Create(&foreign).Error)
	_, err = RefundSettledTeamCall(ctx, foreign.Id, binding.ID, other.ID, "foreign-payer", 50)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	refund, err := RefundSettledTeamCall(ctx, payer.Id, binding.ID, other.ID, "refund", 50)
	require.NoError(t, err)
	assert.EqualValues(t, 50, refund.ChargeRefundedQuota)
	assert.Equal(t, TeamCallRefunded, refund.Status)
	assert.Zero(t, refund.UsedQuota)
	_, err = RefundSettledTeamCall(ctx, payer.Id, binding.ID, other.ID, "refund", 50)
	require.NoError(t, err)
	_, err = RefundSettledTeamCall(ctx, payer.Id, binding.ID, other.ID, "refund", 49)
	require.ErrorIs(t, err, ErrTeamReplay)
	_, err = RefundSettledTeamCall(ctx, payer.Id, binding.ID, other.ID, "new-key", 50)
	require.NoError(t, err)
	_, err = RefundSettledTeamCall(ctx, payer.Id, binding.ID, other.ID, "excess-refund", 51)
	require.ErrorIs(t, err, ErrTeamRefundConflict)
	final, err = GetTeamSummary(ctx, binding, "p", "m")
	require.NoError(t, err)
	assert.EqualValues(t, 900, final.BalanceQuota)
	assert.EqualValues(t, 100, final.UsedQuota)

	require.NoError(t, DB.Model(&payer).UpdateColumn("quota", 1).Error)
	debtCall := TeamCall{ID: uuid.NewString(), RequestID: "debt"}
	require.NoError(t, ReserveTeamCall(ctx, memberGrant, &debtCall, 1))
	zero := TeamCall{ID: uuid.NewString(), RequestID: "zero"}
	require.ErrorIs(t, ReserveTeamCall(ctx, memberGrant, &zero, 0), ErrTeamBalance)
	require.NoError(t, FinishTeamCall(ctx, payer.Id, debtCall.ID, 2, false))
	require.NoError(t, DB.First(&payer, payer.Id).Error)
	assert.Equal(t, -1, payer.Quota)
	require.ErrorIs(t, ReserveTeamCall(ctx, memberGrant, &zero, 0), ErrTeamBalance)

	expiredAt := common.GetTimestamp() - TeamDelegationSettlementWindowSeconds - 1
	require.NoError(t, DB.Model(&TeamDelegation{}).Where("id = ?", grant.DelegationID).UpdateColumn("expires_at", expiredAt).Error)
	_, err = FindTeamSettlementGrant(ctx, key)
	require.ErrorIs(t, err, ErrTeamCredential)
}
