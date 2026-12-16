// experiment row_convert 文件负责 sqlc 行到 M7 领域模型的纯映射。
package experiment

import (
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/experiment/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pgtypex"
	"chaimir/pkg/jsonvalue"

	"github.com/jackc/pgx/v5/pgtype"
)

func experimentEventSubjectCode(subject string) (int16, error) {
	switch subject {
	case contracts.SubjectExperimentScored:
		return experimentEventSubjectScored, nil
	case contracts.SubjectExperimentCourseSourceChanged:
		return experimentEventSubjectCourseSourceChanged, nil
	default:
		return 0, fmt.Errorf("unknown experiment event subject %q", subject)
	}
}

func experimentEventSubjectName(code int16) (string, error) {
	switch code {
	case experimentEventSubjectScored:
		return contracts.SubjectExperimentScored, nil
	case experimentEventSubjectCourseSourceChanged:
		return contracts.SubjectExperimentCourseSourceChanged, nil
	default:
		return "", fmt.Errorf("unknown experiment event subject code %d", code)
	}
}

// experimentFromRow 转换实验定义行并解析组件 JSON。
func experimentFromRow(row sqlcgen.Experiment, components ComponentConfig, template contracts.ContentItemRef) (Experiment, error) {
	groupConfig, err := decodeGroupConfig(row.GroupConfig)
	if err != nil {
		return Experiment{}, err
	}
	return Experiment{ID: row.ID, TenantID: row.TenantID, CourseID: pgtypex.Int8Value(row.CourseID), AuthorID: row.AuthorID, TemplateRef: template.ItemCode, TemplateVersion: template.ItemVersion, Name: row.Name, Description: row.Description, Components: components, CollabMode: row.CollabMode, GroupConfig: groupConfig, RequireReport: row.RequireReport, WizardStep: row.WizardStep, Status: row.Status, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt), UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}, nil
}

func instanceFromRow(row sqlcgen.ExperimentInstance) (ExperimentInstance, error) {
	sandboxes, err := decodeSandboxRefs(row.SandboxRefs)
	if err != nil {
		return ExperimentInstance{}, err
	}
	sims, err := decodeSimRefs(row.SimSessionRefs)
	if err != nil {
		return ExperimentInstance{}, err
	}
	return ExperimentInstance{ID: row.ID, TenantID: row.TenantID, ExperimentID: row.ExperimentID, OwnerAccountID: row.OwnerAccountID, GroupID: pgtypex.Int8Value(row.GroupID), GenerationID: row.GenerationID, SandboxRefs: sandboxes, SimSessionRefs: sims, Status: row.Status, StartedAt: pgtypex.FromTimestamptz(row.StartedAt), FinishedAt: pgtypex.FromTimestamptz(row.FinishedAt), LastActiveAt: pgtypex.FromTimestamptz(row.LastActiveAt)}.withResourceIdentity(), nil
}

// groupFromRows 组合小组和成员列表。
func groupFromRows(row sqlcgen.ExperimentGroup, members []sqlcgen.GroupMember) ExperimentGroup {
	out := ExperimentGroup{ID: row.ID, TenantID: row.TenantID, ExperimentID: row.ExperimentID, Name: row.Name}
	out.Members = make([]GroupMember, 0, len(members))
	for _, member := range members {
		out.Members = append(out.Members, groupMemberFromRow(member))
	}
	return out
}

// groupMemberFromRow 转换小组成员行。
func groupMemberFromRow(row sqlcgen.GroupMember) GroupMember {
	return GroupMember{TenantID: row.TenantID, GroupID: row.GroupID, StudentID: row.StudentID, Role: row.Role}
}

// checkpointFromRow 转换检查点结果行。
func checkpointFromRow(row sqlcgen.ListCheckpointResultsRow) (CheckpointResult, error) {
	bindingOutput, err := decodeOptionalMap(row.BindingOutput)
	if err != nil {
		return CheckpointResult{}, err
	}
	return CheckpointResult{SubmissionID: row.SubmissionID, TenantID: row.TenantID, InstanceID: row.InstanceID, CheckpointID: row.CheckpointID, JudgeTaskRef: optionalDatabaseIDRef(row.JudgeTaskID), Passed: row.Passed, Score: row.Score, DetailRef: pgtypex.TextValue(row.DetailRef), BindingOutput: bindingOutput, JudgedAt: pgtypex.FromTimestamptz(row.JudgedAt)}, nil
}

// checkpointFromUpsertRow 转换检查点 upsert 返回行。
func checkpointFromUpsertRow(row sqlcgen.UpsertCheckpointResultRow) (CheckpointResult, error) {
	bindingOutput, err := decodeOptionalMap(row.BindingOutput)
	if err != nil {
		return CheckpointResult{}, err
	}
	return CheckpointResult{SubmissionID: row.SubmissionID, TenantID: row.TenantID, InstanceID: row.InstanceID, CheckpointID: row.CheckpointID, JudgeTaskRef: optionalDatabaseIDRef(row.JudgeTaskID), Passed: row.Passed, Score: row.Score, DetailRef: pgtypex.TextValue(row.DetailRef), BindingOutput: bindingOutput, JudgedAt: pgtypex.FromTimestamptz(row.JudgedAt)}, nil
}

