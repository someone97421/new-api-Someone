package model

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	TeamActive                            = "active"
	TeamDisabled                          = "disabled"
	TeamManagementPrefix                  = "tbm_"
	TeamMemberPrefix                      = "tbr_"
	TeamDelegatePrefix                    = "tbd_"
	TeamDelegationSettlementWindowSeconds = 7 * 24 * 60 * 60
)

var (
	ErrTeamConflict       = errors.New("team_binding_conflict")
	ErrTeamReplay         = errors.New("idempotency_conflict")
	ErrTeamInactive       = errors.New("team_grant_inactive")
	ErrTeamBalance        = errors.New("team_balance_insufficient")
	ErrTeamProjectLimit   = errors.New("project_limit_exceeded")
	ErrTeamMemberLimit    = errors.New("member_limit_exceeded")
	ErrTeamCredential     = errors.New("invalid_team_credential")
	ErrTeamSecret         = errors.New("team_credentials_unavailable")
	ErrTeamRefundConflict = errors.New("team_refund_conflict")
)

type TeamBinding struct {
	ID               string `gorm:"size:36;primaryKey" json:"binding_id"`
	SourceKey        string `gorm:"size:64;uniqueIndex;not null" json:"-"`
	SourceInstanceID string `gorm:"size:128;not null" json:"source_instance_id"`
	ParentID         string `gorm:"size:128;not null" json:"parent_id"`
	PayerUserID      int    `gorm:"uniqueIndex;not null" json:"payer_user_id"`
}

type TeamProject struct {
	Key        string `gorm:"column:scope_key;size:64;primaryKey"`
	BindingID  string `gorm:"size:36;index;not null"`
	ProjectID  string `gorm:"size:128;not null"`
	LimitQuota int64  `gorm:"not null"`
	Status     string `gorm:"size:8;not null"`
}

type TeamMember struct {
	ID           int    `gorm:"primaryKey"`
	Key          string `gorm:"column:scope_key;size:64;uniqueIndex;not null"`
	CredentialID string `gorm:"size:36;uniqueIndex;not null"`
	ProjectKey   string `gorm:"size:64;index;not null"`
	MemberID     string `gorm:"size:128;not null"`
	LimitQuota   int64  `gorm:"not null"`
	Status       string `gorm:"size:8;not null"`
}

type TeamOperation struct {
	Key         string `gorm:"column:scope_key;size:64;primaryKey"`
	Fingerprint string `gorm:"size:64;not null"`
	Result      string `gorm:"type:text;not null"`
	CreatedAt   int64
}

type TeamDelegation struct {
	ID            string `gorm:"size:36;primaryKey"`
	MemberTokenID int    `gorm:"not null"`
	ActorID       string `gorm:"size:128;not null"`
	ExpiresAt     int64  `gorm:"not null"`
	Used          bool   `gorm:"not null"`
}

type TeamGrant struct {
	Binding      TeamBinding
	Project      TeamProject
	Member       TeamMember
	ActorID      string
	DelegationID string
}

type TeamSummary struct {
	BalanceQuota   int64  `json:"balance_quota"`
	LimitQuota     int64  `json:"limit_quota"`
	UsedQuota      int64  `json:"used_quota"`
	ReservedQuota  int64  `json:"reserved_quota"`
	AvailableQuota int64  `json:"available_quota"`
	Status         string `json:"status"`
	TokenID        int    `json:"token_id"`
	GrantID        int    `json:"grant_id,omitempty"`
	TokenTail      string `json:"token_tail"`
	Unit           string `json:"unit"`
	Period         string `json:"period"`
	AsOf           int64  `json:"as_of"`
}

func teamDigest(values ...string) string {
	h := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return hex.EncodeToString(h[:])
}

func TeamCredential(prefix, id string) (string, error) {
	// The configured deployment secret must survive process restarts and be shared by all API nodes.
	configuredSecret := os.Getenv("CRYPTO_SECRET")
	if configuredSecret == "" {
		configuredSecret = os.Getenv("SESSION_SECRET")
	}
	if len(configuredSecret) < 32 {
		return "", ErrTeamSecret
	}
	return prefix + id + "." + common.GenerateHMAC("team-credential/v1/"+prefix+id), nil
}

