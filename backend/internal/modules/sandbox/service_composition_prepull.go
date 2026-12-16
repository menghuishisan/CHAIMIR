package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/prepull"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/jsonvalue"
	"chaimir/pkg/logging"
)

// PrepullComposition 准备冻结组合在当前集群和节点集合上的完整镜像闭包。
func (s *Service) PrepullComposition(ctx context.Context, digest string) (PrepullResponse, error) {
	return s.prepullComposition(ctx, digest, false)
}

func (s *Service) prepullComposition(ctx context.Context, digest string, systemAudit bool) (response PrepullResponse, retErr error) {
	digest = strings.TrimSpace(digest)
	if !validPrepullDigest(digest) {
		return response, apperr.ErrSandboxImagePrepullParamInvalid
	}
	s.asyncMu.Lock()
	if s.closing {
		s.asyncMu.Unlock()
		return response, apperr.ErrSandboxImagePrepullFailed.WithCause(fmt.Errorf("沙箱服务正在关闭"))
	}
	s.asyncTasks.Add(1)
	s.asyncMu.Unlock()
	defer func() { s.finishAsync(retErr) }()
	target, err := s.orchestrator.CurrentPrepullTarget(ctx)
	if err != nil {
		return response, apperr.ErrSandboxImagePrepullFailed.WithCause(err)
	}
	attemptID := ids.Format(s.ids.Generate())
	var snapshot contracts.SandboxCompositionSnapshot
	var specs []PrepullImageSpec
	var attempt CompositionPrepull
	joined := false
	budget := timeDurationSeconds(s.cfg.PrepullTimeoutSeconds) + timeDurationSeconds(s.cfg.ReadyTimeoutSeconds)
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		raw, err := tx.GetCompositionSnapshot(ctx, digest)
		if err != nil {
			return apperr.ErrSandboxImagePrepullParamInvalid.WithCause(err)
		}
		if err := jsonvalue.DecodeKnownFields(raw, &snapshot); err != nil {
			return apperr.ErrSandboxImagePrepullParamInvalid.WithCause(err)
		}
		canonical, err := contracts.CanonicalSnapshotDigest(snapshot)
		if err != nil || canonical != digest || snapshot.Digest != digest {
			return apperr.ErrSandboxImagePrepullParamInvalid
		}
		if _, err := s.loadSnapshotPlan(ctx, tx, snapshot, false); err != nil {
			return err
		}
		specs, err = prepullImageSpecs(snapshot.ImageClosure)
		if err != nil {
			return apperr.ErrSandboxImageAttestationInvalid.WithCause(err)
		}
		existing, err := tx.GetCompositionPrepullForUpdate(ctx, target.Key, digest)
		if err != nil && !storeerr.IsMissing(err) {
			return err
		}
		if err == nil {
			switch existing.Status {
			case ImagePrepullSucceeded:
				attempt, joined = existing, true
				return nil
			case ImagePrepullRunning:
				if time.Now().Before(existing.StartedAt.Add(budget)) {
					attempt, joined = existing, true
					return nil
				}
			}
		}
		detail, err := prepullAttemptDetail("starting", PrepullResult{}, nil)
		if err != nil {
			return err
		}
		attempt, err = tx.StartCompositionPrepull(ctx, target.Key, digest, attemptID, detail, time.Now().Add(-budget))
		// 首次并发插入由唯一键和条件写入仲裁，不用不存在的证明行充当锁。
		if storeerr.IsMissing(err) {
			attempt, err = tx.GetCompositionPrepullForUpdate(ctx, target.Key, digest)
			joined = err == nil
		}
		return err
	}); err != nil {
		return response, apperr.ErrSandboxImagePrepullFailed.WithCause(err)
	}
	if joined {
		response, err = s.waitCompositionPrepull(ctx, attempt)
		if err != nil {
			return response, err
		}
		if err := s.store.PlatformTx(ctx, func(ctx context.Context, _ TxStore) error {
			return s.auditCompositionPrepull(ctx, attempt, systemAudit, true)
		}); err != nil {
			return response, err
		}
		return response, nil
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
		defer cancel()
		if err := s.orchestrator.DeletePrepullDaemonSet(cleanupCtx, attempt); err != nil {
			retErr = apperr.ErrSandboxImagePrepullFailed.WithCause(errors.Join(retErr, err))
		}
	}()
	operationCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), attempt.StartedAt.Add(timeDurationSeconds(s.cfg.PrepullTimeoutSeconds)))
	defer cancel()
	progress := func(result PrepullResult) error {
		detail, err := prepullAttemptDetail("running", result, nil)
		if err != nil {
			return err
		}
		return s.store.PlatformTx(operationCtx, func(ctx context.Context, tx TxStore) error {
			_, err := tx.UpdateCompositionPrepull(ctx, target.Key, digest, attemptID, ImagePrepullRunning, result.DesiredNodes, result.ReadyNodes, detail)
			return err
		})
	}
	result, execErr := s.orchestrator.PrepullComposition(operationCtx, attempt, target, specs, progress)
	persistCtx, persistCancel := context.WithDeadline(context.WithoutCancel(ctx), attempt.StartedAt.Add(budget))
	defer persistCancel()
	currentTarget, targetErr := s.orchestrator.CurrentPrepullTarget(persistCtx)
	if targetErr != nil {
		execErr = errors.Join(execErr, targetErr)
	} else if currentTarget.Key != target.Key {
		execErr = errors.Join(execErr, fmt.Errorf("预拉取期间目标节点集合已改变"))
	}
	if err := s.store.PlatformTx(persistCtx, func(ctx context.Context, tx TxStore) error {
		if _, err := s.loadSnapshotPlan(ctx, tx, snapshot, false); err != nil {
			execErr = errors.Join(execErr, err)
		}
		status, stage := ImagePrepullSucceeded, "succeeded"
		if execErr != nil {
			status, stage = ImagePrepullFailed, "failed"
		}
		detail, err := prepullAttemptDetail(stage, result, execErr)
		if err != nil {
			return err
		}
		updated, err := tx.UpdateCompositionPrepull(ctx, target.Key, digest, attemptID, status, result.DesiredNodes, result.ReadyNodes, detail)
		if err != nil {
			return err
		}
		attempt = updated
		return s.auditCompositionPrepull(ctx, attempt, systemAudit, false)
	}); err != nil {
		return response, apperr.ErrSandboxImagePrepullFailed.WithCause(errors.Join(execErr, err))
	}
	if execErr != nil {
		return response, apperr.ErrSandboxImagePrepullFailed.WithCause(execErr)
	}
	return prepullResponseFromModel(attempt)
}

