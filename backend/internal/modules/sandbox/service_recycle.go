package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/logging"
	"chaimir/pkg/textx"
)

var errSandboxResourceLeaseLost = errors.New("sandbox resource lease lost")

// RunRecycleOnce 执行一轮回收扫描,供后台调度器和测试复用。
func (s *Service) RunRecycleOnce(ctx context.Context) error {
	if s.cfg.RecycleBatchSize <= 0 || s.cfg.ReadyIdleTimeoutSeconds <= 0 || s.cfg.ReadyTimeoutSeconds <= 0 {
		return apperr.ErrSandboxRecycleConfigInvalid
	}
	batchSize, ok := intx.Int32(s.cfg.RecycleBatchSize)
	if !ok || batchSize <= 0 {
		return apperr.ErrSandboxRecycleConfigInvalid
	}
	var failures []error
	revokedSandboxes, err := s.reconcileRevokedImageSandboxes(ctx, batchSize)
	if err != nil {
		failures = append(failures, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(append(failures, err)...)
	}
	if err := s.recoverPendingSandboxStarts(ctx, batchSize); err != nil {
		failures = append(failures, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(append(failures, err)...)
	}
	if err := s.cleanupExpiredPreparationResources(ctx); err != nil {
		logging.ErrorContext(ctx, "expired sandbox preparation cleanup failed", err)
		failures = append(failures, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(append(failures, err)...)
	}
	readyDeadline := timex.Now().Add(-time.Duration(s.cfg.ReadyIdleTimeoutSeconds) * time.Second)
	var candidates []Sandbox
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		if err := tx.MarkIdleSandboxes(ctx); err != nil {
			return apperr.ErrSandboxRecycleScanFailed.WithCause(err)
		}
		var err error
		candidates, err = tx.ListRecycleCandidates(ctx, readyDeadline, batchSize)
		if err != nil {
			return apperr.ErrSandboxRecycleScanFailed.WithCause(err)
		}
		return nil
	}); err != nil {
		return errors.Join(append(failures, err)...)
	}
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if _, handled := revokedSandboxes[candidate.ID]; handled {
			continue
		}
		if err := s.recycleOne(ctx, candidate, "scheduled"); err != nil {
			logging.ErrorContext(ctx, "sandbox scheduled recycle failed", err, slog.Int64("tenant_id", candidate.TenantID), slog.Int64("sandbox_id", candidate.ID))
			failures = append(failures, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(append(failures, err)...)
	}
	var snapshots []Sandbox
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		snapshots, err = tx.ListSnapshotCleanupCandidates(ctx, batchSize)
		if err != nil {
			return apperr.ErrSandboxRecycleScanFailed.WithCause(err)
		}
		return nil
	}); err != nil {
		return errors.Join(append(failures, err)...)
	}
	for _, snapshot := range snapshots {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := s.cleanupExpiredSnapshot(ctx, snapshot); err != nil {
			logging.ErrorContext(ctx, "sandbox snapshot cleanup failed", err, slog.Int64("tenant_id", snapshot.TenantID), slog.Int64("sandbox_id", snapshot.ID), slog.String("namespace", snapshot.Namespace))
			failures = append(failures, err)
		}
	}
	return errors.Join(append(failures, ctx.Err())...)
}

func (s *Service) reconcileRevokedImageSandboxes(ctx context.Context, limit int32) (map[int64]struct{}, error) {
	handled := make(map[int64]struct{})
	var failures []error
	var afterID int64
	for int32(len(handled)) < limit {
		var candidates []Sandbox
		if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
			var err error
			candidates, err = tx.ListImageRevocationCandidates(ctx, s.cfg.AdmittedImageURLs(), afterID, limit)
			return err
		}); err != nil {
			return handled, errors.Join(append(failures, apperr.ErrSandboxRecycleScanFailed.WithCause(err))...)
		}
		if len(candidates) == 0 {
			break
		}
		for _, candidate := range candidates {
			afterID = candidate.ID
			if int32(len(handled)) >= limit {
				break
			}
			if _, revoked := imageSecurityDisposition(s.cfg, candidate); !revoked {
				continue
			}
			handled[candidate.ID] = struct{}{}
			if err := ctx.Err(); err != nil {
				return handled, errors.Join(append(failures, err)...)
			}
			if err := s.recycleOne(ctx, candidate, "image_security_revoked"); err != nil {
				failures = append(failures, fmt.Errorf("image security revoke sandbox %d: %w", candidate.ID, err))
			}
		}
	}
	return handled, errors.Join(failures...)
}