func teamCredentialID(raw, prefix string) (string, error) {
	publicID, _, ok := strings.Cut(strings.TrimPrefix(raw, prefix), ".")
	if !ok {
		return "", ErrTeamCredential
	}
	id, err := uuid.Parse(publicID)
	if err != nil || id.String() != publicID {
		return "", ErrTeamCredential
	}
	expected, err := TeamCredential(prefix, publicID)
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare([]byte(raw), []byte(expected)) != 1 {
		return "", ErrTeamCredential
	}
	return publicID, nil
}

func FindTeamBinding(ctx context.Context, id, bearer string) (binding TeamBinding, err error) {
	credentialID, err := teamCredentialID(bearer, TeamManagementPrefix)
	if err != nil {
		return binding, err
	}
	if credentialID != id {
		return binding, ErrTeamCredential
	}
	err = DB.WithContext(ctx).First(&binding, "id = ?", id).Error
	return
}

func FindTeamGrant(ctx context.Context, raw string) (grant TeamGrant, err error) {
	return findTeamGrant(ctx, raw, false)
}

func FindTeamSettlementGrant(ctx context.Context, raw string) (TeamGrant, error) {
	return findTeamGrant(ctx, raw, true)
}

func findTeamGrant(ctx context.Context, raw string, settlement bool) (grant TeamGrant, err error) {
	tx := DB.WithContext(ctx)
	var delegation TeamDelegation
	switch {
	case strings.HasPrefix(raw, TeamMemberPrefix):
		id, err := teamCredentialID(raw, TeamMemberPrefix)
		if err != nil {
			return grant, err
		}
		if err = tx.First(&grant.Member, "credential_id = ?", id).Error; err != nil {
			return grant, err
		}
		grant.ActorID = grant.Member.MemberID
	case strings.HasPrefix(raw, TeamDelegatePrefix):
		id, err := teamCredentialID(raw, TeamDelegatePrefix)
		if err != nil {
			return grant, err
		}
		if err = tx.First(&delegation, "id = ?", id).Error; err != nil {
			return grant, err
		}
		now := common.GetTimestamp()
		if settlement {
			if !delegation.Used || delegation.ExpiresAt+TeamDelegationSettlementWindowSeconds <= now {
				return grant, ErrTeamCredential
			}
		} else if delegation.Used || delegation.ExpiresAt <= now {
			return grant, ErrTeamCredential
		}
		if err = tx.First(&grant.Member, delegation.MemberTokenID).Error; err != nil {
			return grant, err
		}
		grant.ActorID, grant.DelegationID = delegation.ActorID, delegation.ID
	default:
		return grant, ErrTeamCredential
	}
	if err = tx.First(&grant.Project, "scope_key = ?", grant.Member.ProjectKey).Error; err != nil {
		return
	}
	if err = tx.First(&grant.Binding, "id = ?", grant.Project.BindingID).Error; err != nil {
		return
	}
	if grant.Project.Status != TeamActive || grant.Member.Status != TeamActive {
		err = ErrTeamInactive
	}
	return
}

// lockTeamPayer uses a write before any reads, including on SQLite. All team
// mutations take the same payer lock and update the real wallet in that transaction.
func lockTeamPayer(tx *gorm.DB, payerID int) (user User, err error) {
	if err = tx.Model(&User{}).Where("id = ?", payerID).UpdateColumn("quota", gorm.Expr("quota")).Error; err != nil {
		return
	}
	err = lockForUpdate(tx).Select("id", "quota", "status", "username").First(&user, payerID).Error
	return
}
func teamOperation(tx *gorm.DB, scope, key, fingerprint string, target any, apply func() error) error {
	key = teamDigest(scope, key)
	fingerprint = teamDigest(fingerprint)
	var op TeamOperation
	err := tx.First(&op, "scope_key = ?", key).Error
	if err == nil {
		if op.Fingerprint != fingerprint {
			return ErrTeamReplay
		}
		return common.UnmarshalJsonStr(op.Result, target)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err = apply(); err != nil {
		return err
	}
	data, err := common.Marshal(target)
	if err != nil {
		return err
	}
	return tx.Create(&TeamOperation{Key: key, Fingerprint: fingerprint, Result: string(data)}).Error
}

func CreateTeamBinding(ctx context.Context, payer int, source, parent, key string) (result TeamBinding, err error) {
	if _, err = TeamCredential(TeamManagementPrefix, ""); err != nil {
		return
	}
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := lockTeamPayer(tx, payer)
		if err != nil {
			return err
		}
		if user.Status != common.UserStatusEnabled {
			return ErrTeamInactive
		}
		sourceKey := teamDigest(source, parent)
		return teamOperation(tx, "bind:"+strconv.Itoa(payer), key, sourceKey, &result, func() error {
			err := tx.First(&result, "payer_user_id = ?", payer).Error
			if err == nil {
				if result.SourceKey != sourceKey {
					return ErrTeamConflict
				}
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			result = TeamBinding{ID: uuid.NewString(), SourceKey: sourceKey, SourceInstanceID: source, ParentID: parent, PayerUserID: payer}
			inserted := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&result)
			if inserted.Error != nil {
				return inserted.Error
			}
			if inserted.RowsAffected == 0 {
				return ErrTeamConflict
			}
			// MySQL may report a matched row for the conflict no-op.
			err = tx.First(&result, "id = ? AND payer_user_id = ?", result.ID, payer).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrTeamConflict
			}
			return err
		})
	})
	return
}

