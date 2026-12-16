package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/jsonvalue"

	"chaimir/internal/contracts/apperr"
	"chaimir/pkg/logging"
)

// RegisterRuntime 注册或更新运行时声明式适配器清单。
func (s *Service) RegisterRuntime(ctx context.Context, req RuntimeRequest) (Runtime, error) {
	spec, err := validateRuntimeRequest(req, s.cfg)
	if err != nil {
		return Runtime{}, err
	}
	applyBuiltinCapabilityDefault(&req, spec)
	var runtime Runtime
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		previous, err := tx.GetOrCreateRuntimeForUpdate(ctx, s.ids.Generate(), req, spec)
		if err != nil {
			return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
		}
		if req.Status == 0 {
			req.Status = previous.Status
		}
		runtime, err = tx.UpdateRuntime(ctx, previous.ID, req, spec)
		if err != nil {
			return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.runtime.upsert", "runtime", runtime.ID, map[string]any{"code": runtime.Code})
	}); err != nil {
		return Runtime{}, err
	}
	return runtime, nil
}

// UpdateRuntime 按路径 ID 更新运行时,防止请求体 code 误更新或新建其他运行时。
func (s *Service) UpdateRuntime(ctx context.Context, runtimeID int64, req RuntimeRequest) (Runtime, error) {
	if runtimeID <= 0 {
		return Runtime{}, apperr.ErrPathIDInvalid
	}
	spec, err := validateRuntimeRequest(req, s.cfg)
	if err != nil {
		if errors.Is(err, apperr.ErrSandboxRuntimeCreateInvalid) {
			return Runtime{}, apperr.ErrSandboxRuntimeUpdateInvalid
		}
		return Runtime{}, err
	}
	applyBuiltinCapabilityDefault(&req, spec)
	var runtime Runtime
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		existing, err := tx.GetRuntimeByIDForUpdate(ctx, runtimeID)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		if strings.TrimSpace(req.Code) != existing.Code {
			return apperr.ErrSandboxRuntimeUpdateInvalid
		}
		if req.Status == 0 {
			req.Status = existing.Status
		}
		runtime, err = tx.UpdateRuntime(ctx, runtimeID, req, spec)
		if err != nil {
			return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.runtime.update", "runtime", runtimeID, map[string]any{"code": runtime.Code})
	}); err != nil {
		return Runtime{}, err
	}
	return runtime, nil
}

// ListRuntimes 查询平台已登记运行时列表,并在同一事务里带回每个运行时的可用镜像版本数(列表卡片的接入进度用)。
func (s *Service) ListRuntimes(ctx context.Context) ([]Runtime, map[int64]int64, error) {
	var out []Runtime
	var availableImages map[int64]int64
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.ListRuntimes(ctx)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		availableImages, err = tx.CountAvailableRuntimeImages(ctx)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	return out, availableImages, nil
}

// GetRuntime 按 ID 查询单个运行时,供平台详情页深链和刷新使用。
func (s *Service) GetRuntime(ctx context.Context, runtimeID int64) (Runtime, error) {
	if runtimeID <= 0 {
		return Runtime{}, apperr.ErrSandboxRuntimeNotFound
	}
	var out Runtime
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.GetRuntimeByID(ctx, runtimeID)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		return nil
	}); err != nil {
		return Runtime{}, err
	}
	return out, nil
}

// RegisterRuntimeImage 登记运行时镜像版本并校验受控证明清单。
func (s *Service) RegisterRuntimeImage(ctx context.Context, runtimeID int64, req RuntimeImageRequest) (RuntimeImage, error) {
	if runtimeID <= 0 || req.Version == "" || req.Version != strings.TrimSpace(req.Version) ||
		utf8.RuneCountInString(req.Version) > 64 || strings.IndexFunc(req.Version, unicode.IsControl) >= 0 ||
		utf8.RuneCountInString(req.ImageURL) > 255 || s.cfg.AttestedDigest(req.ImageURL) == "" {
		return RuntimeImage{}, apperr.ErrSandboxImageCreateInvalid
	}
	var image RuntimeImage
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		if _, err := tx.GetRuntimeByIDForUpdate(ctx, runtimeID); err != nil {
			if storeerr.IsMissing(err) {
				return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
			}
			return apperr.ErrSandboxImagePersistFailed.WithCause(err)
		}
		var err error
		image, err = tx.CreateRuntimeImage(ctx, s.ids.Generate(), runtimeID, req)
		if err != nil {
			if errors.Is(err, apperr.ErrSandboxImageConflict) {
				return err
			}
			return apperr.ErrSandboxImagePersistFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.image.register", "runtime_image", image.ID, map[string]any{"image_url": image.ImageURL})
	}); err != nil {
		return RuntimeImage{}, err
	}
	return image, nil
}

