// transfer store 文件负责统一导入导出任务的持久化访问边界。
package transfer

import (
	"context"
	"fmt"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/transfer/internal/sqlcgen"

	"github.com/jackc/pgx/v5"
)

type store struct{ db *db.DB }

func NewStore(database *db.DB) (*store, error) {
	if database == nil {
		return nil, fmt.Errorf("transfer store 缺少数据库")
	}
	return &store{db: database}, nil
}

// createTask 加入业务事务，让输入、任务和审计一起提交。
func (s *store) createTask(ctx context.Context, task taskSnapshot) (taskSnapshot, error) {
	joined, err := s.joinTaskTx(ctx, task.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		created, err := sqlcgen.New(tx).CreateTransferTask(ctx, sqlcgen.CreateTransferTaskParams{
			ID: task.TaskID, TenantID: task.TenantID, AccountID: task.AccountID, Subject: task.Subject,
			ContentType: task.ContentType, FileName: task.FileName, MaxAttempts: int32(task.MaxAttempts), Input: task.Input,
		})
		task.CreatedAt = pgtypex.FromTimestamptz(created)
		return err
	})
	if err != nil {
		return taskSnapshot{}, mapStoreError(err)
	}
	if !joined {
		return taskSnapshot{}, apperr.ErrTransferTaskInvalid.WithCause(fmt.Errorf("创建传输任务需要业务事务"))
	}
	return task, nil
}

func (s *store) getTask(ctx context.Context, tenantID, taskID int64) (taskSnapshot, error) {
	var task taskSnapshot
	err := s.withTaskTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := sqlcgen.New(tx).GetTransferTask(ctx, sqlcgen.GetTransferTaskParams{TenantID: tenantID, ID: taskID})
		if err != nil {
			return err
		}
		status, err := statusFromCode(row.Status)
		if err != nil {
			return err
		}
		task = taskSnapshot{TaskID: row.ID, TenantID: tenantID, AccountID: row.AccountID, Subject: row.Subject, Status: status,
			ContentType: row.ContentType, FileName: row.FileName, AttemptCount: int(row.AttemptCount), MaxAttempts: int(row.MaxAttempts),
			artifactRef: row.ArtifactRef, ArtifactSize: row.ArtifactSize, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt),
			CompletedAt: pgtypex.FromTimestamptz(row.CompletedAt), NextAttemptAfter: pgtypex.FromTimestamptz(row.NextAttemptAfter)}
		return nil
	})
	if err != nil {
		return taskSnapshot{}, mapStoreError(err)
	}
	return task, nil
}

func (s *store) listTasks(ctx context.Context, tenantID, accountID int64, status Status, limit, offset int32) ([]TaskDTO, int64, error) {
	code := statusCode(status)
	if code < 0 {
		return nil, 0, apperr.ErrTransferTaskInvalid
	}
	var items []TaskDTO
	var total int64
	err := s.withTaskTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).ListTransferTasks(ctx, sqlcgen.ListTransferTasksParams{TenantID: tenantID, AccountID: accountID, Status: code, PageLimit: limit, PageOffset: offset})
		if err != nil {
			return err
		}
		items = make([]TaskDTO, 0, len(rows))
		for _, row := range rows {
			total = row.Total
			// 空页只有总数，左连接的任务字段均为 NULL。
			if !row.ID.Valid {
				continue
			}
			status, err := statusFromCode(row.Status.Int16)
			if err != nil {
				return err
			}
			items = append(items, taskSnapshot{TaskID: row.ID.Int64, Subject: row.Subject.String, Status: status,
				ContentType: row.ContentType.String, FileName: row.FileName.String, AttemptCount: int(row.AttemptCount.Int32), MaxAttempts: int(row.MaxAttempts.Int32),
				ArtifactSize: row.ArtifactSize.Int64, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt), CompletedAt: pgtypex.FromTimestamptz(row.CompletedAt),
				NextAttemptAfter: pgtypex.FromTimestamptz(row.NextAttemptAfter)}.dto())
		}
		return nil
	})
	if err != nil {
		return nil, 0, mapStoreError(err)
	}
	return items, total, nil
}

// claimTask 使用 task ID 和状态条件原子领取模块 worker 的任务。
func (s *store) claimTask(ctx context.Context, subject string, key taskKey, leaseToken string, leaseDuration time.Duration) (taskSnapshot, error) {
	var out taskSnapshot
	err := s.withTaskTx(ctx, key.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := sqlcgen.New(tx).ClaimTransferTask(ctx, sqlcgen.ClaimTransferTaskParams{
			TenantID: key.TenantID, ID: key.TaskID, Subject: subject, LeaseToken: leaseToken, LeaseMs: leaseDuration.Milliseconds(),
		})
		// 未领取也须等事务成功，不能用未命中掩盖提交失败。
		if storeerr.IsMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		status, err := statusFromCode(row.Status)
		out = taskSnapshot{TenantID: key.TenantID, TaskID: key.TaskID, AccountID: row.AccountID, Status: status,
			ContentType: row.ContentType, FileName: row.FileName, Input: row.Input, leaseToken: leaseToken}
		return err
	})
	if err != nil {
		return taskSnapshot{}, mapTransitionError(err)
	}
	if out.Status != StatusRunning {
		return taskSnapshot{}, errTaskNotClaimable
	}
	return out, nil
}