func ListPayerTeamBindings(ctx context.Context, payerID int) ([]TeamBinding, error) {
	bindings := make([]TeamBinding, 0, 1)
	err := DB.WithContext(ctx).Where("payer_user_id = ?", payerID).Find(&bindings).Error
	return bindings, err
}

func teamProject(tx *gorm.DB, binding TeamBinding, projectID string) (project TeamProject, err error) {
	err = tx.First(&project, "scope_key = ?", teamDigest(binding.ID, projectID)).Error
	return
}

func teamMember(tx *gorm.DB, project TeamProject, memberID string) (member TeamMember, err error) {
	err = tx.First(&member, "scope_key = ?", teamDigest(project.Key, memberID)).Error
	return
}

type TeamLimitChange struct {
	LimitQuota int64  `json:"limit_quota"`
	Status     string `json:"status"`
	ActorID    string `json:"actor_id"`
}

func PutTeamLimit(ctx context.Context, b TeamBinding, projectID, memberID, key string, change TeamLimitChange) (summary TeamSummary, err error) {
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := lockTeamPayer(tx, b.PayerUserID)
		if err != nil {
			return err
		}
		return teamOperation(tx, b.ID, key, teamDigest("limit", projectID, memberID, strconv.FormatInt(change.LimitQuota, 10), change.Status, change.ActorID), &summary, func() error {
			project, err := teamProject(tx, b, projectID)
			if memberID == "" {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					project = TeamProject{Key: teamDigest(b.ID, projectID), BindingID: b.ID, ProjectID: projectID}
				} else if err != nil {
					return err
				}
				project.LimitQuota, project.Status = change.LimitQuota, change.Status
				if err = tx.Save(&project).Error; err != nil {
					return err
				}
				summary, err = teamSummary(tx, b, user, &project, nil, nil)
				return err
			}
			if err != nil {
				return err
			}
			member, err := teamMember(tx, project, memberID)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				member = TeamMember{Key: teamDigest(project.Key, memberID), ProjectKey: project.Key, MemberID: memberID, CredentialID: uuid.NewString()}
			} else if err != nil {
				return err
			}
			member.LimitQuota, member.Status = change.LimitQuota, change.Status
			if err = tx.Save(&member).Error; err != nil {
				return err
			}
			summary, err = teamSummary(tx, b, user, &project, &member, nil)
			return err
		})
	})
	return
}

func IssueTeamCredential(ctx context.Context, b TeamBinding, projectID, memberID, key, actorID string) (raw string, expiresAt int64, err error) {
	type receipt struct {
		ID        string
		ExpiresAt int64
	}
	var result receipt
	prefix := TeamMemberPrefix
	if actorID != "" {
		prefix = TeamDelegatePrefix
	}
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := lockTeamPayer(tx, b.PayerUserID)
		if err != nil {
			return err
		}
		project, err := teamProject(tx, b, projectID)
		if err != nil {
			return err
		}
		member, err := teamMember(tx, project, memberID)
		if err != nil {
			return err
		}
		if user.Status != common.UserStatusEnabled || project.Status != TeamActive || member.Status != TeamActive {
			return ErrTeamInactive
		}
		return teamOperation(tx, b.ID, key, teamDigest("credential", projectID, memberID, actorID), &result, func() error {
			if actorID == "" {
				result.ID = member.CredentialID
				return nil
			}
			delegation := TeamDelegation{ID: uuid.NewString(), MemberTokenID: member.ID, ActorID: actorID, ExpiresAt: common.GetTimestamp() + 300}
			result = receipt{ID: delegation.ID, ExpiresAt: delegation.ExpiresAt}
			return tx.Create(&delegation).Error
		})
	})
	if err != nil {
		return
	}
	raw, err = TeamCredential(prefix, result.ID)
	return raw, result.ExpiresAt, err
}