// DisableRuntimeImage closes catalog selection while preserving frozen executions.
func (s *Service) DisableRuntimeImage(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	if runtimeID <= 0 || imageID <= 0 {
		return RuntimeImage{}, apperr.ErrSandboxImageDisableParamInvalid
	}
	var image RuntimeImage
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		if _, err := tx.GetRuntimeImageByIDForUpdate(ctx, runtimeID, imageID); err != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(err)
		}
		var err error
		image, err = tx.DisableRuntimeImage(ctx, runtimeID, imageID)
		if err != nil {
			return apperr.ErrSandboxImageDisableFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.image.disable", "runtime_image", imageID, map[string]any{"runtime_id": runtimeID})
	}); err != nil {
		return RuntimeImage{}, err
	}
	return image, nil
}

// ListRuntimeImages 查询指定运行时的镜像版本列表。
func (s *Service) ListRuntimeImages(ctx context.Context, runtimeID int64) ([]RuntimeImage, error) {
	if runtimeID <= 0 {
		return nil, apperr.ErrPathIDInvalid
	}
	var out []RuntimeImage
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.ListRuntimeImages(ctx, runtimeID)
		if err != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// RunRuntimeSelftest 创建临时沙箱执行运行时声明的接入即测命令并持久化结果。
func (s *Service) RunRuntimeSelftest(ctx context.Context, runtimeID, imageID int64) (RuntimeSelftestResponse, error) {
	return s.runRuntimeSelftest(ctx, runtimeID, imageID, false)
}

const RuntimeSelftestResultQueued = "queued"

var errSelftestAlreadyClaimed = errors.New("runtime selftest no longer queued")

// ReconcileRuntimeCatalogOnce runs onboarding checks queued by catalog synchronization.
func (s *Service) ReconcileRuntimeCatalogOnce(ctx context.Context) error {
	var candidates []RuntimeVerification
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		candidates, err = tx.ListRuntimeSelftestCandidates(ctx)
		return err
	}); err != nil {
		return err
	}
	var failures []error
	for _, proof := range candidates {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if !catalogSelftestDue(proof, time.Now()) {
			continue
		}
		_, err := s.runRuntimeSelftest(ctx, proof.RuntimeID, proof.ImageID, true)
		if err != nil && !errors.Is(err, errSelftestAlreadyClaimed) {
			failures = append(failures, fmt.Errorf("runtime %d image %d: %w", proof.RuntimeID, proof.ImageID, err))
		}
	}
	return errors.Join(failures...)
}

func catalogSelftestDue(proof RuntimeVerification, now time.Time) bool {
	var detail runtimeSelftestStoredDetail
	if jsonvalue.DecodeKnownFields(proof.SelftestDetail, &detail) != nil {
		return false
	}
	return (proof.SelftestStatus == RuntimeSelftestPending && detail.Result == RuntimeSelftestResultQueued) ||
		(detail.Result == "running" && detail.RetryAfterUnix > 0 && now.Unix() >= detail.RetryAfterUnix)
}

