// judge service_spec 文件解析并校验判题器 resource_spec 与提交契约。
package judge

import (
	"encoding/json"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/workload"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/jsonvalue"
)

// JudgerExecutionSpec 描述平台管理员提交的受控执行策略，不包含持久化组合快照。
type JudgerExecutionSpec struct {
	GenesisRef        string                                `json:"genesis_ref,omitempty"`
	InitScriptRef     string                                `json:"init_script_ref,omitempty"`
	Command           []string                              `json:"command,omitempty"`
	ExecTarget        string                                `json:"exec_target,omitempty"`
	ExecutionSidecars []contracts.SandboxPrivateSidecarSpec `json:"execution_sidecars,omitempty"`
	MaxRetries        int32                                 `json:"max_retries,omitempty"`
	SuiteArchiveName  string                                `json:"suite_archive_name,omitempty"`
	Selftest          map[string]any                        `json:"selftest,omitempty"`
}

// JudgerResourceSpec combines stored execution policy with M2-owned immutable facts.
type JudgerResourceSpec struct {
	// DisabledReason 区分依赖/自检导致的自动停用与管理员主动停用。
	DisabledReason string `json:"disabled_reason,omitempty"`
	// 没有 Digest 时仅保留组合与私有容器声明,不可执行。
	CompositionSnapshot contracts.SandboxCompositionSnapshot `json:"composition_snapshot,omitzero"`
	GenesisRef          string                               `json:"genesis_ref,omitempty"`
	InitScriptRef       string                               `json:"init_script_ref,omitempty"`
	Command             []string                             `json:"command,omitempty"`
	ExecTarget          string                               `json:"exec_target,omitempty"`
	MaxRetries          int32                                `json:"max_retries,omitempty"`
	SuiteArchiveName    string                               `json:"suite_archive_name,omitempty"`
	Selftest            map[string]any                       `json:"selftest,omitempty"`
}

type pendingJudgerComposition struct {
	Spec            contracts.SandboxCompositionSpec      `json:"spec"`
	PrivateSidecars []contracts.SandboxPrivateSidecarSpec `json:"private_sidecars,omitempty"`
}

type storedJudgerResourceSpec struct {
	DisabledReason     string                    `json:"disabled_reason,omitempty"`
	PendingComposition *pendingJudgerComposition `json:"pending_composition,omitempty"`
	GenesisRef         string                    `json:"genesis_ref,omitempty"`
	InitScriptRef      string                    `json:"init_script_ref,omitempty"`
	Command            []string                  `json:"command,omitempty"`
	ExecTarget         string                    `json:"exec_target,omitempty"`
	MaxRetries         int32                     `json:"max_retries,omitempty"`
	SuiteArchiveName   string                    `json:"suite_archive_name,omitempty"`
	Selftest           map[string]any            `json:"selftest,omitempty"`
}

// StorageJSON keeps policy and pending input; compiled private containers belong to M2.
func (s JudgerResourceSpec) StorageJSON() ([]byte, error) {
	stored := storedJudgerResourceSpec{
		GenesisRef: s.GenesisRef, InitScriptRef: s.InitScriptRef, Command: s.Command, ExecTarget: s.ExecTarget,
		MaxRetries: s.MaxRetries, SuiteArchiveName: s.SuiteArchiveName, Selftest: s.Selftest, DisabledReason: s.DisabledReason,
	}
	if s.CompositionSnapshot.Digest == "" && s.CompositionSnapshot.Spec.ID != "" {
		stored.PendingComposition = &pendingJudgerComposition{Spec: s.CompositionSnapshot.Spec, PrivateSidecars: s.CompositionSnapshot.PrivateSidecars}
	}
	return json.Marshal(stored)
}

