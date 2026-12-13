// sandbox row_convert 文件负责 sqlc 行类型到 M2 内部领域模型的纯映射。
package sandbox

import (
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/sandbox/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/jsonvalue"
)

func sandboxAccessProfileCode(profile string) (int16, error) {
	switch contracts.SandboxAccessProfile(profile) {
	case contracts.SandboxAccessExperiment:
		return 1, nil
	case contracts.SandboxAccessContestSolve:
		return 2, nil
	case contracts.SandboxAccessContestBattle:
		return 3, nil
	case contracts.SandboxAccessVulnerabilityPrevalidate:
		return 4, nil
	case contracts.SandboxAccessJudgePrivate:
		return 5, nil
	default:
		return 0, fmt.Errorf("unknown sandbox access profile %q", profile)
	}
}

func sandboxAccessProfileName(code int16) (string, error) {
	switch code {
	case 1:
		return string(contracts.SandboxAccessExperiment), nil
	case 2:
		return string(contracts.SandboxAccessContestSolve), nil
	case 3:
		return string(contracts.SandboxAccessContestBattle), nil
	case 4:
		return string(contracts.SandboxAccessVulnerabilityPrevalidate), nil
	case 5:
		return string(contracts.SandboxAccessJudgePrivate), nil
	default:
		return "", fmt.Errorf("unknown sandbox access profile code %d", code)
	}
}

func sandboxLifecycleEventCode(eventType string) (int16, error) {
	switch eventType {
	case SandboxLifecycleEventImageRevoked:
		return 1, nil
	case SandboxLifecycleEventRecycled:
		return 2, nil
	default:
		return 0, fmt.Errorf("unknown sandbox lifecycle event type %q", eventType)
	}
}

func sandboxLifecycleEventName(code int16) (string, error) {
	switch code {
	case 1:
		return SandboxLifecycleEventImageRevoked, nil
	case 2:
		return SandboxLifecycleEventRecycled, nil
	default:
		return "", fmt.Errorf("unknown sandbox lifecycle event type code %d", code)
	}
}

// runtimeFromRow 把 sqlc runtime 行转换为内部 Runtime 模型。
func runtimeFromRow(row sqlcgen.RuntimeReadiness) (Runtime, error) {
	var spec AdapterSpec
	if len(row.AdapterSpec) > 0 {
		if err := jsonvalue.DecodeKnownFields(row.AdapterSpec, &spec); err != nil {
			return Runtime{}, err
		}
	}
	return Runtime{
		ID:              row.ID,
		Code:            row.Code,
		Name:            row.Name,
		Eco:             row.Eco,
		AdapterLevel:    row.AdapterLevel,
		AdapterSpec:     spec,
		CapabilityImpl:  pgtypex.TextValue(row.CapabilityImpl),
		PluginRef:       pgtypex.TextValue(row.PluginRef),
		ExecutionDigest: row.ExecutionDigest,
		SelftestStatus:  row.SelftestStatus,
		Status:          row.Status,
	}, nil
}

// runtimeImageFromRow 把 sqlc runtime_image 行转换为内部 RuntimeImage 模型。
func runtimeImageFromRow(row sqlcgen.RuntimeImageReadiness) RuntimeImage {
	return RuntimeImage{
		ID:              row.ID,
		RuntimeID:       row.RuntimeID,
		ImageURL:        row.ImageUrl,
		Version:         row.Version,
		Status:          row.Status,
		ExecutionDigest: row.ExecutionDigest,
		SelftestStatus:  row.SelftestStatus,
	}
}

func runtimeVerificationFromRow(runtimeID, imageID int64, executionDigest string, status int16, detail []byte) RuntimeVerification {
	return RuntimeVerification{RuntimeID: runtimeID, ImageID: imageID, ExecutionDigest: executionDigest, SelftestStatus: status, SelftestDetail: jsonx.RawMessage(detail)}
}

// compositionPrepullFromValues 把组合预拉取证明行转换为内部模型。
func compositionPrepullFromValues(targetKey, compositionDigest string, status int16, attemptID string, imageClosure any, desiredNodes, readyNodes int32, detail []byte, startedAt pgtype.Timestamptz) (CompositionPrepull, error) {
	closure := []byte(nil)
	switch value := imageClosure.(type) {
	case []byte:
		closure = value
	case string:
		closure = []byte(value)
	case nil:
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return CompositionPrepull{}, fmt.Errorf("\u7f16\u7801\u7ec4\u5408\u955c\u50cf\u95ed\u5305\u5931\u8d25: %w", err)
		}
		closure = encoded
	}
	return CompositionPrepull{
		TargetKey:         targetKey,
		CompositionDigest: compositionDigest,
		Status:            status,
		AttemptID:         attemptID,
		ImageClosure:      jsonx.RawMessage(closure),
		DesiredNodes:      desiredNodes,
		ReadyNodes:        readyNodes,
		Detail:            jsonx.RawMessage(detail),
		StartedAt:         timex.FromTimestamptz(startedAt),
	}, nil
}

// toolFromRow 把 sqlc tool 行转换为内部 Tool 模型。
func toolFromValues(id int64, code, name, category string, kind int16, ecoTags []string, raw []byte, status int16) (Tool, error) {
	var spec ToolResourceSpec
	if len(raw) > 0 {
		if err := jsonvalue.DecodeKnownFields(raw, &spec); err != nil {
			return Tool{}, err
		}
	}
	return Tool{
		ID:           id,
		Code:         code,
		Name:         name,
		Category:     category,
		Kind:         kind,
		EcoTags:      ecoTags,
		ResourceSpec: spec,
		Status:       status,
	}, nil
}