func (s *Service) runRuntimeSelftest(ctx context.Context, runtimeID, imageID int64, fromCatalog bool) (RuntimeSelftestResponse, error) {
	if runtimeID <= 0 || imageID <= 0 {
		return RuntimeSelftestResponse{}, apperr.ErrPathIDInvalid
	}
	if s.cfg.SelftestTimeoutSeconds <= 0 || s.cfg.SelftestRecycleTimeoutSeconds <= 0 || s.cfg.ReadyTimeoutSeconds <= 0 {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestRecycleConfigInvalid
	}
	attemptID := ids.Format(s.ids.Generate())
	var runtime Runtime
	var image RuntimeImage
	var workspaceSpec WorkspaceSpec
	var proof RuntimeVerification
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var txErr error
		runtime, txErr = tx.GetRuntimeByIDForUpdate(ctx, runtimeID)
		if txErr != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(txErr)
		}
		if !canPrepareRuntime(runtime.Status) || runtime.AdapterSpec.DisabledReason != "" {
			return apperr.ErrSandboxRuntimeUnavailable
		}
		image, txErr = tx.GetRuntimeImageByIDForUpdate(ctx, runtimeID, imageID)
		if txErr != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(txErr)
		}
		proof = RuntimeVerification{RuntimeID: runtimeID, ImageID: imageID, ExecutionDigest: runtime.ExecutionDigest}
		if fromCatalog {
			current, err := tx.GetRuntimeVerification(ctx, runtimeID, imageID, runtime.ExecutionDigest)
			if err != nil {
				return err
			}
			if !catalogSelftestDue(current, time.Now()) {
				return errSelftestAlreadyClaimed
			}
		}
		if image.Status != RuntimeImageStatusAvailable {
			return apperr.ErrSandboxRuntimeUnavailable
		}
		if err := validateRuntimeImages(s.cfg, runtime, image); err != nil {
			return err
		}
		workspaceSpec, txErr = newWorkspaceSpec(s.cfg)
		if txErr != nil {
			return apperr.ErrSandboxImageAttestationInvalid.WithCause(txErr)
		}
		detail := runtimeSelftestStoredDetail{Result: "running", Stage: "selftest", AttemptID: attemptID}
		budget := timeDurationSeconds(s.cfg.SelftestTimeoutSeconds) + timeDurationSeconds(s.cfg.SelftestRecycleTimeoutSeconds) + timeDurationSeconds(s.cfg.ReadyTimeoutSeconds)
		detail.RetryAfterUnix = time.Now().Add(budget).Unix() + 1
		startingDetail, txErr := jsonBytes(detail)
		if txErr != nil {
			return apperr.ErrSandboxSelftestFailed.WithCause(txErr)
		}
		_, txErr = tx.StartRuntimeSelftest(ctx, proof, startingDetail)
		if txErr != nil {
			return apperr.ErrSandboxSelftestFailed.WithCause(txErr)
		}
		return nil
	}); err != nil {
		return RuntimeSelftestResponse{}, err
	}
	instance := boundedSandboxName(runtime.Code, 63)
	runtime.AdapterSpec = MaterializeRuntimeTopology(instance, runtime.AdapterSpec)
	selftestID := s.ids.Generate()
	sb := Sandbox{
		ID:             selftestID,
		TenantID:       0,
		Namespace:      "sbx-selftest-" + ids.Format(selftestID),
		Phase:          SandboxPhaseAllocating,
		Status:         SandboxStatusCreating,
		OwnerAccountID: 0,
	}
	plan := CreateSandboxPlan{Workspace: workspaceSpec, Sandbox: sb, Runtimes: []RuntimePlan{{InstanceCode: instance, Runtime: runtime, Image: image}}}
	ctx = logging.WithAttrs(ctx, slog.Int64("runtime_id", runtimeID), slog.Int64("sandbox_id", sb.ID), slog.String("namespace", sb.Namespace), slog.String("attempt_id", attemptID))
	operationCtx, operationCancel := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.SelftestTimeoutSeconds))
	defer operationCancel()
	failureStage := "prepare"
	// 所有执行阶段共用执行预算,每步进入前复核;清理和写回另行计时。
	runStage := func(stage, target string, index int, run func() error) error {
		started := time.Now()
		stageErr := operationCtx.Err()
		if stageErr == nil {
			stageErr = run()
		}
		if stageErr == nil {
			stageErr = operationCtx.Err()
		}
		logPlatformSelftestStage(operationCtx, stage, started, stageErr, slog.String("exec_target", target), slog.Int("command_index", index))
		if stageErr != nil {
			failureStage = stage
			return fmt.Errorf("运行时自检%s阶段失败: %w", stage, stageErr)
		}
		return nil
	}
	var err error
	var native runtimeCapabilitySelftest
	if runtime.AdapterLevel >= RuntimeAdapterLevelStandard {
		err = runStage("capability", "", 0, func() error {
			var prepareErr error
			native, prepareErr = s.capabilities.prepareSelftest(runtime)
			return prepareErr
		})
	}
	resourcesRequested := false
	var workspace workspaceExecution
	if err == nil {
		err = runStage("prepare", "", 0, func() error {
			if err := validatePodTopology(&runtime.AdapterSpec); err != nil {
				return err
			}
			if err := validateRuntimeProtocolSelftest(runtime); err != nil {
				return err
			}
			var err error
			workspace, err = workspaceForPlan(plan)
			if err != nil {
				return err
			}
			archives, err := s.prepareInitArchives(operationCtx, sb, plan.Workspace.PublicAssets, plan.Runtimes)
			if err != nil {
				return err
			}
			if err := operationCtx.Err(); err != nil {
				return err
			}
			// Create may leave partial resources even when it returns an error.
			resourcesRequested = true
			return s.orchestrator.CreateSandboxResources(operationCtx, plan, archives)
		})
	}
	if err == nil && runtime.AdapterLevel == RuntimeAdapterLevelHosted {
		target := runtimeExecTarget(runtime)
		err = runStage("protocol", target, 0, func() error {
			return s.runRuntimeProtocolSelftest(operationCtx, sb, target, runtime.AdapterSpec.ProtocolSelftest)
		})
	}
	if err == nil {
		// 私有准备命令验证挂载卷，学生容器的普通自检仅验证临时目录。
		err = runStage("workspace", strings.TrimSpace(plan.Workspace.Workload.Ops.ScriptExecTarget), 0, func() error {
			return s.prepareWorkspaceBeforeAccess(operationCtx, sb, workspace)
		})
	}
	commands := runtimeSelftestCommands(runtime, workspace.ops)
	if err == nil && len(commands) == 0 {
		err = runStage("toolchain", "", 0, func() error { return apperr.ErrSandboxSelftestFailed })
	}
	// 先在运行时主容器执行 manifest 声明的工具链自检,再执行工作区和原生能力自检。
	// PrepullCommand 是目录把 manifest selftest.commands 固化后的唯一命令来源,
	// 不能只把它用于预拉取而在平台自检中遗漏,否则“自检通过”不代表用户环境可用。
	for index, command := range commands {
		if err != nil {
			break
		}
		err = runStage("toolchain", command.target, index+1, func() error {
			_, _, execErr := s.orchestrator.Exec(operationCtx, sb.Namespace, command.target, command.argv, nil, false)
			return execErr
		})
	}
	if err == nil && native.factory != nil {
		err = runStage("capability", runtimeExecTarget(runtime), 0, func() error {
			return s.runRuntimeCapabilitySelftest(operationCtx, plan, native)
		})
	}
	operationCancel()
	if resourcesRequested {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), timeDurationSeconds(s.cfg.SelftestRecycleTimeoutSeconds))
		cleanupStarted := time.Now()
		cleanupErr := s.orchestrator.DestroySandboxResources(cleanupCtx, sb)
		if cleanupErr == nil {
			cleanupErr = cleanupCtx.Err()
		}
		logPlatformSelftestStage(cleanupCtx, "cleanup", cleanupStarted, cleanupErr)
		if cleanupErr != nil {
			if err == nil {
				failureStage = "recycle"
			}
			err = errors.Join(err, fmt.Errorf("回收运行时自检资源失败: %w", cleanupErr))
		}
		cleanupCancel()
	}
	status := RuntimeSelftestPassed
	persistCtx, persistCancel := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer persistCancel()
	var updated RuntimeVerification
	var currentRuntime Runtime
	persistStarted := time.Now()
	updateErr := s.store.PlatformTx(persistCtx, func(ctx context.Context, tx TxStore) error {
		// 与启动和运行时更新保持同一锁序，镜像停用不能与通过结论交错提交。
		if _, lockErr := tx.GetRuntimeByIDForUpdate(ctx, runtimeID); lockErr != nil {
			return lockErr
		}
		_, lockErr := tx.GetRuntimeImageByIDForUpdate(ctx, runtimeID, image.ID)
		if lockErr != nil {
			return lockErr
		}
		detail := runtimeSelftestStoredDetail{Result: "passed", AttemptID: attemptID}
		if err != nil {
			status = RuntimeSelftestFailed
			detail.Result, detail.Stage, detail.TraceID = "failed", failureStage, logging.TraceFromContext(ctx)
			logging.ErrorContext(ctx, "sandbox runtime selftest failed", apperr.ErrSandboxSelftestFailed.WithCause(err), slog.Int64("tenant_id", 0))
		}
		rawDetail, encodeErr := jsonBytes(detail)
		if encodeErr != nil {
			return encodeErr
		}
		updated, lockErr = tx.FinishRuntimeSelftest(ctx, proof, attemptID, status, rawDetail)
		if lockErr != nil {
			return lockErr
		}
		currentRuntime, lockErr = tx.GetRuntimeByID(ctx, runtimeID)
		if lockErr != nil {
			return lockErr
		}
		writeAudit := s.writeAuditFromContext
		if fromCatalog {
			writeAudit = s.writeSystemAudit
		}
		return writeAudit(ctx, 0, "sandbox.runtime.selftest", "runtime", runtimeID, map[string]any{"status": status, "attempt_id": attemptID, "image_id": image.ID, "execution_digest": proof.ExecutionDigest})
	})
	logPlatformSelftestStage(persistCtx, "persist", persistStarted, updateErr)
	if updateErr != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(errors.Join(err, updateErr))
	}
	if publishErr := s.bus.Publish(persistCtx, contracts.SubjectSandboxRuntimeSelftestCompleted, contracts.SandboxRuntimeSelftestCompletedEvent{
		TenantID:       0,
		TraceID:        logging.TraceFromContext(persistCtx),
		RuntimeID:      runtimeID,
		RuntimeCode:    runtime.Code,
		SelftestStatus: updated.SelftestStatus,
		RuntimeStatus:  currentRuntime.Status,
		ImageID:        image.ID, ExecutionDigest: proof.ExecutionDigest,
		FinishedAt: time.Now(),
	}); publishErr != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(errors.Join(err, publishErr))
	}
	publicDetail, detailErr := runtimeSelftestPublicDetail(updated.SelftestDetail)
	if detailErr != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(errors.Join(err, detailErr))
	}
	return RuntimeSelftestResponse{RuntimeID: ids.ID(runtimeID), ImageID: ids.ID(image.ID), ExecutionDigest: proof.ExecutionDigest, SelftestStatus: updated.SelftestStatus, RuntimeStatus: currentRuntime.Status, Detail: publicDetail}, nil
}