func (s *Service) recoverPendingSandboxStarts(ctx context.Context, limit int32) error {
	deadline := timex.Now().Add(-timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	var pending []Sandbox
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		pending, err = tx.ListPendingSandboxStarts(ctx, deadline, limit)
		return err
	}); err != nil {
		return apperr.ErrSandboxRecycleScanFailed.WithCause(err)
	}
	var failures []error
	for _, sb := range pending {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if sb.Phase != SandboxPhaseInitializing && sb.Status != SandboxStatusCreating {
			err := fmt.Errorf("暂停操作未在预算内确认完成: %w", context.DeadlineExceeded)
			failures = append(failures, errors.Join(err, s.queueFailedPause(ctx, sb, err, true)))
			continue
		}
		if sb.Phase == SandboxPhaseInitializing {
			err := fmt.Errorf("资源操作未在预算内确认完成，不能自动重放: %w", context.DeadlineExceeded)
			failures = append(failures, errors.Join(err, s.markStartupFailed(ctx, sb, "init", err, sb.Status)))
			continue
		}
		s.scheduleSandboxStart(ctx, sb.TenantID, sb.ID)
	}
	return errors.Join(failures...)
}

func (s *Service) cleanupExpiredSnapshot(ctx context.Context, snapshot Sandbox) error {
	leaseDuration := s.resourceLeaseDuration()
	if leaseDuration <= 0 {
		return apperr.ErrSandboxRecycleConfigInvalid
	}
	var claimed Sandbox
	var acquired bool
	if err := s.store.TenantTx(ctx, snapshot.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		claimed, acquired, err = tx.ClaimExpiredSandboxSnapshotCleanup(ctx, snapshot.TenantID, snapshot.ID, leaseDuration)
		return err
	}); err != nil {
		return apperr.ErrSandboxSnapshotCleanupFailed.WithCause(err)
	}
	if !acquired {
		return nil
	}

	err := s.withResourceLease(ctx, claimed, func(ctx context.Context) error {
		cleanupCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
		defer cancel()
		return s.orchestrator.DestroySandboxResources(cleanupCtx, claimed)
	})
	if err != nil {
		return apperr.ErrSandboxSnapshotCleanupFailed.WithCause(errors.Join(err, s.markCleanupFailed(ctx, claimed, err)))
	}

	persistCtx, cancelPersist := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancelPersist()
	var completed bool
	err = s.store.TenantTx(persistCtx, claimed.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		completed, err = tx.CompleteExpiredSandboxSnapshotCleanup(ctx, claimed.TenantID, claimed.ID, claimed.resourceLeaseToken)
		if err != nil {
			return err
		}
		if !completed {
			return errSandboxResourceLeaseLost
		}
		return nil
	})
	if err != nil {
		return apperr.ErrSandboxSnapshotCleanupFailed.WithCause(errors.Join(err, s.markCleanupFailed(ctx, claimed, err)))
	}
	return nil
}

func (s *Service) cleanupExpiredPreparationResources(ctx context.Context) error {
	if s.cfg.SelftestRecycleTimeoutSeconds <= 0 {
		return apperr.ErrSandboxSelftestRecycleConfigInvalid
	}
	cleanupCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.SelftestRecycleTimeoutSeconds))
	defer cancel()
	return s.orchestrator.CleanupExpiredPreparationResources(cleanupCtx)
}

