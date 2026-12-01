package model

import (
	"errors"
	"math"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

var errWalletReservationRejected = errors.New("wallet quota insufficient")
var errTaskWalletQuotaChanged = errors.New("task wallet quota changed")

// TryReserveWalletQuota checks the shared wallet and the actor's cumulative
// limit in one transaction. Even a zero estimate must pass the child limit.
func TryReserveWalletQuota(actorID, payerID, amount int) (bool, error) {
	if amount < 0 {
		return false, errors.New("quota cannot be negative")
	}
	if actorID == payerID {
		return TryReserveUserQuota(payerID, amount)
	}
	err := changeSubaccountWalletQuota(actorID, payerID, amount, true, nil)
	if errors.Is(err, errWalletReservationRejected) {
		return false, nil
	}
	return err == nil, err
}

// AdjustWalletQuota settles already incurred usage. Positive deltas record the
// full cost even if an estimate or a concurrent limit change left it uncovered.
func AdjustWalletQuota(actorID, payerID, delta int) error {
	if delta == 0 {
		return nil
	}
	if actorID != payerID {
		return changeSubaccountWalletQuota(actorID, payerID, delta, false, nil)
	}
	if delta > 0 {
		return DecreaseUserQuota(payerID, delta, false)
	}
	if delta == math.MinInt {
		return ErrWalletQuotaLimitExceeded
	}
	return IncreaseUserQuota(payerID, -delta, false)
}

func changeSubaccountWalletQuota(actorID, payerID, delta int, reserve bool, after func(*gorm.DB) error) error {
	if delta == math.MinInt {
		return ErrWalletQuotaLimitExceeded
	}
	// Keep the existing Redis balance authoritative while ordinary wallet
	// writes may be queued for batch persistence. Child usage and this
	// request's wallet delta are persisted together in SQL.
	if reserve && delta == 0 && common.RedisEnabled {
		quota, err := GetUserQuota(payerID, false)
		if err != nil {
			return err
		}
		if quota <= 0 {
			return errWalletReservationRejected
		}
	}
	cacheDebited := false
	if common.RedisEnabled && delta > 0 {
		var result cacheQuotaResult
		var err error
		if reserve {
			result, err = cacheTryReserveUserQuota(payerID, int64(delta))
			if err == nil && result == cacheQuotaMiss {
				if _, err = GetUserCache(payerID); err == nil {
					result, err = cacheTryReserveUserQuota(payerID, int64(delta))
				}
			}
			if err != nil {
				return err
			}
			if result == cacheQuotaInsufficient {
				return errWalletReservationRejected
			}
			if result != cacheQuotaOK {
				return errors.New("shared wallet cache unavailable")
			}
		} else {
			result, err = cacheApplyUserQuotaDelta(payerID, -int64(delta))
			if err != nil {
				common.SysError(common.LogText("failed to update shared wallet cache for user %d: %s", payerID, err.Error()))
			}
		}
		cacheDebited = result == cacheQuotaOK
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		// Take the parent row first, matching subaccount management's lock order.
		payer := tx.Model(&User{}).Where("id = ? AND parent_id = 0", payerID)
		if reserve {
			payer = payer.Where("status = ?", common.UserStatusEnabled)
			if !cacheDebited && (delta != 0 || !common.RedisEnabled) {
				payer = payer.Where("quota > 0 AND quota >= ?", delta)
			}
		} else {
			// Accepted work remains billable after a disable or soft delete.
			payer = payer.Unscoped()
			if delta < 0 {
				payer = payer.Where("quota <= ?", common.MaxWalletQuota+delta)
			}
		}
		if delta > 0 {
			payer = payer.Where("quota >= ?", int64(math.MinInt64)+int64(delta))
		}
		if delta != 0 {
			result := payer.UpdateColumn("quota", gorm.Expr("quota - ?", delta))
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				if reserve {
					return errWalletReservationRejected
				}
				return ErrWalletQuotaLimitExceeded
			}
		}

		// Freeze the legacy statistics before new billing updates them. A
		// guarded write also serializes admission with limit edits on SQLite.
		const baseline = "COALESCE(subaccount_quota_used, used_quota, 0)"
		const occupied = "(CASE WHEN " + baseline + " < 0 THEN 0 ELSE " + baseline + " END)"
		child := tx.Model(&User{}).Where("id = ? AND parent_id = ?", actorID, payerID)
		if reserve {
			child = child.Where("status = ?", common.UserStatusEnabled).
				Where("subaccount_quota_limit IS NULL OR (subaccount_quota_limit > 0 AND "+occupied+" < subaccount_quota_limit AND "+occupied+" <= CASE WHEN subaccount_quota_limit > 0 THEN subaccount_quota_limit ELSE 0 END - ?)", delta)
		} else {
			child = child.Unscoped()
		}
		var next any
		switch {
		case delta > 0:
			child = child.Where(occupied+" <= ?", int64(math.MaxInt64)-int64(delta))
			next = gorm.Expr(occupied+" + ?", delta)
		case delta < 0:
			next = gorm.Expr("CASE WHEN "+occupied+" < ? THEN 0 ELSE "+occupied+" + ? END", -delta, delta)
		default:
			next = gorm.Expr(occupied)
		}
		result := child.Session(&gorm.Session{}).UpdateColumn("subaccount_quota_used", next)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 && delta <= 0 {
			// MySQL can report zero affected rows for unchanged values.
			var matches int64
			if err := child.Count(&matches).Error; err != nil {
				return err
			}
			result.RowsAffected = matches
		}
		if result.RowsAffected != 1 {
			if reserve {
				return errWalletReservationRejected
			}
			return gorm.ErrRecordNotFound
		}
		if delta == 0 && reserve {
			var matches int64
			if err := payer.Count(&matches).Error; err != nil {
				return err
			}
			if matches != 1 {
				return errWalletReservationRejected
			}
		}
		if after != nil {
			return after(tx)
		}
		return nil
	})
	if (err != nil && cacheDebited) || (err == nil && delta < 0) {
		credit := delta
		if err == nil {
			credit = -delta
		}
		if cacheErr := cacheIncrUserQuota(payerID, int64(credit)); cacheErr != nil {
			common.SysError(common.LogText("failed to restore shared wallet cache for user %d: %s", payerID, cacheErr.Error()))
		}
	}
	return err
}