func validateRuntimeProtocolSelftest(runtime Runtime) error {
	if runtime.AdapterLevel != RuntimeAdapterLevelHosted {
		if len(runtime.AdapterSpec.ProtocolSelftest) != 0 {
			return fmt.Errorf("protocol selftest is only valid for L1 runtimes")
		}
		return nil
	}
	if !workload.ValidCommand(runtime.AdapterSpec.ProtocolSelftest) {
		return fmt.Errorf("L1 runtime is missing a valid protocol selftest command")
	}
	return nil
}

// runRuntimeProtocolSelftest retries only the manifest's read-only protocol request within
// the readiness window; image/tool versions and Pod readiness are not protocol evidence.
func (s *Service) runRuntimeProtocolSelftest(ctx context.Context, sb Sandbox, target string, command []string) error {
	window := timeDurationSeconds(s.cfg.ReadyTimeoutSeconds)
	if window <= 0 {
		return fmt.Errorf("runtime protocol selftest readiness window must be positive")
	}
	timer := time.NewTimer(window)
	defer timer.Stop()
	ticker := time.NewTicker(sandboxPodReadyPollInterval(s.cfg.ReadyPollIntervalSeconds))
	defer ticker.Stop()
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return errors.Join(lastErr, err)
		}
		_, _, lastErr = s.orchestrator.Exec(ctx, sb.Namespace, target, command, nil, false)
		if lastErr == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(lastErr, ctx.Err())
		case <-timer.C:
			return fmt.Errorf("runtime protocol selftest did not become ready within %s: %w", window, lastErr)
		case <-ticker.C:
		}
	}
}

