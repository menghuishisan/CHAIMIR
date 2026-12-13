// judge row_convert 文件负责 sqlc 行到 M3 领域模型的纯转换。
package judge

import (
	"fmt"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/judge/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/jsonvalue"

	"github.com/jackc/pgx/v5/pgtype"
)

func judgeSourceScopeCode(scope string) (int16, error) {
	switch scope {
	case contracts.JudgeSourceScopeTeaching:
		return JudgeSourceScopeTeaching, nil
	case contracts.JudgeSourceScopeExperiment:
		return JudgeSourceScopeExperiment, nil
	case contracts.JudgeSourceScopeContest:
		return JudgeSourceScopeContest, nil
	default:
		return 0, fmt.Errorf("unknown judge source scope %q", scope)
	}
}

func judgeSourceScopeName(code int16) (string, error) {
	switch code {
	case JudgeSourceScopeTeaching:
		return contracts.JudgeSourceScopeTeaching, nil
	case JudgeSourceScopeExperiment:
		return contracts.JudgeSourceScopeExperiment, nil
	case JudgeSourceScopeContest:
		return contracts.JudgeSourceScopeContest, nil
	default:
		return "", fmt.Errorf("unknown judge source scope code %d", code)
	}
}

// judgerFromRow 转换平台级判题器定义。
func judgerFromRow(row sqlcgen.Judger, snapshot contracts.SandboxCompositionSnapshot) (Judger, error) {
	spec, err := parseJudgerResourceSpec(row.ResourceSpec, row.Type, row.RuntimeRequired, snapshot)
	if err != nil {
		return Judger{}, err
	}
	return Judger{
		ID:              row.ID,
		Code:            row.Code,
		Name:            row.Name,
		Type:            row.Type,
		RuntimeRequired: row.RuntimeRequired,
		TimeoutSec:      row.TimeoutSec,
		ResourceSpec:    spec,
		SelftestStatus:  row.SelftestStatus,
		Status:          row.Status,
		UpdatedAt:       timex.FromTimestamptz(row.UpdatedAt),
	}, nil
}

// taskFromRow 转换任务行并解析输入快照。
func taskFromRow(row sqlcgen.GetJudgeTaskRow, composition contracts.SandboxCompositionSnapshot) (JudgeTask, error) {
	sourceScope, err := judgeSourceScopeName(row.SourceScope)
	if err != nil {
		return JudgeTask{}, err
	}
	snapshot, err := decodeSnapshot(row.InputSnapshot)
	if err != nil {
		return JudgeTask{}, err
	}
	snapshot.CompositionSnapshot = composition
	codeHash := ""
	if row.CodeHash != nil {
		codeHash, err = pkgcrypto.SHA256HexFromBytes(row.CodeHash)
		if err != nil {
			return JudgeTask{}, fmt.Errorf("判题任务 %d 的 code_hash 数据异常: %w", row.ID, err)
		}
	}
	sandboxMode := JudgeSandboxModeFresh
	if row.TargetSandboxID.Valid {
		sandboxMode = JudgeSandboxModeReuse
	}
	return JudgeTask{
		ID:                row.ID,
		TenantID:          row.TenantID,
		JudgerID:          row.JudgerID,
		SourceRef:         row.SourceRef,
		SourceOwnerID:     row.SourceOwnerID,
		SourceCourseID:    row.SourceCourseID,
		SourceScope:       sourceScope,
		SubmitterTenantID: row.SubmitterTenantID,
		SubmitterID:       row.SubmitterID,
		ProblemRef:        row.ProblemRef,
		CodeStorageKey:    row.CodeStorageKey,
		CodeHash:          codeHash,
		InputSnapshot:     snapshot,
		SandboxMode:       sandboxMode,
		TargetSandboxRef:  optionalSandboxIDRef(row.TargetSandboxID),
		Priority:          row.Priority,
		Status:            row.Status,
		RetryCount:        row.RetryCount,
		MaxRetries:        row.MaxRetries,
		LastError:         pgtypex.TextValue(row.LastError),
		CreatedAt:         timex.FromTimestamptz(row.CreatedAt),
		UpdatedAt:         timex.FromTimestamptz(row.UpdatedAt),
		LeaseToken:        row.LeaseToken,
		LeaseUntil:        timex.FromTimestamptz(row.LeaseUntil),
	}, nil
}

func optionalSandboxIDRef(value pgtype.Int8) string {
	if !value.Valid || value.Int64 <= 0 {
		return ""
	}
	return ids.Format(value.Int64)
}