// sandboxFromRow 把 sqlc sandbox 行转换为内部 Sandbox 快照。
func sandboxFromRow(row sqlcgen.Sandbox, compositionSnapshot []byte, sharedAccountIDs []int64) (Sandbox, error) {
	accessProfile, err := sandboxAccessProfileName(row.AccessProfile)
	if err != nil {
		return Sandbox{}, err
	}
	codeHash := ""
	if row.CodeHash != nil {
		var err error
		codeHash, err = pkgcrypto.SHA256HexFromBytes(row.CodeHash)
		if err != nil {
			return Sandbox{}, fmt.Errorf("沙箱 %d 的 code_hash 数据异常: %w", row.ID, err)
		}
	}
	domains, err := stringArrayFromJSON(row.SnapshotDomains)
	if err != nil {
		return Sandbox{}, err
	}
	return Sandbox{
		ID:                    row.ID,
		TenantID:              row.TenantID,
		Namespace:             "sbx-" + ids.Format(row.ID),
		SourceRef:             row.SourceRef,
		ScopeRef:              row.ScopeRef,
		CompositionDigest:     row.CompositionDigest,
		CompositionSnapshot:   json.RawMessage(append([]byte(nil), compositionSnapshot...)),
		AccessProfile:         accessProfile,
		OwnerAccountID:        row.OwnerAccountID,
		SharedAccountIDs:      append([]int64{}, sharedAccountIDs...),
		Phase:                 row.Phase,
		Status:                row.Status,
		PreparationOutcome:    pgtypex.Int2Value(row.PreparationOutcome),
		PreparationFinishedAt: timex.FromTimestamptz(row.PreparationFinishedAt),
		SnapshotEnabled:       row.SnapshotEnabled,
		CodeStorageKey:        row.CodeStorageKey,
		CodeHash:              codeHash,
		recycleSaved:          row.RecycleSaved,
		imageSecurityRevoked:  row.ImageSecurityRevoked,
		WorkspaceRevision:     row.WorkspaceRevision,
		InitCodeRef:           pgtypex.TextValue(row.InitCodeRef),
		InitScriptRef:         pgtypex.TextValue(row.InitScriptRef),
		SnapshotRef:           pgtypex.TextValue(row.SnapshotRef),
		SnapshotDomains:       domains,
		SnapshotCreatedAt:     timex.FromTimestamptz(row.SnapshotCreatedAt),
		SnapshotExpireAt:      timex.FromTimestamptz(row.SnapshotExpireAt),
		KeepAliveUntil:        timex.FromTimestamptz(row.KeepAliveUntil),
		LastActiveAt:          timex.FromTimestamptz(row.LastActiveAt),
		ExpireAt:              timex.FromTimestamptz(row.ExpireAt),
		CreatedAt:             timex.FromTimestamptz(row.CreatedAt),
		UpdatedAt:             timex.FromTimestamptz(row.UpdatedAt),
		resourceLeaseToken:    row.ResourceLeaseToken,
		resourceLeaseUntil:    timex.FromTimestamptz(row.ResourceLeaseUntil),
	}, nil
}

// quotaFromRow 把 sqlc tenant_quota 行转换为内部 TenantQuota 模型。
func quotaFromRow(row sqlcgen.TenantQuotum) TenantQuota {
	return TenantQuota{
		TenantID:                row.TenantID,
		MaxConcurrentSandbox:    row.MaxConcurrentSandbox,
		MaxCPU:                  row.MaxCpu,
		MaxMemoryMB:             row.MaxMemoryMb,
		IdleTimeoutMin:          row.IdleTimeoutMin,
		MaxLifetimeMin:          row.MaxLifetimeMin,
		MaxKeepaliveMin:         row.MaxKeepaliveMin,
		MaxSnapshotRetentionMin: row.MaxSnapshotRetentionMin,
	}
}

// sandboxLifecycleOutbox 把 sqlc 生命周期 outbox 行转换为内部模型。
func sandboxLifecycleOutbox(row sqlcgen.CreateSandboxLifecycleOutboxRow) (SandboxLifecycleOutbox, error) {
	eventType, err := sandboxLifecycleEventName(row.EventType)
	if err != nil {
		return SandboxLifecycleOutbox{}, err
	}
	return SandboxLifecycleOutbox{ID: row.ID, TenantID: row.TenantID, SandboxID: row.SandboxID, SourceRef: row.SourceRef, ScopeRef: row.ScopeRef, Reason: row.Reason, TraceID: row.TraceID, EventType: eventType, OccurredAt: timex.FromTimestamptz(row.OccurredAt), Status: row.Status, RetryCount: row.RetryCount, LastError: pgtypex.TextValue(row.LastError), LeaseToken: row.LeaseToken, LeaseUntil: timex.FromTimestamptz(row.LeaseUntil)}, nil
}

// toolResourceSpecFromJSON 解析已入库工具 WorkloadSpec,失败时显式交给调用链处理。
func toolResourceSpecFromJSON(raw []byte) (ToolResourceSpec, error) {
	var spec ToolResourceSpec
	if len(raw) == 0 {
		return spec, nil
	}
	if err := jsonvalue.DecodeKnownFields(raw, &spec); err != nil {
		return ToolResourceSpec{}, err
	}
	return spec, nil
}

// stringArrayFromJSON 从 JSONB 字符串数组提取快照卷域,解析失败时显式返回错误。
func stringArrayFromJSON(raw []byte) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	var out []string
	if err := jsonvalue.Decode(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