// runtimeSelftestCommands 返回运行时目录声明的完整接入自检顺序。
// 主容器工具链、工作区入口和原生能力分别覆盖不同边界,不能用其中一项代替另一项。
func runtimeSelftestCommands(runtime Runtime, workspace WorkspaceOps) []struct {
	target string
	argv   []string
} {
	if len(runtime.AdapterSpec.RuntimeContainer.PrepullCommand) == 0 || len(workspace.Selftest) == 0 {
		return nil
	}
	return []struct {
		target string
		argv   []string
	}{
		{target: runtimeExecTarget(runtime), argv: runtime.AdapterSpec.RuntimeContainer.PrepullCommand},
		{target: workspace.ExecTarget, argv: workspace.Selftest},
	}
}

// 创世状态由各运行时的启动契约与实际自检验证。
// canPrepareRuntime 只允许接入中或已可用运行时准备镜像、执行接入自检。
func canPrepareRuntime(status int16) bool {
	return status == RuntimeStatusOnboarding || status == RuntimeStatusAvailable
}

// runtimeSelftestStoredDetail 描述服务端持久化的自检明细,并发写回字段不能下发给平台界面。
type runtimeSelftestStoredDetail struct {
	Result         string `json:"result,omitempty"`
	Stage          string `json:"stage,omitempty"`
	Reason         string `json:"reason,omitempty"`
	TraceID        string `json:"trace_id,omitempty"`
	AttemptID      string `json:"attempt_id,omitempty"`
	RetryAfterUnix int64  `json:"retry_after_unix,omitempty"`
}

