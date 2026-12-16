package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"chaimir/internal/contracts"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/logging"
)

func (s *Service) GetSandboxLifecycle(ctx context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	var state contracts.SandboxLifecycle
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		state, err = tx.GetSandboxLifecycle(ctx, tenantID, sandboxID)
		return err
	})
	if err != nil {
		return contracts.SandboxLifecycle{}, err
	}
	return state, nil
}

func (s *Service) ConfirmSandboxesDestroyed(ctx context.Context, tenantID int64, sourceRef, scopeRef string, sandboxIDs []int64) (bool, error) {
	if tenantID <= 0 || sourceRef == "" || scopeRef == "" || len(sandboxIDs) == 0 {
		return false, apperr.ErrSandboxContractRequestInvalid
	}
	ordered := slices.Clone(sandboxIDs)
	slices.Sort(ordered)
	if ordered[0] <= 0 {
		return false, apperr.ErrSandboxContractRequestInvalid
	}
	destroyed := true
	err := s.store.JoinTenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		for _, id := range slices.Compact(ordered) {
			state, err := tx.LockSandboxLifecycle(ctx, tenantID, id, sourceRef, scopeRef)
			if err != nil {
				return err
			}
			if state.Status != SandboxStatusDestroyed {
				destroyed = false
				return nil
			}
		}
		return nil
	})
	return destroyed && err == nil, err
}

func (s *Service) GetActiveSandboxLifecycle(ctx context.Context, tenantID int64, sourceRef string) (contracts.SandboxLifecycle, error) {
	sourceRef = strings.TrimSpace(sourceRef)
	if tenantID <= 0 || sourceRef == "" {
		return contracts.SandboxLifecycle{}, apperr.ErrSandboxContractRequestInvalid
	}
	var state contracts.SandboxLifecycle
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		state, err = tx.GetActiveSandboxLifecycle(ctx, tenantID, sourceRef)
		return err
	})
	if err != nil {
		return contracts.SandboxLifecycle{}, err
	}
	return state, nil
}

func (s *Service) WaitSandboxReady(ctx context.Context, tenantID, sandboxID int64, pollInterval time.Duration) error {
	if _, bounded := ctx.Deadline(); !bounded || pollInterval <= 0 {
		return errors.New("等待沙箱就绪需要截止时间和正轮询间隔")
	}
	var last contracts.SandboxLifecycle
	observed := false
	interval := pollInterval
	failure := func(cause error) error {
		return fmt.Errorf("等待沙箱就绪结束; last_status=%d last_phase=%d: %w", last.Status, last.Phase, cause)
	}
	for ctx.Err() == nil {
		state, err := s.GetSandboxLifecycle(ctx, tenantID, sandboxID)
		if ctx.Err() != nil {
			return failure(errors.Join(err, ctx.Err()))
		}
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return failure(err)
		}
		progressed := err == nil && (!observed || state != last)
		if err == nil {
			last, observed = state, true
			switch state.Status {
			case contracts.SandboxStatusRecycling, contracts.SandboxStatusFailed, contracts.SandboxStatusDestroyed:
				return failure(errors.New("沙箱启动已终止"))
			}
			if contracts.SandboxExecutionReady(state.Phase, state.Status) {
				return nil
			}
		}
		interval = nextSandboxReadinessPollInterval(pollInterval, interval, progressed)
		select {
		case <-ctx.Done():
			return failure(ctx.Err())
		case <-time.After(interval):
		}
	}
	return failure(ctx.Err())
}

func nextSandboxReadinessPollInterval(base, current time.Duration, progressed bool) time.Duration {
	if progressed {
		return base
	}
	maximum := max(base, 5*time.Second)
	if current >= maximum/2 {
		return maximum
	}
	return current * 2
}