// renewTaskLease 仅允许当前持有者延长仍有效的任务租约。
func (s *store) renewTaskLease(ctx context.Context, tenantID, taskID int64, leaseToken string, leaseDuration time.Duration) (bool, error) {
	var renewed bool
	err := s.withTaskTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).RenewTransferTaskLease(ctx, sqlcgen.RenewTransferTaskLeaseParams{
			TenantID: tenantID, ID: taskID, LeaseToken: leaseToken,
			LeaseMs: leaseDuration.Milliseconds(),
		})
		if err != nil {
			return err
		}
		renewed = rows > 0
		return nil
	})
	return renewed, mapStoreError(err)
}

// completeTask 独立提交，只有本次事务的结果能决定候选产物的保留或清理。
func (s *store) completeTask(ctx context.Context, task taskSnapshot, ref string, size int64) error {
	err := s.ownTaskTx(ctx, task.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).CompleteTransferTask(ctx, sqlcgen.CompleteTransferTaskParams{
			TenantID: task.TenantID, ID: task.TaskID, LeaseToken: task.leaseToken,
			ArtifactRef: ref, ArtifactSize: size,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return pgx.ErrNoRows
		}
		return nil
	})
	return mapTransitionError(err)
}

// failTask 仅允许持有有效租约的 worker 进入重试或最终失败状态。
func (s *store) failTask(ctx context.Context, task taskSnapshot, reason string, retryDelay time.Duration) error {
	err := s.withTaskTx(ctx, task.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).FailTransferTask(ctx, sqlcgen.FailTransferTaskParams{
			TenantID: task.TenantID, ID: task.TaskID, LeaseToken: task.leaseToken, LastError: reason,
			RetryMs: retryDelay.Milliseconds(),
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return pgx.ErrNoRows
		}
		return nil
	})
	return mapTransitionError(err)
}

// withTaskTx 复用同数据库、同作用域的普通事务，无外层事务时自行提交。
func (s *store) withTaskTx(ctx context.Context, tenantID int64, fn db.TxFunc) error {
	if joined, err := s.joinTaskTx(ctx, tenantID, fn); joined || err != nil {
		return err
	}
	return s.ownTaskTx(ctx, tenantID, fn)
}

func (s *store) ownTaskTx(ctx context.Context, tenantID int64, fn db.TxFunc) error {
	if tenantID == 0 {
		return s.db.WithPlatformTx(ctx, "transfer", fn)
	}
	return s.db.WithTenantTxID(ctx, tenantID, fn)
}

func (s *store) joinTaskTx(ctx context.Context, tenantID int64, fn db.TxFunc) (bool, error) {
	if tenantID < 0 {
		return false, apperr.ErrTransferTaskInvalid
	}
	if tenantID == 0 {
		return s.db.WithPlatformTxIfPresent(ctx, fn)
	}
	return s.db.WithTenantTxIfPresent(ctx, tenantID, fn)
}

// mapStoreError 将数据库未命中归一为 transfer 领域错误码。
func mapStoreError(err error) error {
	if err == nil {
		return nil
	}
	if storeerr.IsMissing(err) {
		return apperr.ErrTransferTaskNotFound
	}
	return apperr.ErrTransferTaskInvalid.WithCause(err)
}

// mapTransitionError 不把租约失效伪装成任务不存在，调用方据此停止当前 worker 的旧执行结果。
func mapTransitionError(err error) error {
	if err == nil {
		return nil
	}
	if storeerr.IsMissing(err) {
		return apperr.ErrTransferTaskInvalid
	}
	return apperr.ErrTransferTaskInvalid.WithCause(err)
}

// countFailures 读取单校窗口内最终失败任务，不把待重试任务当作失败。
func (s *store) countFailures(ctx context.Context, q contracts.AlertMetricQuery) (int64, error) {
	var n int64
	err := s.withTaskTx(ctx, q.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = sqlcgen.New(tx).CountFailedTransfers(ctx, sqlcgen.CountFailedTransfersParams{TenantID: q.TenantID, WindowStart: pgtypex.RequiredTimestamptz(q.From), WindowEnd: pgtypex.RequiredTimestamptz(q.To)})
		return err
	})
	return n, err
}

func (s *store) listDueExports(ctx context.Context, subject string, limit int32) ([]taskKey, error) {
	var items []taskKey
	err := s.db.WithPrivilegedModuleTx(ctx, "transfer", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).ListDueExportTasks(ctx, sqlcgen.ListDueExportTasksParams{Subject: subject, Limit: limit})
		if err != nil {
			return err
		}
		items = make([]taskKey, 0, len(rows))
		for _, row := range rows {
			items = append(items, taskKey{TaskID: row.ID, TenantID: pgtypex.Int8Value(row.TenantID)})
		}
		return nil
	})
	return items, mapStoreError(err)
}