// parseJudgerExecutionSpec 解析并校验平台管理员提交的执行策略。
func parseJudgerExecutionSpec(raw []byte, typ int16, hasChain bool) (JudgerExecutionSpec, error) {
	spec := JudgerExecutionSpec{}
	if len(raw) > 0 {
		if err := jsonvalue.DecodeKnownFields(raw, &spec); err != nil {
			return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid.WithCause(err)
		}
	}
	if spec.MaxRetries < 0 {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if hasChain != (strings.TrimSpace(spec.GenesisRef) != "") {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if typ == JudgerTypeTestcase || typ == JudgerTypeStaticScan {
		if !workload.ValidNonShellCommand(spec.Command) {
			return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
		}
		if strings.TrimSpace(spec.ExecTarget) == "" || len(spec.ExecutionSidecars) == 0 {
			return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
		}
		if !safeExecTarget(spec.ExecTarget) {
			return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
		}
	}
	if typ == JudgerTypeManual && len(spec.Command) > 0 {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	return spec, nil
}

func parseJudgerResourceSpec(raw []byte, typ int16, runtimeRequired bool, snapshot contracts.SandboxCompositionSnapshot) (JudgerResourceSpec, error) {
	var stored storedJudgerResourceSpec
	if len(raw) > 0 {
		if err := jsonvalue.DecodeKnownFields(raw, &stored); err != nil {
			return JudgerResourceSpec{}, apperr.ErrJudgerConfigInvalid.WithCause(err)
		}
	}
	if stored.PendingComposition != nil {
		if snapshot.Digest != "" {
			return JudgerResourceSpec{}, apperr.ErrJudgerConfigInvalid
		}
		snapshot.Spec = stored.PendingComposition.Spec
		snapshot.PrivateSidecars = stored.PendingComposition.PrivateSidecars
	}
	spec := JudgerResourceSpec{
		CompositionSnapshot: snapshot, DisabledReason: stored.DisabledReason,
		GenesisRef: stored.GenesisRef, InitScriptRef: stored.InitScriptRef, Command: stored.Command,
		ExecTarget: stored.ExecTarget,
		MaxRetries: stored.MaxRetries, SuiteArchiveName: stored.SuiteArchiveName, Selftest: stored.Selftest,
	}
	if spec.MaxRetries < 0 {
		return JudgerResourceSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if !judgerNeedsSandbox(typ, runtimeRequired) {
		if stored.PendingComposition != nil || snapshot.Digest != "" || snapshot.Spec.ID != "" || len(snapshot.Spec.Runtimes) > 0 || len(snapshot.PrivateSidecars) > 0 ||
			(typ == JudgerTypeManual && len(spec.Command) > 0) {
			return JudgerResourceSpec{}, apperr.ErrJudgerConfigInvalid
		}
		return spec, nil
	}
	if strings.TrimSpace(spec.CompositionSnapshot.Digest) == "" {
		return spec, nil
	}
	digest, err := contracts.CanonicalSnapshotDigest(spec.CompositionSnapshot)
	if err != nil || digest != spec.CompositionSnapshot.Digest || spec.CompositionSnapshot.Spec.AccessProfile != contracts.SandboxAccessJudgePrivate || !validJudgerChains(typ, runtimeRequired, spec.CompositionSnapshot.Spec) || (len(spec.CompositionSnapshot.Spec.Runtimes) > 0) != (strings.TrimSpace(spec.GenesisRef) != "") {
		return JudgerResourceSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if typ == JudgerTypeTestcase || typ == JudgerTypeStaticScan {
		if !workload.ValidNonShellCommand(spec.Command) || !safeExecTarget(spec.ExecTarget) || len(snapshot.PrivateSidecars) == 0 {
			return JudgerResourceSpec{}, apperr.ErrJudgerConfigInvalid
		}
	}
	return spec, nil
}

// validateJudgerRequest 校验判题器注册请求，并返回已解析的执行策略。
func validateJudgerRequest(req JudgerRequest) (JudgerExecutionSpec, error) {
	if !codePattern.MatchString(strings.TrimSpace(req.Code)) || strings.TrimSpace(req.Name) == "" {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if req.Type < JudgerTypeTestcase || req.Type > JudgerTypeManual {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if req.TimeoutSec <= 0 {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if req.Status != JudgerStatusAvailable && req.Status != JudgerStatusDisabled {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	if judgerNeedsSandbox(req.Type, req.RuntimeRequired) {
		if !validJudgerChains(req.Type, req.RuntimeRequired, req.Composition) || strings.TrimSpace(req.Composition.ID) == "" || req.Composition.AccessProfile != contracts.SandboxAccessJudgePrivate {
			return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
		}
		for _, runtime := range req.Composition.Runtimes {
			if strings.TrimSpace(runtime.InstanceCode) == "" || strings.TrimSpace(runtime.Code) == "" || strings.TrimSpace(runtime.ImageVersion) == "" {
				return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
			}
		}
	} else if strings.TrimSpace(req.Composition.ID) != "" || len(req.Composition.Runtimes) != 0 {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	execution, err := parseJudgerExecutionSpec(req.ResourceSpec, req.Type, len(req.Composition.Runtimes) > 0)
	if err != nil {
		return JudgerExecutionSpec{}, err
	}
	if !judgerNeedsSandbox(req.Type, req.RuntimeRequired) && len(execution.ExecutionSidecars) > 0 {
		return JudgerExecutionSpec{}, apperr.ErrJudgerConfigInvalid
	}
	return execution, nil
}

func validJudgerChains(typ int16, runtimeRequired bool, spec contracts.SandboxCompositionSpec) bool {
	return !(runtimeRequired || typ == JudgerTypeOnchainAssert) || len(spec.Runtimes) > 0
}

// judgerNeedsSandbox 统一判定判题器是否必须冻结 M2 judge-private 环境快照。
func judgerNeedsSandbox(typ int16, runtimeRequired bool) bool {
	return typ != JudgerTypeTheoryQuestion && (runtimeRequired || typ == JudgerTypeTestcase || typ == JudgerTypeOnchainAssert || typ == JudgerTypeStaticScan)
}

// validateSubmitRequest 校验内部判题提交契约。
func validateSubmitRequest(req contracts.JudgeSubmitRequest) error {
	if req.TenantID <= 0 || req.SubmitterTenantID <= 0 || req.SubmitterID <= 0 ||
		strings.TrimSpace(req.ItemCode) == "" || strings.TrimSpace(req.ItemVersion) == "" ||
		!auth.ValidSourceRef(req.SourceRef) {
		return apperr.ErrJudgeSubmitInvalid
	}
	if strings.TrimSpace(req.CodeHash) != "" && !pkgcrypto.ValidSHA256Hex(req.CodeHash) {
		return apperr.ErrJudgeSubmitInvalid
	}
	mode, err := normalizedSandboxMode(req.SandboxMode)
	if err != nil {
		return err
	}
	if mode == JudgeSandboxModeReuse && strings.TrimSpace(req.TargetSandboxRef) == "" {
		return apperr.ErrJudgeSubmitInvalid
	}
	if mode == JudgeSandboxModeReuse && !auth.ValidSourceRef(strings.TrimSpace(req.SandboxSourceRef)) {
		return apperr.ErrJudgeSubmitInvalid
	}
	if mode == JudgeSandboxModeFresh && strings.TrimSpace(req.TargetSandboxRef) != "" {
		return apperr.ErrJudgeSubmitInvalid
	}
	if mode == JudgeSandboxModeFresh && strings.TrimSpace(req.SandboxSourceRef) != "" {
		return apperr.ErrJudgeSubmitInvalid
	}
	if mode == JudgeSandboxModeFresh && strings.TrimSpace(req.SandboxCompositionDigest) != "" {
		return apperr.ErrJudgeSubmitInvalid
	}
	return nil
}

// normalizedSandboxMode 统一解析 fresh/reuse 文本为内部枚举。
func normalizedSandboxMode(mode string) (int16, error) {
	switch strings.TrimSpace(mode) {
	case "", contracts.JudgeSandboxModeFresh:
		return JudgeSandboxModeFresh, nil
	case contracts.JudgeSandboxModeReuse:
		return JudgeSandboxModeReuse, nil
	default:
		return 0, apperr.ErrJudgeSubmitInvalid
	}
}

// judgerRequiresCode 统一判定判题任务是否必须携带提交代码对象。
func judgerRequiresCode(typ int16, mode int16) bool {
	switch typ {
	case JudgerTypeTestcase, JudgerTypeStaticScan:
		return true
	case JudgerTypeOnchainAssert:
		return mode == JudgeSandboxModeFresh
	default:
		return false
	}
}

// maxRetriesForJudger 选择判题器配置或全局默认重试次数。
func maxRetriesForJudger(j Judger, defaultMax int) int32 {
	if j.ResourceSpec.MaxRetries > 0 {
		return j.ResourceSpec.MaxRetries
	}
	if defaultMax < 0 {
		return 0
	}
	maxRetries, ok := intx.Int32(defaultMax)
	if !ok {
		return 0
	}
	return maxRetries
}

// safeExecTarget 校验内部执行目标是 pod/container 形式的受控 DNS 标签。
func safeExecTarget(target string) bool {
	parts := strings.Split(strings.TrimSpace(target), "/")
	if len(parts) != 2 {
		return false
	}
	return codePattern.MatchString(parts[0]) && codePattern.MatchString(parts[1])
}
