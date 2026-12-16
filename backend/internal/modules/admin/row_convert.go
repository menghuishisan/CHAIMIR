// 将 M9 持久化行转换为公开响应和内部请求。
package admin

import (
	"chaimir/internal/modules/admin/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
)

// alertRuleDTO 转换告警规则行。
func alertRuleDTO(row sqlcgen.AlertRule) AlertRuleDTO {
	scope := ScopeGlobal
	if row.TenantID.Valid {
		scope = ScopeTenant
	}
	condition := AlertCondition{Operator: row.Operator, Threshold: row.Threshold, DurationSeconds: row.DurationSeconds}
	return AlertRuleDTO{revision: row.Revision, ID: ids.ID(row.ID), Scope: scope, TenantID: ids.ID(pgtypex.Int8Value(row.TenantID)), Name: row.Name, Metric: row.Metric, Condition: condition, Level: row.Level, Enabled: row.Enabled}
}

// alertEventDTO 转换告警事件行。
func alertEventDTO(row sqlcgen.AlertEvent) AlertEventDTO {
	return AlertEventDTO{ID: ids.ID(row.ID), RuleID: ids.ID(row.RuleID), TenantID: ids.ID(pgtypex.Int8Value(row.TenantID)), Level: row.Level, Message: row.Message, Status: row.Status, HandlerID: ids.ID(pgtypex.Int8Value(row.HandlerID)), TriggeredAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.TriggeredAt)), HandledAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.HandledAt))}
}

// backupDTO 转换备份记录行。
func backupDTO(row sqlcgen.BackupRecord) BackupRecordDTO {
	return BackupRecordDTO{ID: ids.ID(row.ID), SizeBytes: row.SizeBytes, Status: row.Status, StartedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.StartedAt)), FinishedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.FinishedAt))}
}

func statisticsDTO(row sqlcgen.PlatformStatistic) StatisticsDTO {
	metrics := statisticsMetrics{
		accountCount: row.AccountCount, activeAccountCount: row.ActiveAccountCount,
		courseCount: row.CourseCount, activeCourseCount: row.ActiveCourseCount,
		experimentCount: row.ExperimentCount, activeInstanceCount: row.ActiveInstanceCount,
		contestCount: row.ContestCount, activeContestCount: row.ActiveContestCount,
		activeSandboxCount: row.ActiveSandboxCount, learningDurationSec: row.LearningDurationSec,
	}
	if !row.TenantID.Valid {
		tenantCount := pgtypex.Int8Value(row.TenantCount)
		metrics.tenantCount = &tenantCount
	}
	return StatisticsDTO{Scope: statisticsScope(row.TenantID.Valid), TenantID: ids.ID(pgtypex.Int8Value(row.TenantID)), Date: timex.DateOrEmpty(pgtypex.DateValue(row.StatDate)), Metrics: metrics.responseMap()}
}