// runtimeSelftestPublicDetail 严格解析服务端明细后只输出稳定的自检状态、原因和报障编号。
// attempt_id 只用于同一批次的并发写回校验,不得进入 HTTP 响应。
func runtimeSelftestPublicDetail(raw json.RawMessage) (RuntimeSelftestDetail, error) {
	var stored runtimeSelftestStoredDetail
	if err := jsonvalue.DecodeKnownFields(raw, &stored); err != nil {
		return RuntimeSelftestDetail{}, err
	}
	return RuntimeSelftestDetail{
		Result:  stored.Result,
		Stage:   stored.Stage,
		Reason:  stored.Reason,
		TraceID: stored.TraceID,
	}, nil
}

type runtimeCapabilitySelftest struct {
	factory chainCapabilityFactory
	target  string
	deploy  map[string]any
	tx      map[string]any
}

func (r chainCapabilityRegistry) prepareSelftest(runtime Runtime) (runtimeCapabilitySelftest, error) {
	factory, err := r.lookup(runtime)
	if err != nil {
		return runtimeCapabilitySelftest{}, err
	}
	if runtime.AdapterLevel == RuntimeAdapterLevelStandard {
		if !hasCapabilityCommands(runtime.AdapterSpec.CapabilityCommands) {
			return runtimeCapabilitySelftest{}, apperr.ErrSandboxCapabilityUnavailable
		}
		// Persisted commands must already have resolved timeouts, as required by execution.
		if err := validateCapabilityCommands(&runtime.AdapterSpec, 0); err != nil {
			return runtimeCapabilitySelftest{}, err
		}
		if err := validateAdapterExecTargets(&runtime.AdapterSpec); err != nil {
			return runtimeCapabilitySelftest{}, err
		}
	}
	st := runtimeCapabilitySelftest{factory: factory}
	if ensureRuntimeAction(runtime, ChainOperationQuery) == nil {
		st.target, err = runtimeReadinessQueryTarget(runtime)
		if err != nil {
			return st, err
		}
	}
	if ensureRuntimeAction(runtime, ChainOperationDeploy) == nil {
		st.deploy, _ = runtime.AdapterSpec.Selftest["deploy_payload"].(map[string]any)
		if len(st.deploy) == 0 {
			return st, apperr.ErrSandboxSelftestSpecInvalid
		}
	}
	if ensureRuntimeAction(runtime, ChainOperationTransaction) == nil {
		st.tx, _ = runtime.AdapterSpec.Selftest["tx_payload"].(map[string]any)
		if runtime.AdapterLevel == RuntimeAdapterLevelStandard && len(st.tx) == 0 {
			return st, apperr.ErrSandboxSelftestSpecInvalid
		}
	}
	return st, nil
}

func (s *Service) runRuntimeCapabilitySelftest(ctx context.Context, plan CreateSandboxPlan, selftest runtimeCapabilitySelftest) error {
	if len(plan.Runtimes) != 1 {
		return apperr.ErrSandboxRuntimeUnavailable
	}
	selected := plan.Runtimes[0]
	sb, runtime := plan.Sandbox, selected.Runtime
	cap := selftest.factory(s.orchestrator)
	// Kubernetes Ready 只表示容器探针通过，不能替代运行时声明的原生能力。
	// 先以无副作用的 query_target 确认节点可服务，再执行会改变链状态的 deploy/tx。
	if selftest.target != "" {
		if err := s.waitRuntimeCapabilityReady(ctx, cap, sb, runtime, selftest.target); err != nil {
			return err
		}
	}
	if len(selftest.deploy) > 0 {
		if _, err := cap.Deploy(ctx, sb, runtime, selftest.deploy); err != nil {
			return err
		}
	}
	if len(selftest.tx) > 0 {
		if _, err := cap.SendTx(ctx, sb, runtime, selftest.tx); err != nil {
			return err
		}
	}
	if selftest.target != "" && (len(selftest.deploy) > 0 || len(selftest.tx) > 0) {
		if _, err := cap.Query(ctx, sb, runtime, selftest.target); err != nil {
			return err
		}
	}
	if ensureRuntimeAction(runtime, chainOperationReset) != nil {
		return nil
	}
	return s.resetRuntimeForPlan(ctx, plan, selected.InstanceCode, cap)
}