// taskInfoFromJoined 转换带可选结果的查询行。
func taskInfoFromJoined(row sqlcgen.GetJudgeTaskWithResultRow, composition contracts.SandboxCompositionSnapshot) (JudgeTaskInfo, error) {
	task, err := taskFromRow(sqlcgen.GetJudgeTaskRow{
		ID:                row.ID,
		TenantID:          row.TenantID,
		JudgerID:          row.JudgerID,
		SourceRef:         row.SourceRef,
		SourceOwnerID:     row.SourceOwnerID,
		SourceCourseID:    row.SourceCourseID,
		SourceScope:       row.SourceScope,
		SubmitterTenantID: row.SubmitterTenantID,
		SubmitterID:       row.SubmitterID,
		ProblemRef:        row.ProblemRef,
		CodeStorageKey:    row.CodeStorageKey,
		CodeHash:          row.CodeHash,
		InputSnapshot:     row.InputSnapshot,
		CompositionDigest: row.CompositionDigest,
		TargetSandboxID:   row.TargetSandboxID,
		Priority:          row.Priority,
		Status:            row.Status,
		RetryCount:        row.RetryCount,
		MaxRetries:        row.MaxRetries,
		LastError:         row.LastError,
		CreatedAt:         row.CreatedAt,
		UpdatedAt:         row.UpdatedAt,
		LeaseToken:        row.LeaseToken,
		LeaseUntil:        row.LeaseUntil,
	}, composition)
	if err != nil {
		return JudgeTaskInfo{}, err
	}
	info := JudgeTaskInfo{Task: task}
	if row.ResultVersion > 0 {
		details, err := decodeDetails(row.Details)
		if err != nil {
			return JudgeTaskInfo{}, err
		}
		replay, err := decodeReplayTrace(row.ReplayTrace)
		if err != nil {
			return JudgeTaskInfo{}, err
		}
		info.Result = &JudgeResult{
			TaskID:          task.ID,
			TenantID:        task.TenantID,
			Version:         row.ResultVersion,
			Passed:          row.Passed,
			Score:           row.Score,
			MaxScore:        row.MaxScore,
			Details:         details,
			Replay:          replay,
			JudgeSandboxRef: judgeSandboxRef(row.JudgeSandboxID),
			JudgedAt:        timex.FromTimestamptz(row.JudgedAt),
			IsRejudge:       row.IsRejudge,
		}
	}
	return info, nil
}

// fingerprintFromRow 转换查重特征行。
func fingerprintFromRow(row sqlcgen.FindExactFingerprintsRow) (SubmissionFingerprint, error) {
	codeHash, err := pkgcrypto.SHA256HexFromBytes(row.CodeHash)
	if err != nil {
		return SubmissionFingerprint{}, fmt.Errorf("判题指纹 %d 的 code_hash 数据异常: %w", row.ID, err)
	}
	vector := map[string]float64{}
	if len(row.SimVector) > 0 {
		if err := jsonvalue.Decode(row.SimVector, &vector); err != nil {
			return SubmissionFingerprint{}, err
		}
	}
	return SubmissionFingerprint{
		ID:                row.ID,
		TenantID:          row.TenantID,
		SourceRef:         row.SourceRef,
		ProblemRef:        row.ProblemRef,
		SubmitterTenantID: row.SubmitterTenantID,
		SubmitterID:       row.SubmitterID,
		CodeHash:          codeHash,
		SimVector:         vector,
		CreatedAt:         timex.FromTimestamptz(row.CreatedAt),
	}, nil
}

func fingerprintsFromRows(rows []sqlcgen.FindExactFingerprintsRow) ([]SubmissionFingerprint, error) {
	out := make([]SubmissionFingerprint, 0, len(rows))
	for _, row := range rows {
		item, err := fingerprintFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func judgeEventSubjectCode(subject string) (int16, error) {
	switch subject {
	case contracts.SubjectJudgeCompleted:
		return judgeEventSubjectCompleted, nil
	case contracts.SubjectJudgeFailed:
		return judgeEventSubjectFailed, nil
	default:
		return 0, fmt.Errorf("不支持的判题终态主题: %q", subject)
	}
}

func judgeEventSubjectName(subject int16) (string, error) {
	switch subject {
	case judgeEventSubjectCompleted:
		return contracts.SubjectJudgeCompleted, nil
	case judgeEventSubjectFailed:
		return contracts.SubjectJudgeFailed, nil
	default:
		return "", fmt.Errorf("不支持的判题终态主题编号: %d", subject)
	}
}

func outboxFromRow(row sqlcgen.JudgeEventOutbox) (JudgeEventOutbox, error) {
	subject, err := judgeEventSubjectName(row.Subject)
	if err != nil {
		return JudgeEventOutbox{}, err
	}
	return JudgeEventOutbox{
		ID: row.ID, TenantID: row.TenantID, TaskID: row.TaskID, Subject: subject, Payload: row.Payload,
		Status: row.Status, RetryCount: row.RetryCount, NextAttemptAt: timex.FromTimestamptz(row.NextAttemptAt),
		LastError: pgtypex.TextValue(row.LastError), LeaseToken: row.LeaseToken, LeaseUntil: timex.FromTimestamptz(row.LeaseUntil),
	}, nil
}

// decodeSnapshot 解码任务输入快照。
func decodeSnapshot(raw []byte) (JudgeInputSnapshot, error) {
	var out JudgeInputSnapshot
	if len(raw) == 0 {
		return out, nil
	}
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return JudgeInputSnapshot{}, err
	}
	return out, nil
}

// decodeDetails 解码判题结果详情。
func decodeDetails(raw []byte) ([]JudgeResultDetail, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []JudgeResultDetail
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// decodeReplayTrace 解码已持久化的链上回放轨迹,拒绝损坏数据继续进入跨模块结算。
func decodeReplayTrace(raw []byte) (contracts.JudgeReplayTrace, error) {
	if len(raw) == 0 {
		return contracts.JudgeReplayTrace{Actions: []contracts.JudgeReplayAction{}}, nil
	}
	var out contracts.JudgeReplayTrace
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return contracts.JudgeReplayTrace{}, err
	}
	if out.Actions == nil {
		out.Actions = []contracts.JudgeReplayAction{}
	}
	return out, nil
}
