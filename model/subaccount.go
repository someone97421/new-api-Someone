package model

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

var (
	ErrSubaccountForbidden         = errors.New("subaccount operation forbidden")
	ErrSubaccountReauth            = errors.New("subaccount operation requires recent login")
	ErrInvalidSubaccountInput      = errors.New("invalid subaccount input")
	ErrSubaccountIndependentWallet = common.NewMessage("Cannot adjust a subaccount's independent wallet")
)

const subaccountLoginMaxAge = 5 * time.Minute

type SubaccountSummary struct {
	QuotaLimit     *int   `json:"quota_limit"`
	AvailableQuota int    `json:"available_quota"`
	Id             int    `json:"id"`
	Username       string `json:"username"`
	Status         int    `json:"status"`
	UsedQuota      int    `json:"used_quota"`
	RequestCount   int    `json:"request_count"`
}

func ListSubaccounts(parentID int) ([]SubaccountSummary, error) {
	if err := requireSubaccountParent(DB, parentID); err != nil {
		return nil, err
	}
	payerQuota, err := GetUserQuota(parentID, false)
	if err != nil {
		return nil, err
	}
	var children []User
	if err := DB.Select("id", "username", "status", "used_quota", "request_count", "subaccount_quota_limit", "subaccount_quota_used").
		Where("parent_id = ?", parentID).Order("id DESC").Find(&children).Error; err != nil {
		return nil, err
	}
	rows := make([]SubaccountSummary, len(children))
	for i, child := range children {
		rows[i] = child.subaccountSummary(payerQuota)
	}
	return rows, nil
}

func (child User) subaccountSummary(payerQuota int) SubaccountSummary {
	if child.Status != common.UserStatusEnabled {
		payerQuota = 0
	}
	balance := subaccountBalance(child.SubaccountQuotaLimit, child.SubaccountQuotaUsed, child.UsedQuota, payerQuota)
	return SubaccountSummary{
		Id: child.Id, Username: child.Username, Status: child.Status, RequestCount: child.RequestCount,
		QuotaLimit: balance.QuotaLimit, UsedQuota: balance.UsedQuota, AvailableQuota: balance.AvailableQuota,
	}
}

func requireSubaccountParent(tx *gorm.DB, parentID int) error {
	if parentID <= 0 {
		return ErrSubaccountForbidden
	}
	var parent User
	err := tx.Select("id").Where("id = ? AND parent_id = ? AND status = ?", parentID, 0, common.UserStatusEnabled).First(&parent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrSubaccountForbidden
	}
	return err
}

func authorizeSubaccountMutation(tx *gorm.DB, identity AuthSessionIdentity) error {
	if _, isPAT := ParseAccessTokenSessionID(identity.SessionID); isPAT {
		return ErrSubaccountForbidden
	}
	if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
		if errors.Is(err, ErrUserSessionInactive) || errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSubaccountForbidden
		}
		return err
	}
	if err := requireSubaccountParent(tx, identity.UserID); err != nil {
		return err
	}
	var session UserSession
	if err := tx.Select("created_at").Where("sid = ? AND user_id = ?", identity.SessionID, identity.UserID).Take(&session).Error; err != nil {
		return err
	}
	now := time.Now().Unix()
	if session.CreatedAt > now || session.CreatedAt <= now-int64(subaccountLoginMaxAge/time.Second) {
		return ErrSubaccountReauth
	}
	return nil
}

func validateSubaccountQuotaLimit(limit *int) error {
	if limit != nil && (*limit < 0 || common.ValidateWalletQuota(*limit) != nil) {
		return ErrInvalidSubaccountInput
	}
	return nil
}

func CreateSubaccount(identity AuthSessionIdentity, username, password string, limit *int) (*SubaccountSummary, error) {
	username = strings.TrimSpace(username)
	if username == "" || !utf8.ValidString(username) || utf8.RuneCountInString(username) > 20 {
		return nil, ErrInvalidSubaccountInput
	}
	if err := validateSubaccountQuotaLimit(limit); err != nil {
		return nil, err
	}
	child := User{
		ParentId:    identity.UserID,
		Username:    username,
		DisplayName: username,
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
	}
	if limit != nil {
		value := int64(*limit)
		child.SubaccountQuotaLimit = &value
	}
	child.SetSetting(dto.UserSetting{SidebarModules: generateDefaultSidebarConfigForRole(child.Role)})
	var payerQuota int
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := authorizeSubaccountMutation(tx, identity); err != nil {
			return err
		}
		if err := tx.Model(&User{}).Select("quota").Where("id = ?", identity.UserID).Find(&payerQuota).Error; err != nil {
			return err
		}
		var err error
		child.Password, err = common.HashAccountPassword(password)
		if err != nil {
			return err
		}
		child.AffCode, err = common.GenerateRandomCharsKey(20)
		if err != nil {
			return err
		}
		return tx.Session(&gorm.Session{Logger: tx.Logger.LogMode(gormlogger.Silent)}).Create(&child).Error
	})
	if err != nil {
		return nil, err
	}
	if err := populateUserCache(child); err != nil {
		common.SysLog(common.LogText("failed to populate cache for new subaccount %d", child.Id))
	}
	summary := child.subaccountSummary(payerQuota)
	return &summary, nil
}

func SetSubaccountQuotaLimit(identity AuthSessionIdentity, childID int, limit *int) error {
	if err := validateSubaccountQuotaLimit(limit); err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := authorizeSubaccountMutation(tx, identity); err != nil {
			return err
		}
		return setSubaccountQuotaLimitWithTx(tx, childID, identity.UserID, limit)
	})
}

