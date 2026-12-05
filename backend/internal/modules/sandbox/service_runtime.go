package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/prepull"
	"chaimir/internal/platform/workload"

	"chaimir/pkg/apperr"
	"chaimir/pkg/jsonvalue"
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
		selftestStatus, selftestDetail, executionChanged := runtimeStateForUpdate(previous, &req, spec)
		prepullChanged := executionChanged && runtimePrepullContractChanged(previous, Runtime{AdapterSpec: spec})
		readinessChanged := previous.Status != req.Status
		if prepullChanged || readinessChanged {
			if err := ensureNoActiveCompositionStartup(ctx, tx, func(ctx context.Context, tx TxStore) (bool, error) {
				return tx.CompositionHasActiveStartupForRuntime(ctx, previous.ID)
			}, fmt.Sprintf("runtime_id=%d", previous.ID)); err != nil {
				return err
			}
		}
		runtime, err = tx.UpdateRuntime(ctx, previous.ID, req, spec, selftestStatus, selftestDetail)
		if err != nil {
			return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
		}
		if executionChanged && runtimePrepullContractChanged(previous, runtime) || previous.Status != runtime.Status {
			if err := invalidateRuntimePrepull(ctx, tx, runtime.ID, "runtime_execution_or_readiness_changed", runtime.Code); err != nil {
				return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
			}
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.runtime.upsert", "runtime", runtime.ID, map[string]any{"code": runtime.Code})
	}); err != nil {
		return Runtime{}, err
	}
	return runtime, nil
}

func runtimeStateForUpdate(previous Runtime, req *RuntimeRequest, spec AdapterSpec) (int16, []byte, bool) {
	executionChanged := runtimeExecutionContractChanged(previous, *req, spec)
	if req.Status == 0 {
		req.Status = previous.Status
	}
	if !executionChanged {
		return previous.SelftestStatus, append([]byte(nil), previous.SelftestDetail...), false
	}
	if req.Status != RuntimeStatusDisabled {
		req.Status = RuntimeStatusOnboarding
	}
	return RuntimeSelftestPending, []byte(`{"result":"pending","reason":"runtime_execution_contract_changed"}`), true
}

// runtimeExecutionContractChanged 比较会影响沙箱启动、链能力或工具兼容性的字段,名称和状态不属于执行契约。
func runtimeExecutionContractChanged(previous Runtime, req RuntimeRequest, spec AdapterSpec) bool {
	return !strings.EqualFold(strings.TrimSpace(previous.Eco), strings.TrimSpace(req.Eco)) ||
		previous.AdapterLevel != req.AdapterLevel ||
		!jsonvalue.Equal(previous.AdapterSpec, spec) ||
		strings.TrimSpace(previous.CapabilityImpl) != strings.TrimSpace(req.CapabilityImpl) ||
		strings.TrimSpace(previous.PluginRef) != strings.TrimSpace(req.PluginRef)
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
		selftestStatus, selftestDetail, executionChanged := runtimeStateForUpdate(existing, &req, spec)
		prepullChanged := executionChanged && runtimePrepullContractChanged(existing, Runtime{AdapterSpec: spec})
		readinessChanged := existing.Status != req.Status
		if prepullChanged || readinessChanged {
			if err := ensureNoActiveCompositionStartup(ctx, tx, func(ctx context.Context, tx TxStore) (bool, error) {
				return tx.CompositionHasActiveStartupForRuntime(ctx, existing.ID)
			}, fmt.Sprintf("runtime_id=%d", existing.ID)); err != nil {
				return err
			}
		}
		runtime, err = tx.UpdateRuntime(ctx, runtimeID, req, spec, selftestStatus, selftestDetail)
		if err != nil {
			return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
		}
		if executionChanged && runtimePrepullContractChanged(existing, runtime) || existing.Status != runtime.Status {
			if err := invalidateRuntimePrepull(ctx, tx, runtime.ID, "runtime_execution_or_readiness_changed", runtime.Code); err != nil {
				return apperr.ErrSandboxRuntimePersistFailed.WithCause(err)
			}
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
	if runtimeID <= 0 || req.Digest == "" || strings.TrimSpace(req.Version) == "" || s.cfg.AttestedDigest(req.ImageURL) != req.Digest {
		return RuntimeImage{}, apperr.ErrSandboxImageCreateInvalid
	}
	var image RuntimeImage
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		if _, err := tx.GetRuntimeByID(ctx, runtimeID); err != nil {
			if db.IsNoRows(err) {
				return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
			}
			return apperr.ErrSandboxImagePersistFailed.WithCause(err)
		}
		var err error
		image, err = tx.CreateRuntimeImage(ctx, s.ids.Generate(), runtimeID, req)
		if err != nil {
			// 唯一约束统一裁决并发重复,不在写入前维护另一套查重逻辑。
			if db.IsUniqueViolation(err) {
				return apperr.ErrSandboxImageConflict.WithCause(err)
			}
			return apperr.ErrSandboxImagePersistFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.image.register", "runtime_image", image.ID, map[string]any{"image_url": image.ImageURL})
	}); err != nil {
		return RuntimeImage{}, err
	}
	return image, nil
}