func (s *Service) recycleOne(ctx context.Context, sb Sandbox, reason string) error {
	locked, claimed, revokeEvent, err := s.lockRecycle(ctx, sb, reason == "image_security_revoked")
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	sb = locked
	if sb.imageSecurityRevoked {
		reason = "image_security_revoked"
		if revokeEvent.ID > 0 {
			if err := s.publishSandboxLifecycleOutboxItem(ctx, revokeEvent); err != nil {
				logging.ErrorContext(ctx, "sandbox image revocation event delivery failed", err, slog.Int64("tenant_id", sb.TenantID), slog.Int64("sandbox_id", sb.ID), slog.Int64("outbox_id", revokeEvent.ID))
			}
		}
		s.asyncMu.Lock()
		s.cancelDebouncedSaveLocked(sb.ID)
		s.asyncMu.Unlock()
		s.broadcastProgress(ctx, sb.TenantID, sb.ID, sb.Phase, sb.Status, logging.TraceFromContext(ctx))
		accounts := append([]int64{sb.OwnerAccountID}, sb.SharedAccountIDs...)
		if err := s.notifySandboxRevocation(ctx, sb.TenantID, sb.ID, accounts); err != nil {
			logging.ErrorContext(ctx, "image-revoked sandbox session closure failed", err, slog.Int64("tenant_id", sb.TenantID), slog.Int64("sandbox_id", sb.ID))
		}
	}
	if err := s.withResourceLease(ctx, sb, func(ctx context.Context) error {
		if sb.imageSecurityRevoked {
			cleanupCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
			defer cancel()
			if sb.SnapshotRef != "" && sb.SnapshotExpireAt.After(timex.Now()) {
				return s.orchestrator.StopComputeKeepSnapshot(cleanupCtx, sb)
			}
			return s.orchestrator.DestroySandboxResources(cleanupCtx, sb)
		}
		return s.recycleResources(ctx, sb, shouldPersistBeforeRecycle(sb))
	}); err != nil {
		return apperr.ErrSandboxRecycleFailed.WithCause(errors.Join(err, s.markCleanupFailed(ctx, sb, err)))
	}
	if err := s.completeRecycle(ctx, sb, reason); err != nil {
		return errors.Join(err, s.markCleanupFailed(ctx, sb, err))
	}
	s.broadcastProgress(ctx, sb.TenantID, sb.ID, sb.Phase, SandboxStatusDestroyed, logging.TraceFromContext(ctx))
	s.drainSandboxLifecycleOutboxBestEffort(ctx)
	return nil
}

func (s *Service) recycleResources(ctx context.Context, sb Sandbox, persistWorkspace bool) error {
	if persistWorkspace {
		if _, err := s.admittedCompositionSnapshot(sb); err != nil {
			return err
		}
		plan, err := cleanupPlanForSandbox(sb)
		if err != nil {
			return err
		}
		recoveryCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
		err = s.orchestrator.PrepareWorkspaceArchive(recoveryCtx, plan)
		cancel()
		if err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		if err := s.renewSandboxResourceLease(ctx, sb, s.resourceLeaseDuration()); err != nil {
			return apperr.ErrSandboxRecycleFailed.WithCause(err)
		}
		if _, err := s.saveSandboxFiles(ctx, sb, saveBeforeRelease, 0); err != nil {
			return err
		}
	}
	if sb.Status != SandboxStatusFailed {
		if err := s.orchestrator.StopSandboxCompute(ctx, sb); err != nil {
			return apperr.ErrSandboxRecycleFailed.WithCause(err)
		}
	}
	if sb.SnapshotEnabled && sb.Status != SandboxStatusFailed && sb.Phase != SandboxPhaseAllocating && sb.Phase != SandboxPhaseInitializing && sb.SnapshotExpireAt.After(timex.Now()) {
		retention := time.Until(sb.SnapshotExpireAt)
		snapshotCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
		plan, err := cleanupPlanForSandbox(sb)
		if err != nil {
			cancel()
			return err
		}
		result, err := s.orchestrator.CreateSnapshot(snapshotCtx, plan, retention)
		cancel()
		if err != nil {
			return apperr.ErrSandboxRecycleFailed.WithCause(err)
		}
		updated, err := s.persistSandboxSnapshot(ctx, sb, plan, result)
		if err != nil {
			return err
		}
		sb = updated
	}
	cleanupCtx, cancelCleanup := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancelCleanup()
	var cleanupErr error
	if sb.SnapshotRef != "" && sb.SnapshotExpireAt.After(timex.Now()) {
		cleanupErr = s.orchestrator.StopComputeKeepSnapshot(cleanupCtx, sb)
	} else {
		cleanupErr = s.orchestrator.DestroySandboxResources(cleanupCtx, sb)
	}
	if cleanupErr != nil {
		return apperr.ErrSandboxRecycleFailed.WithCause(cleanupErr)
	}
	return nil
}

