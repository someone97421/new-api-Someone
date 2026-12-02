package model

import (
	"context"
	"errors"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const (
	TeamCallReserved    = "reserved"
	TeamCallSettled     = "settled"
	TeamCallRefunded    = "refunded"
	TeamGrantContextKey = "team_grant"
)

type TeamCall struct {
	ID                  string  `gorm:"size:36;primaryKey" json:"call_id"`
	RequestID           string  `gorm:"size:128;index;not null" json:"request_id"`
	BindingID           string  `gorm:"size:36;index;not null" json:"binding_id"`
	ProjectKey          string  `gorm:"size:64;index;not null" json:"-"`
	ProjectID           string  `gorm:"size:128;not null" json:"project_id"`
	MemberTokenID       int     `gorm:"index;not null" json:"token_id"`
	MemberID            string  `gorm:"size:128;not null" json:"member_id"`
	ActorID             string  `gorm:"size:128;not null" json:"actor_id"`
	DelegationID        *string `gorm:"size:36;uniqueIndex" json:"-"`
	PayerUserID         int     `gorm:"not null" json:"payer_user_id"`
	TaskID              string  `gorm:"size:128;index;not null" json:"task_id,omitempty"`
	Status              string  `gorm:"size:12;index;not null" json:"status"`
	ReservedQuota       int64   `gorm:"not null" json:"reserved_quota"`
	UsedQuota           int64   `gorm:"not null" json:"used_quota"`
	RefundedQuota       int64   `gorm:"not null" json:"refunded_quota"`
	ChargeRefundedQuota int64   `gorm:"not null;default:0" json:"charge_refunded_quota"`
	CreatedAt           int64   `json:"created_at"`
	UpdatedAt           int64   `json:"updated_at"`
}

type teamTotals struct{ Used, Reserved int64 }

func teamCallTotals(q *gorm.DB, totals *teamTotals) error {
	return q.Select("COALESCE(SUM(used_quota), 0) AS used, COALESCE(SUM(reserved_quota), 0) AS reserved").Scan(totals).Error
}

func ReserveTeamCall(ctx context.Context, grant TeamGrant, call *TeamCall, target int) error {
	if target < 0 || target > common.MaxQuota {
		return ErrTeamBalance
	}
	var debit int64
	updated := *call
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := lockTeamPayer(tx, grant.Binding.PayerUserID)
		if err != nil {
			return err
		}
		if user.Status != common.UserStatusEnabled {
			return ErrTeamInactive
		}
		project, err := teamProject(tx, grant.Binding, grant.Project.ProjectID)
		if err != nil {
			return err
		}
		member, err := teamMember(tx, project, grant.Member.MemberID)
		if err != nil {
			return err
		}
		if project.Status != TeamActive || member.Status != TeamActive {
			return ErrTeamInactive
		}
		if updated.Status == "" {
			// A zero estimate may still settle to a positive charge.
			if user.Quota <= 0 {
				return ErrTeamBalance
			}
			updated.BindingID, updated.ProjectKey, updated.ProjectID = grant.Binding.ID, project.Key, project.ProjectID
			updated.MemberTokenID, updated.MemberID, updated.ActorID = member.ID, member.MemberID, grant.ActorID
			updated.PayerUserID, updated.Status = user.Id, TeamCallReserved
			if grant.DelegationID != "" {
				result := tx.Model(&TeamDelegation{}).Where("id = ? AND member_token_id = ? AND used = ? AND expires_at > ?", grant.DelegationID, member.ID, false, common.GetTimestamp()).Update("used", true)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return ErrTeamCredential
				}
				updated.DelegationID = &grant.DelegationID
			}
		} else {
			if err = tx.First(&updated, "id = ? AND member_token_id = ? AND status = ?", updated.ID, member.ID, TeamCallReserved).Error; err != nil {
				return err
			}
		}
		debit = max(0, int64(target)-updated.ReservedQuota)
		if debit > 0 {
			if int64(user.Quota) < debit {
				return ErrTeamBalance
			}
			var totals teamTotals
			if err = teamCallTotals(tx.Model(&TeamCall{}).Where("project_key = ?", project.Key), &totals); err != nil {
				return err
			}
			if totals.Used > project.LimitQuota || totals.Reserved > project.LimitQuota-totals.Used || debit > project.LimitQuota-totals.Used-totals.Reserved {
				return ErrTeamProjectLimit
			}
			if err = teamCallTotals(tx.Model(&TeamCall{}).Where("member_token_id = ?", member.ID), &totals); err != nil {
				return err
			}
			if totals.Used > member.LimitQuota || totals.Reserved > member.LimitQuota-totals.Used || debit > member.LimitQuota-totals.Used-totals.Reserved {
				return ErrTeamMemberLimit
			}
			if err = tx.Model(&User{}).Where("id = ?", user.Id).UpdateColumn("quota", gorm.Expr("quota - ?", debit)).Error; err != nil {
				return err
			}
		}
		updated.ReservedQuota += debit
		if call.Status == "" {
			return tx.Create(&updated).Error
		}
		if debit == 0 {
			return nil
		}
		return tx.Model(&updated).Update("reserved_quota", updated.ReservedQuota).Error
	})
	if err == nil {
		*call = updated
		if debit != 0 {
			syncCreditUserQuotaCache(grant.Binding.PayerUserID, -int(debit), "team reserve")
		}
	}
	return err
}

