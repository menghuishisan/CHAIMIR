// 生成并读取 M9 周期统计快照。
package admin

import (
	"context"
	"errors"
	"fmt"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/timex"
)

// PlatformStatistics 读取平台级周期统计快照。
func (s *Service) PlatformStatistics(ctx context.Context, fromDate, toDate string) ([]StatisticsDTO, error) {
	if _, err := requirePlatform(ctx); err != nil {
		return nil, err
	}
	if err := validateDateRange(fromDate, toDate); err != nil {
		return nil, err
	}
	return runAdminRead(ctx, s.store, 0, func(ctx context.Context, tx TxStore) ([]StatisticsDTO, error) {
		rows, err := tx.ListPlatformStatistics(ctx, 0, fromDate, toDate)
		if err != nil {
			return nil, apperr.ErrAdminStatisticsInvalid.WithCause(err)
		}
		return rows, nil
	})
}

// SchoolStatistics 读取当前学校的周期统计快照。
func (s *Service) SchoolStatistics(ctx context.Context, fromDate, toDate string) ([]StatisticsDTO, error) {
	id, err := s.requireTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if err := validateDateRange(fromDate, toDate); err != nil {
		return nil, err
	}
	return runAdminRead(ctx, s.store, id.TenantID, func(ctx context.Context, tx TxStore) ([]StatisticsDTO, error) {
		rows, err := tx.ListPlatformStatistics(ctx, id.TenantID, fromDate, toDate)
		if err != nil {
			return nil, apperr.ErrAdminStatisticsInvalid.WithCause(err)
		}
		return rows, nil
	})
}

// RunStatisticsSnapshotOnce 生成当天平台与租户统计快照。
func (s *Service) RunStatisticsSnapshotOnce(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	statDate := timex.DateOrEmpty(timex.Now())
	tenants, err := s.identity.ListTenants(ctx)
	if err != nil {
		return errors.Join(apperr.ErrAdminStatisticsInvalid.WithCause(err), ctx.Err())
	}
	var failures error
	if err := s.snapshotGlobalStats(ctx, statDate, tenants); err != nil {
		failures = fmt.Errorf("生成平台统计快照失败: %w", err)
	}
	for _, item := range tenants {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		if item.TenantID <= 0 {
			continue
		}
		if err := s.snapshotTenantStats(ctx, item.TenantID, statDate); err != nil {
			failures = errors.Join(failures, fmt.Errorf("生成学校统计快照失败 tenant_id=%d: %w", item.TenantID, err))
		}
	}
	return errors.Join(failures, ctx.Err())
}

// snapshotGlobalStats 聚合平台级只读指标并写入 M9 自有统计快照。
func (s *Service) snapshotGlobalStats(ctx context.Context, statDate string, tenants []contracts.TenantSummary) error {
	stats, err := s.stats.PlatformStats(ctx)
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	ops, err := s.aggregateTenantOperations(ctx, tenants)
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	tenantCount := stats.TenantCount
	metrics := statisticsMetrics{
		tenantCount:         &tenantCount,
		accountCount:        stats.AccountCount,
		activeAccountCount:  stats.ActiveAccountCount,
		courseCount:         ops.CourseCount,
		activeCourseCount:   ops.ActiveCourseCount,
		experimentCount:     ops.ExperimentCount,
		activeInstanceCount: ops.ActiveInstanceCount,
		contestCount:        ops.ContestCount,
		activeContestCount:  ops.ActiveContestCount,
		activeSandboxCount:  ops.ActiveSandboxCount,
		learningDurationSec: ops.LearningDurationSec,
	}
	return s.upsertStatistics(ctx, 0, statDate, metrics)
}

// snapshotTenantStats 聚合单租户只读指标并写入 M9 自有统计快照。
func (s *Service) snapshotTenantStats(ctx context.Context, tenantID int64, statDate string) error {
	stats, err := s.stats.TenantStats(ctx, tenantID)
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	metrics := statisticsMetrics{
		accountCount:       stats.AccountCount,
		activeAccountCount: stats.ActiveAccountCount,
	}
	t, err := s.teaching.Stats(ctx, tenantID)
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	metrics.courseCount = t.CourseCount
	metrics.activeCourseCount = t.ActiveCourseCount
	metrics.learningDurationSec = t.LearningDurationSec
	e, err := s.experiment.Stats(ctx, contracts.ExperimentStatsQuery{TenantID: tenantID})
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	metrics.experimentCount = e.ExperimentCount
	metrics.activeInstanceCount = e.ActiveInstanceCount
	c, err := s.contest.Stats(ctx, tenantID)
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	metrics.contestCount = c.ContestCount
	metrics.activeContestCount = c.ActiveContestCount
	q, err := s.sandbox.Stats(ctx, tenantID)
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	metrics.activeSandboxCount = q.ActiveSandboxCount
	return s.upsertStatistics(ctx, tenantID, statDate, metrics)
}

// upsertStatistics 在正确的 RLS 边界内写入 M9 自有统计快照。
func (s *Service) upsertStatistics(ctx context.Context, tenantID int64, statDate string, metrics statisticsMetrics) error {
	run := func(ctx context.Context, tx TxStore) error {
		_, err := tx.UpsertPlatformStatistics(ctx, tenantID, statDate, metrics)
		return err
	}
	var err error
	if tenantID > 0 {
		err = s.store.TenantTx(ctx, tenantID, run)
	} else {
		err = s.store.PlatformTx(ctx, run)
	}
	if err != nil {
		return apperr.ErrAdminStatisticsInvalid.WithCause(err)
	}
	return nil
}
