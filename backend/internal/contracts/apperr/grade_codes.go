// apperr grade_codes 文件定义 M11 成绩中心 B0xxx 错误码。
package apperr

const (
	// CodeGradeConfigInvalid 表示等级映射或学期配置不正确。
	CodeGradeConfigInvalid = "B0001"
	// CodeGradeReviewInvalid 表示成绩审核请求不正确。
	CodeGradeReviewInvalid = "B0002"
	// CodeGradeReviewStateInvalid 表示成绩审核状态不允许当前操作。
	CodeGradeReviewStateInvalid = "B0003"
	// CodeGradeAggregationFailed 表示 GPA 聚合失败。
	CodeGradeAggregationFailed = "B0004"
	// CodeGradeAppealInvalid 表示成绩申诉请求不正确。
	CodeGradeAppealInvalid = "B0005"
	// CodeGradeAppealExpired 表示申诉已超过受理期限。
	CodeGradeAppealExpired = "B0006"
	// CodeGradeWarningInvalid 表示学业预警请求不正确。
	CodeGradeWarningInvalid = "B0007"
	// CodeGradeTranscriptFailed 表示成绩单生成或下载失败。
	CodeGradeTranscriptFailed = "B0008"
	// CodeGradeForbidden 表示无权访问成绩中心资源。
	CodeGradeForbidden = "B0009"
	// CodeGradeEventPublishFailed 表示成绩锁定事件暂时无法同步。
	CodeGradeEventPublishFailed = "B0010"
	// CodeGradeAuditFailed 表示成绩中心审计记录写入失败。
	CodeGradeAuditFailed = "B0011"
	// CodeGradeSemesterUnset 表示学校尚未设置当前学期。
	CodeGradeSemesterUnset = "B0012"
	// CodeGradeReviewEmpty 表示课程没有可报送的实际成绩。
	CodeGradeReviewEmpty = "B0013"
	// CodeGradeReviewSemesterMismatch 表示课程和审核学期不一致。
	CodeGradeReviewSemesterMismatch = "B0014"
)

var (
	// ErrGradeConfigInvalid 表示成绩配置不正确。
	ErrGradeConfigInvalid = newError(CodeGradeConfigInvalid, "成绩配置不正确,请检查后重试")
	// ErrGradeReviewInvalid 表示成绩审核信息不正确。
	ErrGradeReviewInvalid = newError(CodeGradeReviewInvalid, "成绩审核信息不正确,请检查后重试")
	// ErrGradeReviewStateInvalid 表示成绩审核状态不允许当前操作。
	ErrGradeReviewStateInvalid = newError(CodeGradeReviewStateInvalid, "当前成绩审核状态不支持该操作")
	// ErrGradeAggregationFailed 表示 GPA 暂时无法重算。
	ErrGradeAggregationFailed = newError(CodeGradeAggregationFailed, "成绩暂时无法汇总,请稍后重试")
	// ErrGradeAppealInvalid 表示申诉信息不正确。
	ErrGradeAppealInvalid = newError(CodeGradeAppealInvalid, "申诉信息不正确,请检查后重试")
	// ErrGradeAppealExpired 表示申诉超时。
	ErrGradeAppealExpired = newError(CodeGradeAppealExpired, "已超过成绩申诉期限")
	// ErrGradeWarningInvalid 表示学业预警信息不正确。
	ErrGradeWarningInvalid = newError(CodeGradeWarningInvalid, "学业预警信息不正确,请检查后重试")
	// ErrGradeTranscriptFailed 表示成绩单不可用。
	ErrGradeTranscriptFailed = newError(CodeGradeTranscriptFailed, "成绩单暂时无法生成或下载,请稍后重试")
	// ErrGradeForbidden 表示无法访问成绩资源。
	ErrGradeForbidden = newError(CodeGradeForbidden, "无法访问该成绩信息")
	// ErrGradeEventPublishFailed 表示成绩锁定状态暂时无法同步。
	ErrGradeEventPublishFailed = newError(CodeGradeEventPublishFailed, "成绩锁定状态暂时无法同步,请稍后重试")
	// ErrGradeAuditFailed 表示成绩中心关键操作暂时无法完成。
	ErrGradeAuditFailed = newError(CodeGradeAuditFailed, "成绩操作暂时无法完成,请稍后重试")
	// ErrGradeSemesterUnset 表示学校尚未设置当前学期。
	ErrGradeSemesterUnset = newError(CodeGradeSemesterUnset, "学校尚未设置当前学期,请先在成绩配置中设置")
	// ErrGradeReviewEmpty 表示课程没有可报送的实际成绩。
	ErrGradeReviewEmpty = newError(CodeGradeReviewEmpty, "课程尚无可报送的成绩,请先完成成绩结算")
	// ErrGradeReviewSemesterMismatch 表示课程和审核学期不一致。
	ErrGradeReviewSemesterMismatch = newError(CodeGradeReviewSemesterMismatch, "所选学期与课程学期不一致,请先核对课程信息")
)