// FinishTeamCall bills measured usage for already accepted work, including an
// overage. The next reservation sees the resulting balance and net usage.
func FinishTeamCall(ctx context.Context, payerID int, id string, actual int, refund bool) error {
	return teamSettlement(ctx, payerID, id, actual, refund, nil)
}

func teamSettlement(ctx context.Context, payerID int, id string, actual int, refund bool, persist func(*gorm.DB) error) error {
	if actual < 0 || actual > common.MaxQuota || refund && actual != 0 {
		return errors.New("invalid team settlement quota")
	}
	var walletCredit int64
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockTeamPayer(tx.Unscoped(), payerID); err != nil {
			return err
		}
		if persist != nil {
			if err := persist(tx); err != nil {
				return err
			}
		}
		var call TeamCall
		if err := tx.First(&call, "id = ? AND payer_user_id = ?", id, payerID).Error; err != nil {
			return err
		}
		if call.Status != TeamCallReserved {
			return nil
		}
		walletCredit = call.ReservedQuota - int64(actual)
		status := TeamCallSettled
		if refund {
			status = TeamCallRefunded
		}
		if walletCredit != 0 {
			if err := tx.Unscoped().Model(&User{}).Where("id = ?", payerID).UpdateColumn("quota", gorm.Expr("quota + ?", walletCredit)).Error; err != nil {
				return err
			}
		}
		return tx.Model(&call).Updates(map[string]any{"status": status, "reserved_quota": 0, "used_quota": actual, "refunded_quota": max(0, walletCredit)}).Error
	})
	if err == nil && walletCredit != 0 {
		syncCreditUserQuotaCache(payerID, int(walletCredit), "team settle")
	}
	return err
}

func (task *Task) InsertWithTeamCall(ctx context.Context, call TeamCall, omitColumns ...string) error {
	persist := func(tx *gorm.DB) error {
		changed := tx.Model(&TeamCall{}).Where("id = ? AND status = ? AND task_id = ?", call.ID, TeamCallReserved, "").Update("task_id", task.TaskID)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errors.New("team task reservation is unavailable")
		}
		return tx.Omit(omitColumns...).Create(task).Error
	}
	switch task.Status {
	case TaskStatusSuccess:
		return teamSettlement(ctx, call.PayerUserID, call.ID, task.Quota, false, persist)
	case TaskStatusFailure:
		task.Quota = 0
		return teamSettlement(ctx, call.PayerUserID, call.ID, 0, true, persist)
	default:
		return DB.WithContext(ctx).Transaction(persist)
	}
}