func (s *Service) waitCompositionPrepull(ctx context.Context, attempt CompositionPrepull) (PrepullResponse, error) {
	deadline := attempt.StartedAt.Add(timeDurationSeconds(s.cfg.PrepullTimeoutSeconds) + timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ticker := time.NewTicker(timeDurationSeconds(s.cfg.PrepullPollIntervalSeconds))
	defer ticker.Stop()
	for {
		var current CompositionPrepull
		if err := s.store.PlatformTx(waitCtx, func(ctx context.Context, tx TxStore) error {
			var err error
			current, err = tx.GetCompositionPrepullForUpdate(ctx, attempt.TargetKey, attempt.CompositionDigest)
			return err
		}); err != nil {
			return PrepullResponse{}, apperr.ErrSandboxImagePrepullFailed.WithCause(err)
		}
		if current.AttemptID != attempt.AttemptID {
			return PrepullResponse{}, apperr.ErrSandboxImagePrepullFailed.WithCause(fmt.Errorf("预拉取尝试已失效"))
		}
		switch current.Status {
		case ImagePrepullSucceeded:
			return prepullResponseFromModel(current)
		case ImagePrepullRunning:
		default:
			return PrepullResponse{}, apperr.ErrSandboxImagePrepullFailed.WithCause(fmt.Errorf("预拉取尝试未成功: attempt_id=%s status=%d", current.AttemptID, current.Status))
		}
		select {
		case <-waitCtx.Done():
			return PrepullResponse{}, apperr.ErrSandboxImagePrepullFailed.WithCause(waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (s *Service) auditCompositionPrepull(ctx context.Context, attempt CompositionPrepull, systemAudit, joined bool) error {
	detail := map[string]any{"composition_digest": attempt.CompositionDigest, "target_key": attempt.TargetKey, "prepull_status": attempt.Status, "attempt_id": attempt.AttemptID, "joined": joined}
	if systemAudit {
		return s.writeSystemAudit(ctx, 0, "sandbox.composition.prepull", "sandbox_composition", 0, detail)
	}
	return s.writeAuditFromContext(ctx, 0, "sandbox.composition.prepull", "sandbox_composition", 0, detail)
}

// PrepareCompositions 为实验和竞赛发布准备冻结组合，每个摘要只执行一次。
func (s *Service) PrepareCompositions(ctx context.Context, digests []string) error {
	unique, err := uniqueCompositionDigests(digests)
	if err != nil {
		return apperr.ErrSandboxImagePrepullParamInvalid.WithCause(err)
	}
	for _, digest := range unique {
		if _, err := s.prepullComposition(ctx, digest, true); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCompositionPublication retains catalog locks until the caller commits publication.
func (s *Service) ValidateCompositionPublication(ctx context.Context, tenantID int64, digests []string) error {
	if tenantID <= 0 {
		return apperr.ErrSandboxCreateRequestInvalid
	}
	unique, err := uniqueCompositionDigests(digests)
	if err != nil {
		return apperr.ErrSandboxImagePrepullParamInvalid.WithCause(err)
	}
	return s.store.JoinTenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		for _, digest := range unique {
			raw, err := tx.GetCompositionSnapshot(ctx, digest)
			if err != nil {
				return apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
			}
			snapshot, err := verifiedCompositionSnapshot(Sandbox{CompositionDigest: digest, CompositionSnapshot: raw})
			if err != nil {
				return apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
			}
			plan, err := s.loadPreparedSnapshotPlan(ctx, tx, snapshot)
			if err != nil {
				return err
			}
			for _, runtime := range plan.Runtimes {
				if !canPrepareRuntime(runtime.Runtime.Status) || runtime.Image.Status != RuntimeImageStatusAvailable {
					return apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("冻结组合引用已下架的运行时或镜像，不能新发布: composition_digest=%s runtime_id=%d image_id=%d", digest, runtime.Runtime.ID, runtime.Image.ID))
				}
			}
			for _, tool := range plan.Tools {
				if tool.Status != ToolStatusAvailable {
					return apperr.ErrSandboxToolIncompatible.WithCause(fmt.Errorf("冻结组件已下架，不能新发布: composition_digest=%s component_id=%d", digest, tool.ID))
				}
			}
		}
		return nil
	})
}

func uniqueCompositionDigests(values []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		digest := strings.TrimSpace(value)
		if !validPrepullDigest(digest) {
			return nil, fmt.Errorf("组合摘要无效")
		}
		if _, ok := seen[digest]; !ok {
			seen[digest] = struct{}{}
			out = append(out, digest)
		}
	}
	return out, nil
}

func prepullAttemptDetail(stage string, result PrepullResult, cause error) ([]byte, error) {
	detail := map[string]any{"stage": stage, "execution": json.RawMessage(result.Detail)}
	if cause != nil {
		detail["error"] = logging.SanitizeError(cause.Error())
	}
	return jsonBytes(detail)
}

func prepullImageSpecs(closure []contracts.ImageClosureItem) ([]PrepullImageSpec, error) {
	specs := make([]PrepullImageSpec, 0, len(closure))
	for _, item := range closure {
		spec := PrepullImageSpec{ImageURL: item.ImageURL, Command: item.PrepullCommand, Hold: item.PrepullHold}
		for _, mount := range item.EphemeralMounts {
			spec.EphemeralMounts = append(spec.EphemeralMounts, workload.EphemeralMountSpec(mount))
		}
		specs = append(specs, spec)
	}
	specs, err := prepull.Collect(specs)
	if err != nil {
		return nil, err
	}
	for _, spec := range specs {
		if spec.Hold {
			return specs, nil
		}
	}
	return nil, fmt.Errorf("组合预拉取闭包缺少保持镜像")
}

// GetCompositionPrepull 返回当前目标的准备状态；其他集群或已替换节点的证明不能复用。
func (s *Service) GetCompositionPrepull(ctx context.Context, digest string) (PrepullResponse, error) {
	digest = strings.TrimSpace(digest)
	if !validPrepullDigest(digest) {
		return PrepullResponse{}, apperr.ErrSandboxImagePrepullParamInvalid
	}
	target, err := s.orchestrator.CurrentPrepullTarget(ctx)
	if err != nil {
		return PrepullResponse{}, apperr.ErrSandboxImagePrepullFailed.WithCause(err)
	}
	var attempt CompositionPrepull
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		attempt, err = tx.GetCompositionPrepullForUpdate(ctx, target.Key, digest)
		return err
	}); err != nil {
		if storeerr.IsMissing(err) {
			return PrepullResponse{CompositionDigest: digest, TargetKey: target.Key, PrepullStatus: ImagePrepullPending}, nil
		}
		return PrepullResponse{}, apperr.ErrSandboxImagePrepullFailed.WithCause(err)
	}
	return prepullResponseFromModel(attempt)
}
