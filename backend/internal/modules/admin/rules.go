// 校验 M9 公开输入与外接监控地址。
package admin

import (
	"math"
	"net/url"
	"strings"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/jsonvalue"
)

// alertMetricSet 是 M9 告警规则允许保存的指标键集合;规则触发器与前端选项共用这份契约。
var alertMetricSet = map[string]struct{}{
	"sandbox.active_count":       {},
	"sandbox.pending_seconds":    {},
	"sandbox.failed_rate":        {},
	"judge.queue_length":         {},
	"judge.failed_rate":          {},
	"account.login_failed_count": {},
	"transfer.failed_count":      {},
	"grade.warning_count":        {},
}

// alertConditionOperatorSet 是告警条件允许的比较运算符集合。
var alertConditionOperatorSet = map[string]struct{}{
	"gt":  {},
	"gte": {},
	"lt":  {},
	"lte": {},
}

// ParseMonitoringPanels 校验受控外部监控入口及允许的来源。
func ParseMonitoringPanels(raw string, allowedOrigins []string) ([]MonitoringPanel, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, apperr.ErrAdminMonitoringInvalid
	}
	var panels []MonitoringPanel
	if err := jsonvalue.DecodeKnownFields([]byte(raw), &panels); err != nil {
		return nil, apperr.ErrAdminMonitoringInvalid.WithCause(err)
	}
	for i := range panels {
		panels[i].Name = strings.TrimSpace(panels[i].Name)
		panels[i].URL = strings.TrimSpace(panels[i].URL)
		if panels[i].Name == "" || !safePanelURL(panels[i].URL, allowedOrigins) {
			return nil, apperr.ErrAdminMonitoringInvalid
		}
	}
	return panels, nil
}

// safePanelURL 校验面板 URL 仅含 HTTPS scheme/host/path,不携带令牌类信息。
func safePanelURL(raw string, allowedOrigins []string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	for _, allowed := range allowedOrigins {
		origin, parseErr := url.Parse(strings.TrimSpace(allowed))
		if parseErr == nil && strings.EqualFold(origin.Scheme, u.Scheme) && strings.EqualFold(origin.Host, u.Host) {
			return true
		}
	}
	return false
}

// validateDateRange 校验统计查询必须使用闭区间自然日范围。
func validateDateRange(fromDate, toDate string) error {
	fromDate = strings.TrimSpace(fromDate)
	toDate = strings.TrimSpace(toDate)
	if fromDate == "" || toDate == "" {
		return apperr.ErrAdminStatisticsInvalid
	}
	from, fromErr := timex.ParseDate(fromDate)
	to, toErr := timex.ParseDate(toDate)
	if fromErr != nil || toErr != nil || to.Before(from) {
		return apperr.ErrAdminStatisticsInvalid
	}
	return nil
}

// UnmarshalJSON 拒绝缺失、null、未知字段及越界整数,保留显式的零阈值和零秒。
func (c *AlertCondition) UnmarshalJSON(raw []byte) error {
	var input struct {
		Operator        *string  `json:"operator"`
		Threshold       *float64 `json:"threshold"`
		DurationSeconds *int32   `json:"duration_seconds"`
	}
	if err := jsonvalue.DecodeKnownFields(raw, &input); err != nil {
		return apperr.ErrAdminAlertInvalid.WithCause(err)
	}
	if input.Operator == nil || input.Threshold == nil || input.DurationSeconds == nil {
		return apperr.ErrAdminAlertInvalid
	}
	*c = AlertCondition{Operator: *input.Operator, Threshold: *input.Threshold, DurationSeconds: *input.DurationSeconds}
	return nil
}

func validateAlertCondition(metric string, condition AlertCondition) error {
	if _, ok := alertMetricSet[metric]; !ok {
		return apperr.ErrAdminAlertInvalid
	}
	if _, ok := alertConditionOperatorSet[condition.Operator]; !ok {
		return apperr.ErrAdminAlertInvalid
	}
	if math.IsNaN(condition.Threshold) || math.IsInf(condition.Threshold, 0) || condition.DurationSeconds < 0 {
		return apperr.ErrAdminAlertInvalid
	}
	return nil
}

// validateAlertRule 校验告警规则范围、指标、条件和等级。
func validateAlertRule(req AlertRuleRequest) error {
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Metric) != req.Metric || req.Level < AlertLevelNotice || req.Level > AlertLevelCritical {
		return apperr.ErrAdminAlertInvalid
	}
	if err := validateAlertCondition(req.Metric, req.Condition); err != nil {
		return apperr.ErrAdminAlertInvalid
	}
	return nil
}