func (task *Task) FinalizeTeamTask(ctx context.Context, from TaskStatus, actual int) (bool, error) {
	task.Quota = actual
	err := teamSettlement(ctx, task.UserId, task.PrivateData.TeamCallID, actual, task.Status == TaskStatusFailure, func(tx *gorm.DB) error {
		result := tx.Model(task).Where("status = ?", from).Select("*").Updates(task)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

func FindTeamCall(ctx context.Context, grant TeamGrant, taskID, requestID string) (call TeamCall, err error) {
	q := DB.WithContext(ctx).Where("binding_id = ? AND member_token_id = ?", grant.Binding.ID, grant.Member.ID)
	if grant.DelegationID != "" {
		q = q.Where("delegation_id = ?", grant.DelegationID)
	}
	if taskID != "" {
		q = q.Where("task_id = ?", taskID)
	} else {
		q = q.Where("request_id = ?", requestID)
	}
	err = q.First(&call).Error
	return
}

func ListTeamCalls(ctx context.Context, b TeamBinding, projectID, memberID, callID string, before string, limit int) ([]TeamCall, error) {
	calls := make([]TeamCall, 0)
	q := DB.WithContext(ctx).Where("binding_id = ?", b.ID)
	if projectID != "" {
		project, err := teamProject(DB.WithContext(ctx), b, projectID)
		if err != nil {
			return nil, err
		}
		q = q.Where("project_key = ?", project.Key)
		if memberID != "" {
			member, err := teamMember(DB.WithContext(ctx), project, memberID)
			if err != nil {
				return nil, err
			}
			q = q.Where("member_token_id = ?", member.ID)
		}
	}
	if callID != "" {
		q = q.Where("id = ?", callID)
	}
	if before != "" {
		q = q.Where("id < ?", before)
	}
	err := q.Order("id DESC").Limit(limit).Find(&calls).Error
	return calls, err
}

// RefundSettledTeamCall raises the cumulative post-settlement refund to target.
// It never credits more than was actually charged to the original payer.
func RefundSettledTeamCall(ctx context.Context, payerID int, bindingID, callID, key string, target int64) (call TeamCall, err error) {
	var credit int64
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		payer, err := lockTeamPayer(tx, payerID)
		if err != nil {
			return err
		}
		if payer.Status != common.UserStatusEnabled {
			return ErrTeamInactive
		}
		if err := tx.First(&call, "id = ? AND binding_id = ? AND payer_user_id = ?", callID, bindingID, payerID).Error; err != nil {
			return err
		}
		return teamOperation(tx, "refund:"+bindingID, key, teamDigest(callID, strconv.FormatInt(target, 10)), &call, func() error {
			if (call.Status != TeamCallSettled && !(call.Status == TeamCallRefunded && call.ChargeRefundedQuota > 0)) || target <= 0 || target < call.ChargeRefundedQuota || target > call.UsedQuota+call.ChargeRefundedQuota {
				return ErrTeamRefundConflict
			}
			credit = target - call.ChargeRefundedQuota
			if credit == 0 {
				return nil
			}
			if int64(payer.Quota) > common.MaxWalletQuota-credit {
				return ErrTeamRefundConflict
			}
			if err := tx.Model(&User{}).Where("id = ?", payerID).UpdateColumn("quota", gorm.Expr("quota + ?", credit)).Error; err != nil {
				return err
			}
			call.UsedQuota -= credit
			call.ChargeRefundedQuota = target
			call.RefundedQuota += credit
			if call.UsedQuota == 0 {
				call.Status = TeamCallRefunded
			}
			return tx.Model(&call).Updates(map[string]any{"used_quota": call.UsedQuota, "charge_refunded_quota": target, "refunded_quota": call.RefundedQuota, "status": call.Status}).Error
		})
	})
	if err == nil && credit > 0 {
		syncCreditUserQuotaCache(payerID, int(credit), "team refund")
	}
	return
}