func AdminSetSubaccountQuotaLimit(operatorID, childID int, limit *int) error {
	if err := validateSubaccountQuotaLimit(limit); err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var operator User
		err := lockForUpdate(tx).Select("id").Where("id = ? AND role = ? AND status = ? AND parent_id = 0",
			operatorID, common.RoleRootUser, common.UserStatusEnabled).Take(&operator).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSubaccountForbidden
		}
		if err != nil {
			return err
		}
		return setSubaccountQuotaLimitWithTx(tx, childID, 0, limit)
	})
}

func setSubaccountQuotaLimitWithTx(tx *gorm.DB, childID, parentID int, limit *int) error {
	var child User
	query := lockForUpdate(tx).Select("id").Where("id = ? AND parent_id > 0", childID)
	if parentID > 0 {
		query = query.Where("parent_id = ? AND role = ?", parentID, common.RoleCommonUser)
	}
	if err := query.Take(&child).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSubaccountForbidden
		}
		return err
	}
	return tx.Model(&child).Update("subaccount_quota_limit", limit).Error
}

func DisableSubaccount(identity AuthSessionIdentity, childID int) error {
	if childID <= 0 || childID == identity.UserID {
		return ErrSubaccountForbidden
	}
	var changed bool
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := authorizeSubaccountMutation(tx, identity); err != nil {
			return err
		}
		var child User
		const ownedChild = "id = ? AND parent_id = ? AND role = ?"
		err := lockForUpdate(tx).Select("id", "status").Where(ownedChild, childID, identity.UserID, common.RoleCommonUser).First(&child).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSubaccountForbidden
		}
		if err != nil || child.Status == common.UserStatusDisabled {
			return err
		}
		if _, err := IncrementUserAuthVersionWithTx(tx, childID); err != nil {
			return err
		}
		result := tx.Model(&User{}).Where(ownedChild, childID, identity.UserID, common.RoleCommonUser).Update("status", common.UserStatusDisabled)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrSubaccountForbidden
		}
		changed = true
		return nil
	})
	if err != nil || !changed {
		return err
	}
	if err := PublishUserAuthCache(childID); err != nil {
		common.SysLog(common.LogText("failed to publish disabled subaccount %d authentication cache", childID))
	}
	if _, err := RevokeAllUserSessions(childID, "subaccount_disabled"); err != nil {
		common.SysLog(common.LogText("failed to revoke sessions for disabled subaccount %d", childID))
	}
	return nil
}

type AdminUserRow struct {
	*User
	ParentID          int                `json:"parent_id,omitempty"`
	ParentUsername    string             `json:"parent_username,omitempty"`
	SubaccountCount   int                `json:"subaccount_count,omitempty"`
	SubaccountBalance *SubaccountBalance `json:"subaccount_balance,omitempty"`
}

// AdminUserRows resolves relationships outside the current page and filters.
func AdminUserRows(users []*User) ([]AdminUserRow, error) {
	rows := make([]AdminUserRow, len(users))
	parentIDs := make(map[int]struct{}, len(users))
	rootIDs := make([]int, 0, len(users))
	for i, user := range users {
		rows[i] = AdminUserRow{User: user, ParentID: user.ParentId}
		if user.ParentId > 0 {
			parentIDs[user.ParentId] = struct{}{}
		} else {
			rootIDs = append(rootIDs, user.Id)
		}
	}
	parents := make(map[int]User, len(parentIDs))
	if len(parentIDs) > 0 {
		var wallets []User
		if err := DB.Unscoped().Select("id", "username", "status", "parent_id", "deleted_at", "quota").
			Where("id IN ?", slices.Collect(maps.Keys(parentIDs))).Find(&wallets).Error; err != nil {
			return nil, err
		}
		for _, parent := range wallets {
			if common.RedisEnabled && parent.Status == common.UserStatusEnabled && parent.ParentId == 0 && !parent.DeletedAt.Valid {
				quota, err := GetUserQuota(parent.Id, false)
				switch {
				case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, ErrUserAuthCachePending):
					parent.Quota = 0
				case err != nil:
					return nil, err
				default:
					parent.Quota = quota
				}
			}
			parents[parent.Id] = parent
		}
	}
	counts := make(map[int]int, len(rootIDs))
	if len(rootIDs) > 0 {
		var children []struct {
			ParentID int
			Total    int
		}
		if err := DB.Unscoped().Model(&User{}).Select("parent_id, COUNT(*) AS total").Where("parent_id IN ?", rootIDs).Group("parent_id").Find(&children).Error; err != nil {
			return nil, err
		}
		for _, child := range children {
			counts[child.ParentID] = child.Total
		}
	}
	for i := range rows {
		row := &rows[i]
		row.SubaccountCount = counts[row.Id]
		if row.ParentID > 0 {
			parent := parents[row.ParentID]
			row.ParentUsername = parent.Username
			var payerQuota int
			if row.Status == common.UserStatusEnabled && !row.DeletedAt.Valid &&
				parent.Status == common.UserStatusEnabled && parent.ParentId == 0 && !parent.DeletedAt.Valid {
				payerQuota = parent.Quota
			}
			row.SubaccountBalance = subaccountBalance(row.SubaccountQuotaLimit, row.SubaccountQuotaUsed, row.UsedQuota, payerQuota)
		}
	}
	return rows, nil
}