// SettleSubaccountWalletQuota commits a task quota change with its wallet delta.
// Returning false means another writer already changed the persisted task quota.
func (t *Task) SettleSubaccountWalletQuota(actualQuota int) (bool, error) {
	return settleSubaccountTaskQuota(&Task{}, t.ID, t.UserId, t.WalletUserID(), t.Quota, actualQuota)
}

func (m *Midjourney) RefundSubaccountWalletQuota() (bool, error) {
	return settleSubaccountTaskQuota(&Midjourney{}, int64(m.Id), m.UserId, m.WalletUserID(), m.Quota, 0)
}

func settleSubaccountTaskQuota(task any, taskID int64, actorID, payerID, previous, actual int) (bool, error) {
	if previous < 0 || actual < 0 {
		return false, errors.New("quota cannot be negative")
	}
	if previous == actual {
		return false, nil
	}
	err := changeSubaccountWalletQuota(actorID, payerID, actual-previous, false, func(tx *gorm.DB) error {
		result := tx.Model(task).Where("id = ? AND quota = ?", taskID, previous).UpdateColumn("quota", actual)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errTaskWalletQuotaChanged
		}
		return nil
	})
	if errors.Is(err, errTaskWalletQuotaChanged) {
		return false, nil
	}
	return err == nil, err
}

type SubaccountBalance struct {
	QuotaLimit     *int  `json:"quota_limit"`
	AvailableQuota int   `json:"available_quota"`
	UsedQuota      int   `json:"used_quota"`
	OccupiedQuota  int64 `json:"occupied_quota"`
}

func GetSubaccountBalance(childID int) (*SubaccountBalance, error) {
	var row struct {
		SubaccountQuotaLimit *int64
		SubaccountQuotaUsed  *int64
		UsedQuota            int
		PayerID              int
	}
	err := DB.Model(&User{}).
		Select("users.subaccount_quota_limit, users.subaccount_quota_used, users.used_quota, payer.id AS payer_id").
		Joins("JOIN users AS payer ON payer.id = users.parent_id AND payer.parent_id = 0 AND payer.deleted_at IS NULL AND payer.status = ?", common.UserStatusEnabled).
		Where("users.id = ? AND users.parent_id > 0 AND users.status = ?", childID, common.UserStatusEnabled).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrSubaccountForbidden
	}
	if err != nil {
		return nil, err
	}
	payerQuota, err := GetUserQuota(row.PayerID, false)
	if err != nil {
		return nil, err
	}
	return subaccountBalance(row.SubaccountQuotaLimit, row.SubaccountQuotaUsed, row.UsedQuota, payerQuota), nil
}

func subaccountBalance(quotaLimit, quotaUsed *int64, usedQuota, payerQuota int) *SubaccountBalance {
	occupied := int64(usedQuota)
	if quotaUsed != nil {
		occupied = *quotaUsed
	}
	occupied = max(occupied, 0)
	balance := &SubaccountBalance{AvailableQuota: max(payerQuota, 0), UsedQuota: usedQuota, OccupiedQuota: occupied}
	if quotaLimit != nil {
		limit := int(max(*quotaLimit, 0))
		balance.QuotaLimit = &limit
		balance.AvailableQuota = int(min(int64(balance.AvailableQuota), max(int64(limit)-occupied, 0)))
	}
	return balance
}
