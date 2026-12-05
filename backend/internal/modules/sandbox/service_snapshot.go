package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	platformdb "chaimir/internal/platform/db"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
)

// persistSandboxSnapshot 在同一租户事务中登记快照引用及其技术事件。
// 数据库明确回滚时只补偿本次新建对象,提交结果不明时保留对象,等待权威数据库状态核对。
type sandboxSnapshotCompensator interface {
	CompensateSandboxSnapshot(context.Context, CreateSandboxPlan, SnapshotResult) error
}

func (s *Service) persistSandboxSnapshot(ctx context.Context, sb Sandbox, plan CreateSandboxPlan, result SnapshotResult, after func(TxStore) error) (Sandbox, error) {
	var saved Sandbox
	err := s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		saved, err = tx.UpdateSandboxSnapshot(ctx, sb.TenantID, sb.ID, sb.resourceLeaseToken, result.Ref, result.Domains, timex.Now(), sb.SnapshotExpireAt)
		if err != nil {
			return apperr.ErrSandboxStatePersistFailed.WithCause(err)
		}
		if after != nil {
			if err := after(tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		return saved, nil
	}
	if len(result.Created) == 0 || errors.Is(err, platformdb.ErrCommitOutcomeUnknown) {
		return Sandbox{}, err
	}

	var current Sandbox
	confirmErr := s.store.TenantTx(context.WithoutCancel(ctx), sb.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		current, err = tx.GetSandboxForUpdate(ctx, sb.TenantID, sb.ID)
		return err
	})
	if confirmErr != nil {
		return Sandbox{}, errors.Join(err, fmt.Errorf("确认快照登记结果失败: %w", confirmErr))
	}
	if current.SnapshotRef == result.Ref && slices.Equal(current.SnapshotDomains, result.Domains) {
		return current, nil
	}
	if current.SnapshotRef != sb.SnapshotRef || !slices.Equal(current.SnapshotDomains, sb.SnapshotDomains) || current.resourceLeaseToken != sb.resourceLeaseToken || !current.resourceLeaseUntil.After(timex.Now()) {
		return Sandbox{}, errors.Join(err, fmt.Errorf("快照登记结果或资源租约已改变,保留本次资源"))
	}
	if errors.Is(err, apperr.ErrSandboxStatePersistFailed) || err != nil {
		compensator, ok := s.orchestrator.(sandboxSnapshotCompensator)
		if !ok {
			return Sandbox{}, errors.Join(err, fmt.Errorf("快照编排器不支持精确补偿,保留本次资源"))
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeDurationSeconds(s.cfg.ReadyTimeoutSeconds))
		defer cancel()
		return Sandbox{}, errors.Join(err, compensator.CompensateSandboxSnapshot(cleanupCtx, plan, result))
	}
	return Sandbox{}, err
}