func (s *Service) completeRecycle(ctx context.Context, sb Sandbox, reason string) error {
	persistCtx, cancel := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancel()
	return s.store.TenantTx(persistCtx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		completed, err := tx.CompleteSandboxRecycle(ctx, sb.TenantID, sb.ID, sb.resourceLeaseToken)
		if err != nil {
			return apperr.ErrSandboxStatePersistFailed.WithCause(err)
		}
		if !completed {
			return apperr.ErrSandboxRecycleFailed.WithCause(errSandboxResourceLeaseLost)
		}
		if _, err := tx.CreateSandboxLifecycleOutbox(ctx, s.ids.Generate(), sb, SandboxLifecycleEventRecycled, reason, logging.TraceFromContext(ctx), timex.Now()); err != nil {
			return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(err)
		}
		return s.writeSystemAudit(ctx, sb.TenantID, "sandbox.recycle", "sandbox", sb.ID, map[string]any{"reason": reason, "source_ref": sb.SourceRef})
	})
}

// RunSandboxLifecycleOutboxOnce 领取并发布安全撤销和回收终态事件。
func (s *Service) RunSandboxLifecycleOutboxOnce(ctx context.Context) error {
	limit, ok := intx.Int32(s.cfg.LifecycleOutboxBatchSize)
	if !ok || limit <= 0 || s.cfg.LifecycleOutboxStaleMs <= 0 {
		return apperr.ErrSandboxRecycleEventPublishFailed
	}
	now := timex.Now()
	staleBefore := now
	leaseUntil := now.Add(time.Duration(s.cfg.LifecycleOutboxStaleMs) * time.Millisecond)
	var items []SandboxLifecycleOutbox
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		maxAttempts, ok := intx.Int32(s.cfg.LifecycleOutboxMaxAttempts)
		if !ok || maxAttempts <= 0 {
			return apperr.ErrSandboxRecycleEventPublishFailed
		}
		items, err = tx.ClaimPendingSandboxLifecycleOutbox(ctx, limit, maxAttempts, staleBefore, leaseUntil)
		if err != nil {
			return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(err)
		}
		return nil
	}); err != nil {
		return err
	}
	var failures error
	for _, item := range items {
		if err := s.publishSandboxLifecycleOutboxItem(ctx, item); err != nil {
			logging.ErrorContext(ctx, "sandbox lifecycle outbox publish failed", err, slog.Int64("tenant_id", item.TenantID), slog.Int64("sandbox_id", item.SandboxID), slog.Int64("outbox_id", item.ID))
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

func (s *Service) publishSandboxLifecycleOutboxItem(ctx context.Context, item SandboxLifecycleOutbox) error {
	eventCtx := logging.WithTrace(ctx, item.TraceID)
	var subject string
	var payload any
	switch item.EventType {
	case SandboxLifecycleEventImageRevoked:
		subject = contracts.SubjectSandboxImageRevoked
		payload = contracts.SandboxImageRevokedEvent{EventID: ids.Format(item.ID), TenantID: item.TenantID, TraceID: item.TraceID, SandboxID: item.SandboxID, SourceRef: item.SourceRef, ScopeRef: item.ScopeRef, Reason: item.Reason, RevokedAt: item.OccurredAt}
	case SandboxLifecycleEventRecycled:
		subject = contracts.SubjectSandboxRecycled
		payload = contracts.SandboxRecycledEvent{EventID: ids.Format(item.ID), TenantID: item.TenantID, TraceID: item.TraceID, SandboxID: item.SandboxID, SourceRef: item.SourceRef, ScopeRef: item.ScopeRef, Reason: item.Reason, RecycledAt: item.OccurredAt}
	default:
		err := fmt.Errorf("unsupported sandbox lifecycle event type %q", item.EventType)
		markErr := s.recordSandboxLifecycleOutboxFailure(eventCtx, item, err)
		return errors.Join(apperr.ErrSandboxRecycleEventPublishFailed.WithCause(err), markErr)
	}
	if err := s.bus.Publish(eventCtx, subject, payload); err != nil {
		markErr := s.recordSandboxLifecycleOutboxFailure(eventCtx, item, err)
		return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(errors.Join(err, markErr))
	}
	return s.markSandboxLifecycleOutboxPublished(eventCtx, item)
}

func (s *Service) markSandboxLifecycleOutboxPublished(ctx context.Context, item SandboxLifecycleOutbox) error {
	return s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		_, err := tx.MarkSandboxLifecycleOutboxPublished(ctx, item.TenantID, item.ID, item.LeaseToken)
		if err != nil {
			return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(err)
		}
		return nil
	})
}