func GetTeamSummary(ctx context.Context, b TeamBinding, projectID, memberID string) (summary TeamSummary, err error) {
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Select("id", "quota", "status").First(&user, b.PayerUserID).Error; err != nil {
			return err
		}
		if projectID == "" {
			summary, err = teamSummary(tx, b, user, nil, nil, nil)
			return err
		}
		project, err := teamProject(tx, b, projectID)
		if err != nil {
			return err
		}
		if memberID == "" {
			summary, err = teamSummary(tx, b, user, &project, nil, nil)
			return err
		}
		member, err := teamMember(tx, project, memberID)
		if err != nil {
			return err
		}
		summary, err = teamSummary(tx, b, user, &project, &member, nil)
		return err
	})
	return
}

func teamSummary(tx *gorm.DB, b TeamBinding, user User, project *TeamProject, member *TeamMember, totals *teamTotals) (s TeamSummary, err error) {
	if totals == nil {
		scope := tx.Model(&TeamCall{}).Where("binding_id = ?", b.ID)
		if project != nil {
			scope = scope.Where("project_key = ?", project.Key)
		}
		if member != nil {
			scope = scope.Where("member_token_id = ?", member.ID)
		}
		totals = &teamTotals{}
		if err = teamCallTotals(scope, totals); err != nil {
			return
		}
	}
	s = TeamSummary{BalanceQuota: max(0, int64(user.Quota)), UsedQuota: totals.Used, ReservedQuota: totals.Reserved, Status: TeamActive, Unit: "quota", Period: "lifetime", AsOf: common.GetTimestamp()}
	s.AvailableQuota = s.BalanceQuota
	if project != nil {
		s.Status, s.LimitQuota = project.Status, project.LimitQuota
		projectTotals := totals
		if member != nil {
			projectTotals = &teamTotals{}
			if err = teamCallTotals(tx.Model(&TeamCall{}).Where("project_key = ?", project.Key), projectTotals); err != nil {
				return
			}
		}
		s.AvailableQuota = min(s.AvailableQuota, max(0, project.LimitQuota-projectTotals.Used-projectTotals.Reserved))
	} else {
		s.LimitQuota = s.BalanceQuota + s.ReservedQuota + s.UsedQuota
	}
	if member != nil {
		s.TokenID, s.LimitQuota = member.ID, member.LimitQuota
		s.GrantID = member.ID
		if member.Status != TeamActive {
			s.Status = TeamDisabled
		}
		raw, keyErr := TeamCredential(TeamMemberPrefix, member.CredentialID)
		if keyErr != nil {
			return s, keyErr
		}
		s.TokenTail = raw[len(raw)-6:]
		s.AvailableQuota = min(s.AvailableQuota, max(0, member.LimitQuota-totals.Used-totals.Reserved))
	}
	if user.Status != common.UserStatusEnabled || s.Status != TeamActive {
		s.Status = TeamDisabled
		s.AvailableQuota = 0
	}
	return
}

func ListTeamMembers(ctx context.Context, b TeamBinding, projectID string, after, limit int) (items []TeamMemberSummary, err error) {
	items = make([]TeamMemberSummary, 0)
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Select("id", "quota", "status").First(&user, b.PayerUserID).Error; err != nil {
			return err
		}
		project, err := teamProject(tx, b, projectID)
		if err != nil {
			return err
		}
		var members []TeamMember
		if err = tx.Where("project_key = ? AND id > ?", project.Key, after).Order("id ASC").Limit(limit).Find(&members).Error; err != nil {
			return err
		}
		for _, member := range members {
			summary, err := teamSummary(tx, b, user, &project, &member, nil)
			if err != nil {
				return err
			}
			items = append(items, TeamMemberSummary{MemberID: member.MemberID, TeamSummary: summary})
		}
		return nil
	})
	return
}

type TeamMemberSummary struct {
	MemberID string `json:"member_id"`
	TeamSummary
}