// PauseSandbox 暂停单个沙箱。
func (s *Service) PauseSandbox(ctx context.Context, req contracts.SandboxControlRequest) (resultErr error) {
	if s.resourceLeaseDuration() <= 0 {
		return apperr.ErrSandboxRecycleConfigInvalid
	}
	if err := validateSandboxControlRequest(req); err != nil {
		return err
	}
	tenantID, sandboxID := req.TenantID, req.SandboxID
	var sb Sandbox
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		sb, err = tx.GetSandbox(ctx, tenantID, sandboxID)
		if err != nil {
			return apperr.ErrSandboxNotFound.WithCause(err)
		}
		if sb.SourceRef != strings.TrimSpace(req.SourceRef) {
			return apperr.ErrSandboxOwnershipInvalid
		}
		if err := validateStateTransition(sb.Status, SandboxStatusPaused); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	if sb.Status == SandboxStatusPaused {
		return nil
	}
	if _, err := s.admittedCompositionSnapshot(sb); err != nil {
		return err
	}
	var acquired bool
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		sb, acquired, err = tx.ClaimSandboxResources(ctx, tenantID, sandboxID, sb.Status, s.resourceLeaseDuration())
		return err
	}); err != nil {
		return apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	if !acquired {
		return apperr.ErrSandboxStateInvalid
	}
	defer func() {
		if resultErr == nil {
			return
		}
		resultErr = errors.Join(resultErr, s.queueFailedPause(ctx, sb, resultErr, false))
	}()
	if err := s.withResourceLease(ctx, sb, func(ctx context.Context) error {
		plan, err := cleanupPlanForSandbox(sb)
		if err != nil {
			return err
		}
		archiveCtx, cancelArchive := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
		err = s.orchestrator.PrepareWorkspaceArchive(archiveCtx, plan)
		cancelArchive()
		if err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		if _, err := s.saveSandboxFiles(ctx, sb, saveBeforeRelease, 0); err != nil {
			return err
		}
		if err := s.orchestrator.StopSandboxCompute(ctx, sb); err != nil {
			return apperr.ErrSandboxRecycleFailed.WithCause(err)
		}
		if sb.SnapshotEnabled && sb.SnapshotExpireAt.After(timex.Now()) {
			retention := time.Until(sb.SnapshotExpireAt)
			snapshotCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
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
		if err := s.orchestrator.StopComputeKeepSnapshot(ctx, sb); err != nil {
			return apperr.ErrSandboxRecycleFailed.WithCause(err)
		}
		return nil
	}); err != nil {
		return err
	}
	ctx, cancelPersist := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancelPersist()
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.GetSandboxForUpdate(ctx, tenantID, sandboxID)
		if err != nil {
			return err
		}
		if current.resourceLeaseToken != sb.resourceLeaseToken || !current.resourceLeaseUntil.After(timex.Now()) || current.Phase != sb.Phase || (current.Status != SandboxStatusReady && current.Status != SandboxStatusRunning && current.Status != SandboxStatusIdle) {
			return apperr.ErrSandboxStateInvalid
		}
		if _, err := tx.ReleaseSandboxResourceLease(ctx, tenantID, sandboxID, sb.resourceLeaseToken); err != nil {
			return err
		}
		if _, err := tx.UpdateSandboxPhaseStatus(ctx, tenantID, sandboxID, sb.Phase, SandboxStatusPaused); err != nil {
			return err
		}
		return s.writeSystemAudit(ctx, tenantID, "sandbox.pause", "sandbox", sandboxID, nil)
	}); err != nil {
		return apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	s.broadcastProgress(ctx, tenantID, sandboxID, sb.Phase, SandboxStatusPaused, logging.TraceFromContext(ctx))
	return nil
}

func (s *Service) queueFailedPause(ctx context.Context, expected Sandbox, cause error, expiredOnly bool) error {
	persistCtx, cancel := asyncPersistenceContext(ctx, timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
	defer cancel()
	logging.ErrorContext(persistCtx, "sandbox pause preparation failed", apperr.AsAppError(cause), slog.Int64("tenant_id", expected.TenantID), slog.Int64("sandbox_id", expected.ID))
	queued := false
	err := s.store.TenantTx(persistCtx, expected.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.GetSandboxForUpdate(ctx, expected.TenantID, expected.ID)
		if err != nil {
			return err
		}
		if current.resourceLeaseToken != expected.resourceLeaseToken || current.resourceLeaseToken == "" || current.Phase != expected.Phase || current.Status != expected.Status || (expiredOnly && current.resourceLeaseUntil.After(timex.Now())) {
			return nil
		}
		queued, err = tx.QueueSandboxRecycle(ctx, current.TenantID, current.ID, current.Status)
		if err != nil {
			return err
		}
		if !queued {
			return apperr.ErrSandboxStateInvalid
		}
		released, err := tx.ReleaseSandboxResourceLease(ctx, current.TenantID, current.ID, current.resourceLeaseToken)
		if err != nil {
			return err
		}
		if !released {
			return errSandboxResourceLeaseLost
		}
		return nil
	})
	if err != nil {
		return apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	if queued {
		s.broadcastProgress(persistCtx, expected.TenantID, expected.ID, expected.Phase, SandboxStatusRecycling, logging.TraceFromContext(ctx))
	}
	return nil
}

// ResumeSandbox 登记单个沙箱恢复，资源创建在提交后异步执行。
func (s *Service) ResumeSandbox(ctx context.Context, req contracts.SandboxControlRequest) error {
	resume, err := s.PrepareSandboxResume(ctx, req)
	if err != nil {
		return err
	}
	return s.store.TenantTx(ctx, req.TenantID, func(ctx context.Context, _ TxStore) error { return resume(ctx) })
}

// PrepareSandboxResume checks the source and retained workload before preparing a transactional resume.
func (s *Service) PrepareSandboxResume(ctx context.Context, req contracts.SandboxControlRequest) (contracts.PreparedSandboxResume, error) {
	if err := validateSandboxControlRequest(req); err != nil {
		return nil, err
	}
	tenantID, sandboxID := req.TenantID, req.SandboxID
	var sb Sandbox
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		sb, err = tx.GetSandbox(ctx, tenantID, sandboxID)
		if err != nil {
			return apperr.ErrSandboxNotFound.WithCause(err)
		}
		if sb.SourceRef != strings.TrimSpace(req.SourceRef) {
			return apperr.ErrSandboxOwnershipInvalid
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return s.prepareSandboxResume(ctx, sb)
}

// DestroySandbox 主动销毁单个沙箱。
func (s *Service) DestroySandbox(ctx context.Context, req contracts.SandboxControlRequest) error {
	if err := validateSandboxControlRequest(req); err != nil {
		return err
	}
	tenantID, sandboxID := req.TenantID, req.SandboxID
	var sb Sandbox
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		sb, err = tx.GetSandbox(ctx, tenantID, sandboxID)
		if err != nil {
			return apperr.ErrSandboxNotFound.WithCause(err)
		}
		if sb.SourceRef != strings.TrimSpace(req.SourceRef) {
			return apperr.ErrSandboxOwnershipInvalid
		}
		if err := validateStateTransition(sb.Status, SandboxStatusRecycling); err != nil {
			return err
		}
		queued, err := tx.QueueSandboxRecycle(ctx, tenantID, sandboxID, sb.Status)
		if err != nil {
			return apperr.ErrSandboxStatePersistFailed.WithCause(err)
		}
		if !queued {
			return apperr.ErrSandboxStatePersistFailed
		}
		return nil
	}); err != nil {
		return err
	}
	return s.recycleOne(ctx, sb, "manual_destroy")
}

