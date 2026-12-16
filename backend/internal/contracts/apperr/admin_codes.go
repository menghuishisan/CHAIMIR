// apperr admin_codes 文件定义 M9 管理后台 91xxx/92xxx/93xxx/94xxx 错误码。
package apperr

const (
	// CodeAdminStatisticsInvalid 表示统计查询条件不正确。
	CodeAdminStatisticsInvalid = "91002"
	// CodeAdminDashboardIdentityFailed 表示看板身份统计依赖暂不可用。
	CodeAdminDashboardIdentityFailed = "91003"
	// CodeAdminDashboardTeachingFailed 表示看板教学统计依赖暂不可用。
	CodeAdminDashboardTeachingFailed = "91004"
	// CodeAdminDashboardExperimentFailed 表示看板实验统计依赖暂不可用。
	CodeAdminDashboardExperimentFailed = "91005"
	// CodeAdminDashboardContestFailed 表示看板竞赛统计依赖暂不可用。
	CodeAdminDashboardContestFailed = "91006"
	// CodeAdminDashboardSandboxFailed 表示看板沙箱统计依赖暂不可用。
	CodeAdminDashboardSandboxFailed = "91007"
)

const (
	// CodeAdminAuditQueryInvalid 表示审计查询条件不正确。
	CodeAdminAuditQueryInvalid = "92001"
	// CodeAdminAuditWriteFailed 表示管理操作审计写入失败。
	CodeAdminAuditWriteFailed = "92003"
	// CodeAdminAuditExportTaskCreateFailed 表示审计导出任务创建失败。
	CodeAdminAuditExportTaskCreateFailed = "92004"
	// CodeAdminAuditExportCSVFailed 表示审计导出 CSV 生成失败。
	CodeAdminAuditExportCSVFailed = "92005"
)

const (
	// CodeAdminMonitoringInvalid 表示监控面板配置不符合安全要求。
	CodeAdminMonitoringInvalid = "93004"
)

const (
	// CodeAdminAlertInvalid 表示告警规则或事件请求不正确。
	CodeAdminAlertInvalid = "94001"
	// CodeAdminAlertNotFound 表示告警不存在或不可访问。
	CodeAdminAlertNotFound = "94002"
	// CodeAdminAlertStateInvalid 表示告警状态不允许当前操作。
	CodeAdminAlertStateInvalid = "94003"
)

var (
	// ErrAdminStatisticsInvalid 表示统计查询条件不正确。
	ErrAdminStatisticsInvalid = newError(CodeAdminStatisticsInvalid, "统计查询条件不正确,请检查后重试")
	// ErrAdminDashboardIdentityFailed 表示身份统计暂不可用。
	ErrAdminDashboardIdentityFailed = newError(CodeAdminDashboardIdentityFailed, "管理看板身份统计暂时无法加载,请稍后重试")
	// ErrAdminDashboardTeachingFailed 表示教学统计暂不可用。
	ErrAdminDashboardTeachingFailed = newError(CodeAdminDashboardTeachingFailed, "管理看板教学统计暂时无法加载,请稍后重试")
	// ErrAdminDashboardExperimentFailed 表示实验统计暂不可用。
	ErrAdminDashboardExperimentFailed = newError(CodeAdminDashboardExperimentFailed, "管理看板实验统计暂时无法加载,请稍后重试")
	// ErrAdminDashboardContestFailed 表示竞赛统计暂不可用。
	ErrAdminDashboardContestFailed = newError(CodeAdminDashboardContestFailed, "管理看板竞赛统计暂时无法加载,请稍后重试")
	// ErrAdminDashboardSandboxFailed 表示沙箱统计暂不可用。
	ErrAdminDashboardSandboxFailed = newError(CodeAdminDashboardSandboxFailed, "管理看板实验环境统计暂时无法加载,请稍后重试")
	// ErrAdminAuditQueryInvalid 表示审计查询条件不正确。
	ErrAdminAuditQueryInvalid = newError(CodeAdminAuditQueryInvalid, "审计查询条件不正确,请检查后重试")
	// ErrAdminAuditWriteFailed 表示管理操作审计写入失败。
	ErrAdminAuditWriteFailed = newError(CodeAdminAuditWriteFailed, "操作记录暂时无法保存,请稍后重试")
	// ErrAdminAuditExportTaskCreateFailed 表示审计导出任务创建失败。
	ErrAdminAuditExportTaskCreateFailed = newError(CodeAdminAuditExportTaskCreateFailed, "审计导出任务暂时无法创建,请稍后重试")
	// ErrAdminAuditExportCSVFailed 表示审计导出文件生成失败。
	ErrAdminAuditExportCSVFailed = newError(CodeAdminAuditExportCSVFailed, "审计导出文件暂时无法生成,请稍后重试")
	// ErrAdminMonitoringInvalid 表示监控面板配置非法。
	ErrAdminMonitoringInvalid = newError(CodeAdminMonitoringInvalid, "监控面板配置不正确,请联系管理员处理")
	// ErrAdminAlertInvalid 表示告警信息不正确。
	ErrAdminAlertInvalid = newError(CodeAdminAlertInvalid, "告警信息不正确,请检查后重试")
	// ErrAdminAlertNotFound 表示告警不存在。
	ErrAdminAlertNotFound = newError(CodeAdminAlertNotFound, "告警不存在或已被处理")
	// ErrAdminAlertStateInvalid 表示告警状态不支持当前操作。
	ErrAdminAlertStateInvalid = newError(CodeAdminAlertStateInvalid, "当前告警状态不支持该操作")
)
