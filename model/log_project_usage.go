package model

import (
	"context"

	"github.com/QuantumNous/new-api/common"
)

// SumProjectLogQuota sums signed billing log entries for one project. A nil
// userId includes every account, and an empty projectId includes legacy NULLs.
func SumProjectLogQuota(ctx context.Context, projectId string, userId *int, startTimestamp, endTimestamp int64) (int64, error) {
	query := LOG_DB.WithContext(ctx).Model(&Log{})
	projectMatch := "project_id = ?"
	projectArgs := []any{projectId}
	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// Keep the equality predicate available for the index while enforcing
		// exact project IDs even with a case-insensitive or padded collation.
		projectMatch = "project_id = ? AND BINARY project_id = BINARY ?"
		projectArgs = append(projectArgs, projectId)
	}
	if projectId == "" {
		projectMatch = "(" + projectMatch + " OR project_id IS NULL)"
	}
	query = query.Where(projectMatch, projectArgs...).Where("type IN ?", []int{LogTypeConsume, LogTypeRefund})
	if userId != nil {
		query = query.Where("user_id = ?", *userId)
	}
	if startTimestamp != 0 {
		query = query.Where("created_at >= ?", startTimestamp)
	}
	if endTimestamp != 0 {
		query = query.Where("created_at <= ?", endTimestamp)
	}

	var stat struct{ NetQuota int64 }
	err := query.Select("COALESCE(SUM(CASE WHEN type = ? THEN quota ELSE -quota END), 0) AS net_quota", LogTypeConsume).Scan(&stat).Error
	return stat.NetQuota, err
}