// waitRuntimeCapabilityReady 在既有 Pod 就绪窗口内等待声明的只读查询能力，
// 避免容器已启动但节点仍在导入账户、账本或 RPC 初始化时提前执行 deploy。
func (s *Service) waitRuntimeCapabilityReady(ctx context.Context, cap chainCapabilityHandler, sb Sandbox, runtime Runtime, target string) error {
	if s.cfg.ReadyTimeoutSeconds <= 0 || s.cfg.ReadyPollIntervalSeconds <= 0 || s.cfg.ChainRPCTimeoutSeconds <= 0 {
		return apperr.ErrSandboxSelftestRecycleConfigInvalid
	}
	probeRuntime := runtime
	query := &probeRuntime.AdapterSpec.CapabilityCommands.Query
	chainTimeout := int32(s.cfg.ChainRPCTimeoutSeconds)
	if query.TimeoutSeconds <= 0 || query.TimeoutSeconds > chainTimeout {
		query.TimeoutSeconds = chainTimeout
	}
	readyCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancel()
	ticker := time.NewTicker(sandboxPodReadyPollInterval(s.cfg.ReadyPollIntervalSeconds))
	defer ticker.Stop()
	var lastErr error
	for {
		if _, err := cap.Query(readyCtx, sb, probeRuntime, target); err == nil {
			return nil
		} else if !errors.Is(err, apperr.ErrSandboxChainFailed) && !errors.Is(err, context.DeadlineExceeded) {
			return err
		} else {
			lastErr = err
		}
		select {
		case <-readyCtx.Done():
			return fmt.Errorf("运行时声明查询能力未在 %s 内就绪: %w", timeDurationSeconds(s.cfg.ReadyTimeoutSeconds), lastErr)
		case <-ticker.C:
		}
	}
}

func runtimeReadinessQueryTarget(runtime Runtime) (string, error) {
	target, _ := runtime.AdapterSpec.Selftest["query_target"].(string)
	if target = strings.TrimSpace(target); target == "" {
		return "", apperr.ErrSandboxSelftestSpecInvalid
	}
	return target, nil
}

func (s *Service) resetRuntimeForPlan(ctx context.Context, plan CreateSandboxPlan, instance string, cap chainCapabilityHandler) error {
	selected, ok := plan.RuntimeInstance(instance)
	if !ok {
		return apperr.ErrSandboxContractRequestInvalid
	}
	runtime := selected.Runtime
	target, err := runtimeReadinessQueryTarget(runtime)
	if err != nil {
		return err
	}
	if s.cfg.ReadyTimeoutSeconds <= 0 || s.cfg.ReadyPollIntervalSeconds <= 0 || s.cfg.ChainRPCTimeoutSeconds <= 0 {
		return apperr.ErrSandboxSelftestRecycleConfigInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(runtime.AdapterSpec.CapabilityCommands.ResetStrategy) == "recreate_runtime" {
		archives, err := s.prepareInitArchives(ctx, plan.Sandbox, nil, []RuntimePlan{selected})
		if err != nil {
			return err
		}
		if err := s.orchestrator.ResetSandboxRuntime(ctx, plan, selected.InstanceCode, archives); err != nil {
			return err
		}
	} else if err := cap.Reset(ctx, plan.Sandbox, runtime); err != nil {
		return err
	}
	return s.waitRuntimeCapabilityReady(ctx, cap, plan.Sandbox, runtime, target)
}

// GetRuntimeSelftest 查询运行时接入即测结果。
func (s *Service) GetRuntimeSelftest(ctx context.Context, runtimeID, imageID int64) (RuntimeSelftestResponse, error) {
	if runtimeID <= 0 || imageID <= 0 {
		return RuntimeSelftestResponse{}, apperr.ErrPathIDInvalid
	}
	var runtime Runtime
	var proof RuntimeVerification
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		runtime, err = tx.GetRuntimeByID(ctx, runtimeID)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		if _, err = tx.GetRuntimeImageByID(ctx, runtimeID, imageID); err != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(err)
		}
		proof, err = tx.GetRuntimeVerification(ctx, runtimeID, imageID, runtime.ExecutionDigest)
		if storeerr.IsMissing(err) {
			proof = RuntimeVerification{
				RuntimeID: runtimeID, ImageID: imageID, ExecutionDigest: runtime.ExecutionDigest,
				SelftestStatus: RuntimeSelftestPending, SelftestDetail: json.RawMessage(`{}`),
			}
			return nil
		}
		if err != nil {
			return apperr.ErrSandboxSelftestFailed.WithCause(err)
		}
		return nil
	}); err != nil {
		return RuntimeSelftestResponse{}, err
	}
	detail, err := runtimeSelftestPublicDetail(proof.SelftestDetail)
	if err != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(err)
	}
	return RuntimeSelftestResponse{RuntimeID: ids.ID(runtimeID), ImageID: ids.ID(imageID), ExecutionDigest: proof.ExecutionDigest, SelftestStatus: proof.SelftestStatus, RuntimeStatus: runtime.Status, Detail: detail}, nil
}