func (s *Service) prepareSandboxResume(ctx context.Context, expected Sandbox) (contracts.PreparedSandboxResume, error) {
	if expected.imageSecurityRevoked {
		return nil, apperr.ErrSandboxImageAttestationInvalid
	}
	restart := expected.Status == SandboxStatusPaused || (expected.Status == SandboxStatusDestroyed && strings.TrimSpace(expected.SnapshotRef) != "")
	if restart {
		plan, err := s.planForExistingSandbox(ctx, expected)
		if err != nil {
			return nil, err
		}
		if err := validateSingleSandboxResourceLimit(plan, s.cfg); err != nil {
			return nil, err
		}
	} else if !sandboxExecAllowed(expected) {
		return nil, apperr.ErrSandboxStateInvalid
	}
	tenantID, sandboxID := expected.TenantID, expected.ID
	return func(ctx context.Context) error {
		return s.store.BindCreationTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
			var quota TenantQuota
			if restart {
				var err error
				quota, err = tx.GetTenantQuotaForUpdate(ctx, tenantID)
				if err != nil {
					return apperr.ErrSandboxQuotaInvalid.WithCause(err)
				}
			}
			current, err := tx.GetSandboxForUpdate(ctx, tenantID, sandboxID)
			if err != nil {
				return apperr.ErrSandboxNotFound.WithCause(err)
			}
			if current.imageSecurityRevoked || current.Status != expected.Status || current.Phase != expected.Phase || current.SnapshotRef != expected.SnapshotRef ||
				current.CompositionDigest != expected.CompositionDigest ||
				current.SourceRef != expected.SourceRef || current.resourceLeaseUntil.After(timex.Now()) {
				return apperr.ErrSandboxStateInvalid
			}
			if restart {
				count, err := tx.CountActiveSandboxes(ctx, tenantID)
				if err != nil {
					return apperr.ErrSandboxQuotaInvalid.WithCause(err)
				}
				if current.Status == SandboxStatusDestroyed {
					count++
				}
				if err := validateTenantSandboxCapacity(quota, count, s.cfg); err != nil {
					return err
				}
				started, err := tx.StartRetainedSandbox(ctx, tenantID, sandboxID)
				if err != nil {
					return apperr.ErrSandboxStatePersistFailed.WithCause(err)
				}
				if !started {
					return apperr.ErrSandboxStateInvalid
				}
			} else {
				if !sandboxExecAllowed(current) {
					return apperr.ErrSandboxStateInvalid
				}
				if _, err := s.admittedCompositionSnapshot(current); err != nil {
					return err
				}
				if _, err := tx.UpdateSandboxPhaseStatus(ctx, tenantID, sandboxID, current.Phase, SandboxStatusRunning); err != nil {
					return apperr.ErrSandboxStatePersistFailed.WithCause(err)
				}
			}
			return s.writeSystemAudit(ctx, tenantID, "sandbox.resume", "sandbox", sandboxID, nil)
		}, func(ctx context.Context) error {
			if restart {
				s.scheduleSandboxStart(ctx, tenantID, sandboxID)
			} else {
				s.broadcastProgress(ctx, tenantID, sandboxID, expected.Phase, SandboxStatusRunning, logging.TraceFromContext(ctx))
			}
			return nil
		})
	}, nil
}

func asyncPersistenceContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = time.Second
	}
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}