// DisableRuntimeImage 先撤销镜像准入和预拉取证明，再清理资源；清理失败可重试。
func (s *Service) DisableRuntimeImage(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	if runtimeID <= 0 || imageID <= 0 {
		return RuntimeImage{}, apperr.ErrSandboxImageDisableParamInvalid
	}
	var image RuntimeImage
	var attempts []CompositionPrepull
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		image, err = tx.GetRuntimeImageByIDForUpdate(ctx, runtimeID, imageID)
		if err != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(err)
		}
		if err := ensureNoActiveCompositionStartup(ctx, tx, func(ctx context.Context, tx TxStore) (bool, error) {
			return tx.CompositionHasActiveStartupForImage(ctx, imageID)
		}, fmt.Sprintf("image_id=%d", imageID)); err != nil {
			return err
		}
		image, err = tx.DisableRuntimeImage(ctx, runtimeID, imageID)
		if err != nil {
			return apperr.ErrSandboxImageDisableFailed.WithCause(err)
		}
		detail, detailErr := jsonBytes(map[string]any{
			"stage":      "invalidated",
			"reason":     "runtime_image_disabled",
			"runtime_id": runtimeID,
			"image_id":   imageID,
			"subject":    image.ImageURL,
		})
		if detailErr != nil {
			return apperr.ErrSandboxImageDisableFailed.WithCause(detailErr)
		}
		attempts, err = tx.InvalidateCompositionPrepullByRuntimeImage(ctx, imageID, detail)
		if err != nil {
			return apperr.ErrSandboxImageDisableFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.image.disable", "runtime_image", imageID, map[string]any{"runtime_id": runtimeID})
	}); err != nil {
		return RuntimeImage{}, err
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancel()
	for _, attempt := range attempts {
		if err := s.orchestrator.DeletePrepullDaemonSet(cleanupCtx, attempt); err != nil {
			return RuntimeImage{}, apperr.ErrSandboxImageDisableFailed.WithCause(err)
		}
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
func (s *Service) RunRuntimeSelftest(ctx context.Context, runtimeID int64) (RuntimeSelftestResponse, error) {
	return s.runRuntimeSelftest(ctx, runtimeID, false)
}

const RuntimeSelftestResultQueued = "queued"

var errSelftestAlreadyClaimed = errors.New("runtime selftest no longer queued")

// ReconcileRuntimeCatalogOnce runs onboarding checks queued by catalog synchronization.
func (s *Service) ReconcileRuntimeCatalogOnce(ctx context.Context) error {
	var runtimes []Runtime
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		runtimes, err = tx.ListRuntimes(ctx)
		return err
	}); err != nil {
		return err
	}
	var failures []error
	for _, runtime := range runtimes {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if !catalogSelftestDue(runtime, time.Now()) {
			continue
		}
		_, err := s.runRuntimeSelftest(ctx, runtime.ID, true)
		if err != nil && !errors.Is(err, errSelftestAlreadyClaimed) {
			failures = append(failures, fmt.Errorf("runtime %s: %w", runtime.Code, err))
		}
	}
	return errors.Join(failures...)
}

