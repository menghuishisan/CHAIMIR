// contracts 定义竞赛模块对聚合层开放的统计与订阅授权契约。
package contracts

import "context"

// ContestStats 是 M8 输出给 M9 的竞赛统计摘要。
type ContestStats struct {
	TenantID           int64 `json:"tenant_id"`
	ContestCount       int64 `json:"contest_count"`
	ActiveContestCount int64 `json:"active_contest_count"`
	ParticipantCount   int64 `json:"participant_count"`
}

// ContestStatsReader 仅向 M9 暴露租户级竞赛统计;聚合模块不得直接访问 M8 表。
type ContestStatsReader interface {
	Stats(ctx context.Context, tenantID int64) (ContestStats, error)
}

// ContestLeaderboardAuthorizer 仅供 M10 校验排行榜实时订阅权限。
type ContestLeaderboardAuthorizer interface {
	AuthorizeLeaderboardSubscription(ctx context.Context, organizerTenantID, contestID int64) error
}