func optionalDatabaseIDRef(value pgtype.Int8) string {
	if !value.Valid || value.Int64 <= 0 {
		return ""
	}
	return ids.Format(value.Int64)
}

// reportFromUpsertRow 转换报告提交返回行。
func reportFromUpsertRow(row sqlcgen.UpsertExperimentReportRow) ExperimentReport {
	return ExperimentReport{TenantID: row.TenantID, InstanceID: row.InstanceID, StudentID: row.StudentID, ContentRef: row.ContentRef, ManualScore: row.ManualScore, Comment: pgtypex.TextValue(row.Comment), Status: row.Status, SubmittedAt: pgtypex.FromTimestamptz(row.SubmittedAt)}
}

// reportFromGradeRow 转换报告批改返回行。
func reportFromGradeRow(row sqlcgen.GradeExperimentReportRow) ExperimentReport {
	return ExperimentReport{TenantID: row.TenantID, InstanceID: row.InstanceID, StudentID: row.StudentID, ContentRef: row.ContentRef, ManualScore: row.ManualScore, Comment: pgtypex.TextValue(row.Comment), Status: row.Status, SubmittedAt: pgtypex.FromTimestamptz(row.SubmittedAt)}
}

// reportFromListRow 转换报告列表返回行。
func reportFromListRow(row sqlcgen.ListExperimentReportsRow) ExperimentReport {
	return ExperimentReport{TenantID: row.TenantID, InstanceID: row.InstanceID, StudentID: row.StudentID, ContentRef: row.ContentRef, ManualScore: row.ManualScore, Comment: pgtypex.TextValue(row.Comment), Status: row.Status, SubmittedAt: pgtypex.FromTimestamptz(row.SubmittedAt)}
}

// experimentEventOutbox 只转换持久化事件元数据，载荷由生产事务固化。
func experimentEventOutbox(row sqlcgen.ExperimentEventOutbox) (ExperimentEventOutbox, error) {
	subject, err := experimentEventSubjectName(row.Subject)
	if err != nil {
		return ExperimentEventOutbox{}, err
	}
	var header struct {
		TraceID string `json:"trace_id"`
	}
	if err := jsonvalue.Decode(row.Payload, &header); err != nil {
		return ExperimentEventOutbox{}, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	if strings.TrimSpace(header.TraceID) == "" {
		return ExperimentEventOutbox{}, apperr.ErrExperimentEventFailed.WithCause(fmt.Errorf("实验事件载荷缺少有效追踪号: outbox_id=%d", row.ID))
	}
	return ExperimentEventOutbox{ID: row.ID, TenantID: row.TenantID, ExperimentID: row.ExperimentID, AggregateID: row.AggregateID, EventRevision: row.EventRevision, Subject: subject, Payload: row.Payload, TraceID: header.TraceID, Status: row.Status, RetryCount: row.RetryCount, LastError: pgtypex.TextValue(row.LastError), LeaseToken: row.LeaseToken, LeaseUntil: pgtypex.FromTimestamptz(row.LeaseUntil)}, nil
}

// decodeGroupConfig 解析协作配置 JSON。
func decodeGroupConfig(raw []byte) (GroupConfig, error) {
	if len(raw) == 0 {
		return GroupConfig{}, nil
	}
	var out GroupConfig
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return GroupConfig{}, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	return out, nil
}

// decodeSandboxRefs 解析沙箱引用 JSON。
func decodeSandboxRefs(raw []byte) ([]SandboxRef, error) {
	var out []SandboxRef
	if len(raw) == 0 {
		return []SandboxRef{}, nil
	}
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return nil, apperr.ErrExperimentInstanceInvalid.WithCause(err)
	}
	if out == nil {
		return []SandboxRef{}, nil
	}
	return out, nil
}

// decodeSimRefs 解析仿真引用 JSON。
func decodeSimRefs(raw []byte) ([]SimSessionRef, error) {
	var out []SimSessionRef
	if len(raw) == 0 {
		return []SimSessionRef{}, nil
	}
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return nil, apperr.ErrExperimentInstanceInvalid.WithCause(err)
	}
	if out == nil {
		return []SimSessionRef{}, nil
	}
	return out, nil
}

// decodeOptionalMap 解析可选 JSON 对象,用于检查点参数绑定输出。
func decodeOptionalMap(raw []byte) (map[string]any, error) {
	out := map[string]any{}
	if len(raw) == 0 {
		return out, nil
	}
	if err := jsonvalue.Decode(raw, &out); err != nil {
		return nil, apperr.ErrExperimentCheckpointInvalid.WithCause(err)
	}
	return out, nil
}