func (s *Service) recordSandboxLifecycleOutboxFailure(ctx context.Context, item SandboxLifecycleOutbox, cause error) error {
	return s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		_, err := tx.MarkSandboxLifecycleOutboxFailed(ctx, item.TenantID, item.ID, textx.TruncateRunes(logging.ErrorText(cause), 255), item.LeaseToken)
		return err
	})
}

func (s *Service) drainSandboxLifecycleOutboxBestEffort(ctx context.Context) {
	if err := s.RunSandboxLifecycleOutboxOnce(ctx); err != nil {
		logging.ErrorContext(ctx, "sandbox lifecycle outbox drain failed", err)
	}
}

func shouldPersistBeforeRecycle(sb Sandbox) bool {
	if sb.Status == SandboxStatusFailed {
		return false
	}
	if sb.Status == SandboxStatusRecycling && sb.recycleSaved {
		return false
	}
	return sb.Phase == SandboxPhaseReady || sb.Phase == SandboxPhaseFullyReady
}

func (s *Service) lockRecycle(ctx context.Context, sb Sandbox, requireRevoked bool) (Sandbox, bool, SandboxLifecycleOutbox, error) {
	if sb.Status != SandboxStatusRecycling {
		if err := validateStateTransition(sb.Status, SandboxStatusRecycling); err != nil {
			return Sandbox{}, false, SandboxLifecycleOutbox{}, err
		}
	}
	leaseDuration := s.resourceLeaseDuration()
	if leaseDuration <= 0 {
		return Sandbox{}, false, SandboxLifecycleOutbox{}, apperr.ErrSandboxRecycleConfigInvalid
	}
	var claimed Sandbox
	var acquired bool
	var revokeEvent SandboxLifecycleOutbox
	var revokedImage contracts.ImageClosureItem
	_, revoked := imageSecurityDisposition(s.cfg, sb)
	if requireRevoked && !revoked {
		return Sandbox{}, false, SandboxLifecycleOutbox{}, nil
	}
	err := s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		if revoked {
			current, err := tx.GetSandboxForUpdate(ctx, sb.TenantID, sb.ID)
			if err != nil {
				return apperr.ErrSandboxStatePersistFailed.WithCause(err)
			}
			sb = current
			revokedImage, revoked = imageSecurityDisposition(s.cfg, current)
			if !revoked {
				return nil
			}
			expectedStatus := current.Status
			if current.imageSecurityRevoked {
				pending, err := tx.GetSandboxImageRevocationOutbox(ctx, current.TenantID, current.ID)
				if err != nil {
					return apperr.ErrSandboxStatePersistFailed.WithCause(err)
				}
				maxAttempts, ok := intx.Int32(s.cfg.LifecycleOutboxMaxAttempts)
				if !ok || maxAttempts <= 0 || s.cfg.LifecycleOutboxStaleMs <= 0 {
					return apperr.ErrSandboxRecycleConfigInvalid
				}
				now := timex.Now()
				switch pending.Status {
				case LifecycleOutboxStatusPublished:
				case LifecycleOutboxStatusPublishing:
					if pending.LeaseUntil.After(now) {
						return nil
					}
					fallthrough
				case LifecycleOutboxStatusPending, LifecycleOutboxStatusFailed:
					if pending.RetryCount < maxAttempts {
						var eventClaimed bool
						revokeEvent, eventClaimed, err = tx.ClaimSandboxLifecycleOutboxByID(
							ctx, current.TenantID, pending.ID, maxAttempts, now,
							now.Add(time.Duration(s.cfg.LifecycleOutboxStaleMs)*time.Millisecond))
						if err != nil {
							return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(err)
						}
						if !eventClaimed {
							return nil
						}
					}
				default:
					return apperr.ErrSandboxStatePersistFailed.WithCause(fmt.Errorf("unsupported sandbox image revocation outbox status %d", pending.Status))
				}
				claimed, acquired, err = tx.ClaimSandboxRecycle(ctx, current.TenantID, current.ID, expectedStatus, leaseDuration, false)
				if err != nil {
					return apperr.ErrSandboxStatePersistFailed.WithCause(err)
				}
				return nil
			}
			claimed, acquired, err = tx.ClaimSandboxRecycle(ctx, current.TenantID, current.ID, expectedStatus, leaseDuration, true)
			if err != nil {
				return apperr.ErrSandboxStatePersistFailed.WithCause(err)
			}
			if !acquired {
				return nil
			}
			outboxID := s.ids.Generate()
			if _, err := tx.CreateSandboxLifecycleOutbox(ctx, outboxID, claimed, SandboxLifecycleEventImageRevoked, "image_security_revoked", logging.TraceFromContext(ctx), timex.Now()); err != nil {
				return apperr.ErrSandboxStatePersistFailed.WithCause(err)
			}
			maxAttempts, ok := intx.Int32(s.cfg.LifecycleOutboxMaxAttempts)
			if !ok || maxAttempts <= 0 || s.cfg.LifecycleOutboxStaleMs <= 0 {
				return apperr.ErrSandboxRecycleConfigInvalid
			}
			now := timex.Now()
			var eventClaimed bool
			revokeEvent, eventClaimed, err = tx.ClaimSandboxLifecycleOutboxByID(
				ctx, claimed.TenantID, outboxID, maxAttempts, now,
				now.Add(time.Duration(s.cfg.LifecycleOutboxStaleMs)*time.Millisecond))
			if err != nil {
				return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(err)
			}
			if !eventClaimed {
				return apperr.ErrSandboxRecycleEventPublishFailed.WithCause(fmt.Errorf("new image revocation event could not be claimed"))
			}
			return s.writeSystemAudit(ctx, claimed.TenantID, "sandbox.image_security_revoke", "sandbox", claimed.ID, map[string]any{"image_url": revokedImage.ImageURL, "composition_digest": claimed.CompositionDigest})
		}
		claimed, acquired, err = tx.ClaimSandboxRecycle(ctx, sb.TenantID, sb.ID, sb.Status, leaseDuration, false)
		if err != nil {
			return apperr.ErrSandboxStatePersistFailed.WithCause(err)
		}
		return nil
	})
	if err != nil {
		return Sandbox{}, false, SandboxLifecycleOutbox{}, err
	}
	return claimed, acquired, revokeEvent, nil
}