// RegisterTool 注册或更新工具定义。
func (s *Service) RegisterTool(ctx context.Context, req ToolRequest) (Tool, error) {
	spec, err := validateToolRequest(req, s.cfg)
	if err != nil {
		return Tool{}, err
	}
	if req.Status == 0 {
		req.Status = ToolStatusAvailable
	}
	var tool Tool
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		previous, err := tx.GetOrCreateToolForUpdate(ctx, s.ids.Generate(), req, spec)
		if err != nil {
			return apperr.ErrSandboxToolPersistFailed.WithCause(err)
		}
		tool, err = tx.UpdateTool(ctx, previous.ID, req, spec)
		if err != nil {
			return apperr.ErrSandboxToolPersistFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.tool.upsert", "tool", tool.ID, map[string]any{"code": tool.Code})
	}); err != nil {
		return Tool{}, err
	}
	return tool, nil
}

// ListTools 查询平台已登记工具列表。
func (s *Service) ListTools(ctx context.Context) ([]Tool, error) {
	var out []Tool
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.ListTools(ctx)
		if err != nil {
			return apperr.ErrSandboxToolNotFound.WithCause(err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// ListOrchestrationCatalog 返回业务模块编排环境所需的运行时(含可用镜像版本)与工具目录。
// 只出可编排字段:适配器清单、镜像地址、命令白名单与自检详情属平台运维面,
// 由管理接口承载,不经本目录外泄。
func (s *Service) ListOrchestrationCatalog(ctx context.Context) (OrchestrationCatalogResponse, error) {
	var runtimes []CatalogRuntime
	var tools []CatalogTool
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		runtimes, err = tx.ListCatalogRuntimes(ctx)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		tools, err = tx.ListCatalogTools(ctx)
		if err != nil {
			return apperr.ErrSandboxToolNotFound.WithCause(err)
		}
		return nil
	}); err != nil {
		return OrchestrationCatalogResponse{}, err
	}
	for i := range runtimes {
		runtime := &runtimes[i]
		runtime.Images = slices.DeleteFunc(runtime.Images, func(image RuntimeImage) bool {
			return validateRuntimeImages(s.cfg, runtime.Runtime, image) != nil
		})
	}
	runtimes = slices.DeleteFunc(runtimes, func(runtime CatalogRuntime) bool { return len(runtime.Images) == 0 })
	tools = slices.DeleteFunc(tools, func(tool CatalogTool) bool {
		return !tool.ResourceSpec.imagesAdmitted(s.cfg)
	})
	return orchestrationCatalogResponse(s.capabilities, runtimes, tools), nil
}

// UpsertQuota 调整租户资源配额。
func (s *Service) UpsertQuota(ctx context.Context, quota TenantQuota) (TenantQuota, error) {
	if err := validateQuota(quota); err != nil {
		return TenantQuota{}, err
	}
	actorID, actorRole, err := audit.ResolveActor(ctx, s.auditAccounts)
	if err != nil {
		return TenantQuota{}, apperr.ErrSandboxAuditFailed.WithCause(err)
	}
	var out TenantQuota
	if err := s.store.TenantTx(ctx, quota.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.UpsertTenantQuota(ctx, quota)
		if err != nil {
			return apperr.ErrSandboxQuotaPersistFailed.WithCause(err)
		}
		return s.writeAudit(ctx, quota.TenantID, actorID, actorRole, "sandbox.quota.upsert", "tenant_quota", quota.TenantID, nil)
	}); err != nil {
		return TenantQuota{}, err
	}
	return out, nil
}

// applyBuiltinCapabilityDefault 为声明式 L2 命令运行时补齐内置能力实现键,避免 capability_impl 与清单重复配置。
func applyBuiltinCapabilityDefault(req *RuntimeRequest, spec AdapterSpec) {
	key := runtimeCapabilityKey(req.AdapterLevel, req.CapabilityImpl, req.PluginRef)
	if key.level != RuntimeAdapterLevelStandard || key.ref != "" {
		return
	}
	if hasCapabilityCommands(spec.CapabilityCommands) {
		req.CapabilityImpl = BuiltinExecCapability
	}
}