func catalogSelftestDue(runtime Runtime, now time.Time) bool {
	if runtime.Status != RuntimeStatusOnboarding || runtime.SelftestStatus != RuntimeSelftestPending || runtime.AdapterSpec.DisabledReason != "" {
		return false
	}
	var detail runtimeSelftestStoredDetail
	if json.Unmarshal(runtime.SelftestDetail, &detail) != nil {
		return false
	}
	return detail.Result == RuntimeSelftestResultQueued ||
		(detail.Result == "running" && detail.RetryAfterUnix > 0 && now.Unix() >= detail.RetryAfterUnix)
}

func (s *Service) runRuntimeSelftest(ctx context.Context, runtimeID int64, fromCatalog bool) (RuntimeSelftestResponse, error) {
	if runtimeID <= 0 {
		return RuntimeSelftestResponse{}, apperr.ErrPathIDInvalid
	}
	if s.cfg.SelftestTimeoutSeconds <= 0 || s.cfg.SelftestRecycleTimeoutSeconds <= 0 || s.cfg.ReadyTimeoutSeconds <= 0 {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestRecycleConfigInvalid
	}
	attemptID := ids.Format(s.ids.Generate())
	var runtime Runtime
	var image RuntimeImage
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var txErr error
		runtime, txErr = tx.GetRuntimeByIDForUpdate(ctx, runtimeID)
		if txErr != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(txErr)
		}
		if fromCatalog && !catalogSelftestDue(runtime, time.Now()) {
			return errSelftestAlreadyClaimed
		}
		if !canPrepareRuntime(runtime.Status) {
			return apperr.ErrSandboxRuntimeUnavailable
		}
		images, listErr := tx.ListRuntimeImages(ctx, runtimeID)
		if listErr != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(listErr)
		}
		var selected bool
		image, selected = selectRuntimeSelftestImage(images)
		if !selected {
			return apperr.ErrSandboxRuntimeUnavailable
		}
		image, txErr = tx.GetRuntimeImageByIDForUpdate(ctx, runtimeID, image.ID)
		if txErr != nil {
			return apperr.ErrSandboxRuntimeImageNotFound.WithCause(txErr)
		}
		if image.Status != RuntimeImageStatusAvailable {
			return apperr.ErrSandboxRuntimeUnavailable
		}
		if err := validatePlanImagesCurrentlyAdmitted(s.cfg, runtime, image, nil, nil); err != nil {
			return err
		}
		detail := runtimeSelftestStoredDetail{Result: "running", Stage: "selftest", AttemptID: attemptID}
		if fromCatalog {
			budget := timeDurationSeconds(s.cfg.SelftestTimeoutSeconds) + timeDurationSeconds(s.cfg.SelftestRecycleTimeoutSeconds) + timeDurationSeconds(s.cfg.ReadyTimeoutSeconds)
			detail.RetryAfterUnix = time.Now().Add(budget).Unix() + 1
		}
		startingDetail, txErr := jsonBytes(detail)
		if txErr != nil {
			return apperr.ErrSandboxSelftestFailed.WithCause(txErr)
		}
		_, txErr = tx.StartRuntimeSelftest(ctx, runtimeID, startingDetail)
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
	workspaceSpec, workspaceErr := newWorkspaceSpec(s.cfg)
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
			if workspaceErr != nil {
				return workspaceErr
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
		// 私有执行目标必须真实支持清理命令,不能用旧工作区镜像的普通自检代替。
		err = runStage("workspace", strings.TrimSpace(plan.Workspace.Workload.Ops.ExecTarget), 0, func() error {
			return s.cleanWorkspaceBeforeAccess(operationCtx, sb, workspace)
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
	status, runtimeStatus := RuntimeSelftestPassed, RuntimeStatusAvailable
	persistCtx, persistCancel := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer persistCancel()
	var updated Runtime
	persistStarted := time.Now()
	updateErr := s.store.PlatformTx(persistCtx, func(ctx context.Context, tx TxStore) error {
		// 与启动和运行时更新保持同一锁序，镜像停用不能与通过结论交错提交。
		if _, lockErr := tx.GetRuntimeByIDForUpdate(ctx, runtimeID); lockErr != nil {
			return lockErr
		}
		currentImage, lockErr := tx.GetRuntimeImageByIDForUpdate(ctx, runtimeID, image.ID)
		if lockErr != nil {
			return lockErr
		}
		if currentImage.Status != RuntimeImageStatusAvailable {
			if err == nil {
				failureStage = "prepare"
			}
			err = errors.Join(err, apperr.ErrSandboxRuntimeUnavailable)
		}
		detail := runtimeSelftestStoredDetail{Result: "passed", AttemptID: attemptID}
		if err != nil {
			status, runtimeStatus = RuntimeSelftestFailed, RuntimeStatusOnboarding
			detail.Result, detail.Stage, detail.TraceID = "failed", failureStage, logging.TraceFromContext(ctx)
			logging.ErrorContext(ctx, "sandbox runtime selftest failed", apperr.ErrSandboxSelftestFailed.WithCause(err), slog.Int64("tenant_id", 0))
		}
		rawDetail, encodeErr := jsonBytes(detail)
		if encodeErr != nil {
			return encodeErr
		}
		updated, lockErr = tx.FinishRuntimeSelftest(ctx, runtimeID, attemptID, status, runtimeStatus, rawDetail)
		if lockErr != nil {
			return lockErr
		}
		writeAudit := s.writeAuditFromContext
		if fromCatalog {
			writeAudit = s.writeSystemAudit
		}
		return writeAudit(ctx, 0, "sandbox.runtime.selftest", "runtime", runtimeID, map[string]any{"status": status, "attempt_id": attemptID})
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
		RuntimeStatus:  updated.Status,
		FinishedAt:     time.Now(),
	}); publishErr != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(errors.Join(err, publishErr))
	}
	publicDetail, detailErr := runtimeSelftestPublicDetail(updated.SelftestDetail)
	if detailErr != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(errors.Join(err, detailErr))
	}
	return RuntimeSelftestResponse{RuntimeID: ids.ID(runtimeID), SelftestStatus: updated.SelftestStatus, RuntimeStatus: updated.Status, Detail: publicDetail}, nil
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

// 创世状态由各运行时的启动契约处理，不以 genesis_baked 作为通用自检门禁。
func selectRuntimeSelftestImage(images []RuntimeImage) (RuntimeImage, bool) {
	for _, image := range images {
		if image.Status != RuntimeImageStatusAvailable {
			continue
		}
		return image, true
	}
	return RuntimeImage{}, false
}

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
	if err := jsonx.DecodeStrictKnownFields(raw, &stored); err != nil {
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
func (s *Service) GetRuntimeSelftest(ctx context.Context, runtimeID int64) (RuntimeSelftestResponse, error) {
	if runtimeID <= 0 {
		return RuntimeSelftestResponse{}, apperr.ErrPathIDInvalid
	}
	var runtime Runtime
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		runtime, err = tx.GetRuntimeByID(ctx, runtimeID)
		if err != nil {
			return apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		return nil
	}); err != nil {
		return RuntimeSelftestResponse{}, err
	}
	publicDetail, err := runtimeSelftestPublicDetail(runtime.SelftestDetail)
	if err != nil {
		return RuntimeSelftestResponse{}, apperr.ErrSandboxSelftestFailed.WithCause(err)
	}
	return RuntimeSelftestResponse{RuntimeID: ids.ID(runtime.ID), SelftestStatus: runtime.SelftestStatus, RuntimeStatus: runtime.Status, Detail: publicDetail}, nil
}

// runtimePrepullContractChanged 只比较会改变预拉取镜像、自检命令、常驻用途或临时目录的声明。
func runtimePrepullContractChanged(previous, current Runtime) bool {
	changed, err := prepull.RuntimeDefinitionsChanged(runtimePrepullDefinition(previous), runtimePrepullDefinition(current))
	return err != nil || changed
}

// runtimePrepullDefinition 把沙箱运行时投影为共享预拉取比较所需的最小声明。
func runtimePrepullDefinition(runtime Runtime) prepull.RuntimeDefinition {
	return prepull.RuntimeDefinition{
		RuntimeContainer: runtime.AdapterSpec.RuntimeContainer,
		InfraSidecars:    runtime.AdapterSpec.InfraSidecars,
		Pods:             runtime.AdapterSpec.Pods,
	}
}

// prepullImageURLs 提取预拉取响应和审计使用的不可变镜像 URL 列表。
func prepullImageURLs(specs []PrepullImageSpec) []string {
	out := make([]string, 0, len(specs))
	seen := map[string]struct{}{}
	for _, spec := range specs {
		imageURL := strings.TrimSpace(spec.ImageURL)
		if imageURL == "" {
			continue
		}
		if _, exists := seen[imageURL]; exists {
			continue
		}
		seen[imageURL] = struct{}{}
		out = append(out, imageURL)
	}
	return out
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
		if err := invalidateToolPrepull(ctx, tx, previous, tool); err != nil {
			return apperr.ErrSandboxToolPersistFailed.WithCause(err)
		}
		return s.writeAuditFromContext(ctx, 0, "sandbox.tool.upsert", "tool", tool.ID, map[string]any{"code": tool.Code})
	}); err != nil {
		return Tool{}, err
	}
	return tool, nil
}