func imageSecurityDisposition(cfg config.SandboxConfig, sb Sandbox) (contracts.ImageClosureItem, bool) {
	if sb.imageSecurityRevoked {
		return contracts.ImageClosureItem{}, true
	}
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil || validateCompositionImageClosure(snapshot) != nil {
		return contracts.ImageClosureItem{}, true
	}
	return firstUnadmittedImage(cfg, snapshot.ImageClosure)
}

func (s *Service) withResourceLease(ctx context.Context, sb Sandbox, run func(context.Context) error) error {
	leaseDuration := s.resourceLeaseDuration()
	started, _, err := background.WithRenewal(ctx, leaseDuration, func(ctx context.Context) (bool, error) {
		err := s.renewSandboxResourceLease(ctx, sb, leaseDuration)
		return err == nil, err
	}, run)
	if !started && err == nil {
		return errSandboxResourceLeaseLost
	}
	return err
}

func (s *Service) resourceLeaseDuration() time.Duration {
	if s.cfg.ExecTimeoutSeconds <= 0 || s.cfg.ReadyTimeoutSeconds <= 0 {
		return 0
	}
	return timeDurationSeconds(s.cfg.ExecTimeoutSeconds) + timeDurationSeconds(s.cfg.ReadyTimeoutSeconds)
}

