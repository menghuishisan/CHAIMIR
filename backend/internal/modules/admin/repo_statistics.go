// 读取及保存 M9 周期统计快照。
package admin

import (
	"context"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/admin/internal/sqlcgen"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
)

// ListPlatformStatistics 查询运营统计时间序列。
func (t *txStore) ListPlatformStatistics(ctx context.Context, tenantID int64, fromDate, toDate string) ([]StatisticsDTO, error) {
	from, err := timex.ParseDate(fromDate)
	if err != nil {
		return nil, apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	to, err := timex.ParseDate(toDate)
	if err != nil {
		return nil, apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	rows, err := t.q.ListPlatformStatistics(ctx, sqlcgen.ListPlatformStatisticsParams{TenantID: pgtypex.Int8When(tenantID, tenantID > 0), FromDate: pgtypex.Date(from), ToDate: pgtypex.Date(to)})
	if err != nil {
		return nil, err
	}
	out := make([]StatisticsDTO, 0, len(rows))
	for _, row := range rows {
		out = append(out, statisticsDTO(row))
	}
	return out, nil
}

// UpsertPlatformStatistics 写入或更新运营统计快照。
func (t *txStore) UpsertPlatformStatistics(ctx context.Context, tenantID int64, statDate string, metrics statisticsMetrics) (StatisticsDTO, error) {
	date, err := timex.ParseDate(statDate)
	if err != nil {
		return StatisticsDTO{}, apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	if tenantID < 0 || (tenantID == 0) != (metrics.tenantCount != nil) {
		return StatisticsDTO{}, apperr.ErrAdminStatisticsInvalid
	}
	tenantCount := int64(0)
	if metrics.tenantCount != nil {
		tenantCount = *metrics.tenantCount
	}
	row, err := t.q.UpsertPlatformStatistics(ctx, sqlcgen.UpsertPlatformStatisticsParams{
		TenantID: pgtypex.Int8When(tenantID, tenantID > 0), StatDate: pgtypex.Date(date),
		TenantCount:  pgtypex.Int8When(tenantCount, metrics.tenantCount != nil),
		AccountCount: metrics.accountCount, ActiveAccountCount: metrics.activeAccountCount,
		CourseCount: metrics.courseCount, ActiveCourseCount: metrics.activeCourseCount,
		ExperimentCount: metrics.experimentCount, ActiveInstanceCount: metrics.activeInstanceCount,
		ContestCount: metrics.contestCount, ActiveContestCount: metrics.activeContestCount,
		ActiveSandboxCount: metrics.activeSandboxCount, LearningDurationSec: metrics.learningDurationSec,
	})
	if err != nil {
		return StatisticsDTO{}, err
	}
	return statisticsDTO(row), nil
}

func statisticsScope(hasTenant bool) int16 {
	if hasTenant {
		return ScopeTenant
	}
	return ScopeGlobal
}