func invalidateToolPrepull(ctx context.Context, tx TxStore, previous, current Tool) error {
	if !toolHasPrepullWorkload(previous) && !toolHasPrepullWorkload(current) {
		return nil
	}
	if previous.Kind == current.Kind && previous.Status == current.Status && jsonvalue.Equal(previous.ResourceSpec, current.ResourceSpec) {
		return nil
	}
	detail, err := jsonBytes(map[string]any{
		"stage": "invalidated", "reason": "tool_execution_contract_changed", "subject": current.Code,
	})
	if err != nil {
		return err
	}
	if err := ensureNoActiveCompositionStartup(ctx, tx, func(ctx context.Context, tx TxStore) (bool, error) {
		return tx.CompositionHasActiveStartupForComponent(ctx, current.Code)
	}, "component="+current.Code); err != nil {
		return err
	}
	return tx.InvalidateCompositionPrepullByComponent(ctx, current.Code, detail)
}

// toolHasPrepullWorkload 判断工具是否真正贡献镜像闭包;纯平台内建能力变化不应撤销镜像证明。
func toolHasPrepullWorkload(tool Tool) bool {
	for _, component := range tool.ResourceSpec.Components {
		if strings.TrimSpace(component.ImageURL) != "" {
			return true
		}
	}
	return false
}

// invalidateRuntimePrepull 撤销运行时自身镜像及引用它的组合证明，保留失效原因。
func invalidateRuntimePrepull(ctx context.Context, tx TxStore, runtimeID int64, reason, subject string) error {
	detail, err := jsonBytes(map[string]any{
		"stage":   "invalidated",
		"reason":  reason,
		"subject": strings.TrimSpace(subject),
	})
	if err != nil {
		return err
	}
	if err := ensureNoActiveCompositionStartup(ctx, tx, func(ctx context.Context, tx TxStore) (bool, error) {
		return tx.CompositionHasActiveStartupForRuntime(ctx, runtimeID)
	}, fmt.Sprintf("runtime_id=%d", runtimeID)); err != nil {
		return err
	}
	return tx.InvalidateCompositionPrepullByRuntime(ctx, runtimeID, detail)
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
	return orchestrationCatalogResponse(s.capabilities, runtimes, tools), nil
}

// UpsertQuota 调整租户资源配额。
func (s *Service) UpsertQuota(ctx context.Context, quota TenantQuota) (TenantQuota, error) {
	if err := validateQuota(quota); err != nil {
		return TenantQuota{}, err
	}
	actorID, actorRole, err := audit.ResolveActor(ctx, s.identity)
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