func (s *Service) renewSandboxResourceLease(ctx context.Context, sb Sandbox, leaseDuration time.Duration) error {
	var renewed bool
	if err := s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		renewed, err = tx.RenewSandboxResourceLease(ctx, sb.TenantID, sb.ID, sb.resourceLeaseToken, leaseDuration)
		return err
	}); err != nil {
		return err
	}
	if !renewed {
		return errSandboxResourceLeaseLost
	}
	return nil
}

func (s *Service) markCleanupFailed(ctx context.Context, sb Sandbox, cause error) error {
	stage := "recycle"
	if sb.Status == SandboxStatusDestroyed {
		stage = "snapshot_cleanup"
	}
	logging.ErrorContext(ctx, "sandbox cleanup failed", apperr.AsAppError(cause), slog.Int64("tenant_id", sb.TenantID), slog.Int64("sandbox_id", sb.ID), slog.String("stage", stage))
	persistCtx, cancel := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancel()
	var released bool
	err := s.store.TenantTx(persistCtx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		released, err = tx.ReleaseSandboxResourceLease(ctx, sb.TenantID, sb.ID, sb.resourceLeaseToken)
		return err
	})
	if err != nil {
		logging.ErrorContext(persistCtx, "sandbox recycle failure mark failed", apperr.AsAppError(err), slog.Int64("tenant_id", sb.TenantID), slog.Int64("sandbox_id", sb.ID))
		return err
	}
	if !released {
		return nil
	}
	if sb.Status == SandboxStatusRecycling {
		s.broadcastProgress(ctx, sb.TenantID, sb.ID, sb.Phase, SandboxStatusRecycling, logging.TraceFromContext(ctx))
	}
	return nil
}

// RecycleByScopeRef 只在确认作用域内没有未销毁的沙箱后返回成功。
func (s *Service) RecycleByScopeRef(ctx context.Context, req contracts.SandboxRecycleRequest) error {
	req.SourceRef = strings.TrimSpace(req.SourceRef)
	req.ScopeRef = strings.TrimSpace(req.ScopeRef)
	if req.TenantID <= 0 || !auth.ValidSourceRef(req.SourceRef) || !auth.ValidScopeRef(req.ScopeRef) {
		return apperr.ErrSandboxRecycleRequestInvalid
	}
	var items []Sandbox
	scan := func(ctx context.Context, tx TxStore) error {
		var err error
		items, err = tx.ListSandboxesByScopeRef(ctx, req.TenantID, req.ScopeRef)
		if err != nil {
			return apperr.ErrSandboxRecycleScanFailed.WithCause(err)
		}
		for _, item := range items {
			if item.SourceRef != req.SourceRef {
				return apperr.ErrSandboxOwnershipInvalid
			}
		}
		return nil
	}
	if err := s.store.TenantTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := scan(ctx, tx); err != nil {
			return err
		}
		// Match the row lock order used by shared-account transactions.
		slices.SortFunc(items, func(a, b Sandbox) int { return cmp.Compare(a.ID, b.ID) })
		for _, item := range items {
			if item.Status != SandboxStatusRecycling {
				if err := validateStateTransition(item.Status, SandboxStatusRecycling); err != nil {
					return err
				}
			}
			queued, err := tx.QueueSandboxRecycle(ctx, item.TenantID, item.ID, item.Status)
			if err != nil {
				return apperr.ErrSandboxStatePersistFailed.WithCause(err)
			}
			if !queued {
				return apperr.ErrSandboxStatePersistFailed
			}
		}
		return nil
	}); err != nil || len(items) == 0 {
		return err
	}
	var result error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if err := s.recycleOne(ctx, item, req.Reason); err != nil {
			result = errors.Join(result, fmt.Errorf("recycle sandbox %d: %w", item.ID, err))
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(result, err)
	}
	// A missed claim is normal for workers, but it is not proof of completion.
	if err := s.store.TenantTx(ctx, req.TenantID, scan); err != nil {
		return errors.Join(result, err)
	}
	if len(items) != 0 {
		result = errors.Join(result, apperr.ErrSandboxRecycleFailed)
	}
	if result != nil {
		return apperr.ErrSandboxRecycleFailed.WithCause(result)
	}
	return nil
}
