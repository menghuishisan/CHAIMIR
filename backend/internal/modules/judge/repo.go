// judge repo 文件定义 M3 持久化接口和数据库事务边界,是 service 访问数据库的唯一入口。
package judge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/judge/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"
	"github.com/jackc/pgx/v5"
)

// Store 定义 service 所需的 judge 持久化能力,不暴露 sqlc 行类型。
type Store interface {
	GetJudgeTaskInfo(ctx context.Context, tenantID, taskID int64) (JudgeTaskInfo, error)
	PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的 judge 数据访问能力。
type TxStore interface {
	ReadAlertMetrics(context.Context, contracts.AlertMetricQuery) (map[string]float64, error)
	GetJudgerByCode(ctx context.Context, code string) (Judger, error)
	GetJudgerByID(ctx context.Context, id int64) (Judger, error)
	ListJudgers(ctx context.Context) ([]Judger, error)
	UpsertJudger(ctx context.Context, id int64, req JudgerRequest, spec JudgerResourceSpec, selftestStatus int16) (Judger, error)
	UpdateJudgerExecutionState(ctx context.Context, original Judger, spec JudgerResourceSpec, selftestStatus, status int16) (Judger, error)
	CreateJudgeTask(ctx context.Context, task JudgeTask) (JudgeTask, error)
	GetJudgeTask(ctx context.Context, tenantID, taskID int64) (JudgeTask, error)
	GetJudgeTaskBySourceRef(ctx context.Context, tenantID int64, sourceRef, problemRef string) (JudgeTask, error)
	GetJudgeTaskInfo(ctx context.Context, tenantID, taskID int64) (JudgeTaskInfo, error)
	ListJudgeTasksBySourceRef(ctx context.Context, tenantID int64, sourceRef string) ([]JudgeTask, error)
	ListRecentJudgeTasksBySubmitterProblem(ctx context.Context, tenantID, submitterTenantID, submitterID int64, problemRef string, windowSeconds int32) ([]JudgeTask, error)
	ListJudgeTasks(ctx context.Context, tenantID int64, sourceRef string, pendingManual bool, sourceOwnerID int64, state string, modules []string, limit, offset int32) ([]JudgeTaskInfo, int64, error)
	CountJudgeTasksByState(ctx context.Context, tenantID int64, sourceRef string, pendingManual bool, sourceOwnerID int64, modules []string) (pagex.FacetGroup, error)
	CancelQueuedJudgeTask(ctx context.Context, tenantID, taskID int64) (JudgeTask, error)
	ResetJudgeTaskForRejudge(ctx context.Context, tenantID, taskID int64, snapshot JudgeInputSnapshot) (JudgeTask, error)
	DequeueJudgeTasks(ctx context.Context, limit int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]JudgeTask, error)
	FailExpiredJudgeTasks(ctx context.Context, limit int32, staleBefore time.Time) ([]JudgeTask, error)
	RenewJudgeTaskLease(ctx context.Context, tenantID, taskID int64, leaseToken string, leaseUntil time.Time) (bool, error)
	CompleteJudgeTask(ctx context.Context, tenantID, taskID int64, leaseToken string) (JudgeTask, error)
	RetryJudgeTask(ctx context.Context, tenantID, taskID int64, reason, leaseToken string) (JudgeTask, error)
	FailJudgeTask(ctx context.Context, tenantID, taskID int64, reason, leaseToken string) (JudgeTask, error)
	CompleteManualJudgeTask(ctx context.Context, tenantID, taskID int64) (JudgeTask, error)
	AppendJudgeResult(ctx context.Context, result JudgeResult) (JudgeResult, error)
	CreateOutbox(ctx context.Context, id int64, tenantID, taskID int64, subject string, payload any) (JudgeEventOutbox, error)
	ClaimPendingOutbox(ctx context.Context, limit, maxAttempts int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]JudgeEventOutbox, error)
	ExhaustExpiredEventOutbox(ctx context.Context, maxAttempts int32, staleBefore time.Time) (int64, error)
	MarkOutboxPublished(ctx context.Context, tenantID, id int64, leaseToken string) (JudgeEventOutbox, error)
	MarkOutboxFailed(ctx context.Context, tenantID, id int64, reason, leaseToken string) (JudgeEventOutbox, error)
	FindExactFingerprints(ctx context.Context, tenantID int64, problemRef, codeHash string) ([]SubmissionFingerprint, error)
	ListFingerprintsForProblem(ctx context.Context, tenantID int64, problemRef, excludeSourceRef string, sourceRefs []string) ([]SubmissionFingerprint, error)
}

type compositionReader interface {
	contracts.SandboxCompositionReadService
	contracts.SandboxPlatformCompositionReadService
}

type store struct {
	database     *db.DB
	compositions compositionReader
}

type txStore struct {
	q            *sqlcgen.Queries
	compositions compositionReader
}

// NewStore 创建 judge 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB, compositions compositionReader) Store {
	return &store{database: database, compositions: compositions}
}

// PlatformTx 以 M3 维护角色操作平台判题器目录，并允许同事务追加审计。
func (s *store) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("judge store 未初始化")
	}
	return s.database.WithPlatformTx(ctx, "judge", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions})
	})
}

// TenantTx 在注入 RLS 租户变量后访问租户内判题表。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("judge store 未初始化")
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions})
	})
}

// GetJudgeTaskInfo 在同数据库、同租户事务中只读，避免调用方持锁时再占连接。
func (s *store) GetJudgeTaskInfo(ctx context.Context, tenantID, taskID int64) (JudgeTaskInfo, error) {
	if s == nil {
		return JudgeTaskInfo{}, fmt.Errorf("judge store 未初始化")
	}
	var info JudgeTaskInfo
	err := s.database.WithTenantReadTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		info, err = (&txStore{q: sqlcgen.New(tx), compositions: s.compositions}).GetJudgeTaskInfo(ctx, tenantID, taskID)
		return err
	})
	return info, err
}

// PrivilegedTx 用于 worker 跨租户扫描队列和 outbox,不得作为普通业务路径使用。
func (s *store) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("judge store 未初始化")
	}
	return s.database.WithPrivilegedModuleTx(ctx, "judge", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions})
	})
}

// GetJudgerByCode 按 code 查询判题器。
func (s *txStore) GetJudgerByCode(ctx context.Context, code string) (Judger, error) {
	row, err := s.q.GetJudgerByCode(ctx, code)
	if err != nil {
		return Judger{}, err
	}
	return s.loadJudger(ctx, row)
}

// GetJudgerByID 按 ID 查询判题器。
func (s *txStore) GetJudgerByID(ctx context.Context, id int64) (Judger, error) {
	row, err := s.q.GetJudgerByID(ctx, id)
	if err != nil {
		return Judger{}, err
	}
	return s.loadJudger(ctx, row)
}

// ListJudgers 查询判题器列表。
func (s *txStore) ListJudgers(ctx context.Context) ([]Judger, error) {
	rows, err := s.q.ListJudgers(ctx)
	if err != nil {
		return nil, err
	}
	return s.loadJudgers(ctx, rows)
}

// UpsertJudger 新建或更新判题器定义。
func (s *txStore) UpsertJudger(ctx context.Context, id int64, req JudgerRequest, spec JudgerResourceSpec, selftestStatus int16) (Judger, error) {
	raw, err := spec.StorageJSON()
	if err != nil {
		return Judger{}, err
	}
	row, err := s.q.UpsertJudger(ctx, sqlcgen.UpsertJudgerParams{
		ID:                id,
		Code:              req.Code,
		Name:              req.Name,
		Type:              req.Type,
		RuntimeRequired:   req.RuntimeRequired,
		TimeoutSec:        req.TimeoutSec,
		ResourceSpec:      raw,
		CompositionDigest: pgtypex.Text(spec.CompositionSnapshot.Digest),
		SelftestStatus:    selftestStatus,
		Status:            req.Status,
	})
	if err != nil {
		return Judger{}, err
	}
	return s.loadJudger(ctx, row)
}

// UpdateJudgerExecutionState 仅回写所验证配置的执行状态,拒绝覆盖并发管理修改。
func (s *txStore) UpdateJudgerExecutionState(ctx context.Context, original Judger, spec JudgerResourceSpec, selftestStatus, status int16) (Judger, error) {
	raw, err := spec.StorageJSON()
	if err != nil {
		return Judger{}, err
	}
	row, err := s.q.UpdateJudgerExecutionState(ctx, sqlcgen.UpdateJudgerExecutionStateParams{
		ID: original.ID, ExpectedUpdatedAt: timex.RequiredTimestamptz(original.UpdatedAt),
		ResourceSpec: raw, CompositionDigest: pgtypex.Text(spec.CompositionSnapshot.Digest), SelftestStatus: selftestStatus, Status: status,
	})
	if err != nil {
		return Judger{}, err
	}
	return s.loadJudger(ctx, row)
}

// CreateJudgeTask 创建判题任务。
func (s *txStore) CreateJudgeTask(ctx context.Context, task JudgeTask) (JudgeTask, error) {
	sourceScope, err := judgeSourceScopeCode(task.SourceScope)
	if err != nil {
		return JudgeTask{}, apperr.ErrJudgeSubmitInvalid.WithCause(err)
	}
	targetSandboxID := pgtypex.Int8When(0, false)
	if task.TargetSandboxRef != "" {
		id, err := parseSandboxRef(task.TargetSandboxRef)
		if err != nil {
			return JudgeTask{}, err
		}
		targetSandboxID = pgtypex.Int8(id)
	}
	raw, err := jsonx.AnyBytes(task.InputSnapshot, apperr.ErrJudgeSubmitInvalid)
	if err != nil {
		return JudgeTask{}, err
	}
	var features []byte
	if task.codeFeatures != nil {
		features, err = jsonx.AnyBytes(task.codeFeatures, apperr.ErrFingerprintRequestInvalid)
		if err != nil {
			return JudgeTask{}, err
		}
	}
	codeHash, err := optionalSHA256Digest(task.CodeHash)
	if err != nil {
		return JudgeTask{}, apperr.ErrJudgeSubmitInvalid.WithCause(err)
	}
	row, err := s.q.CreateJudgeTask(ctx, sqlcgen.CreateJudgeTaskParams{
		ID:                task.ID,
		TenantID:          task.TenantID,
		JudgerID:          task.JudgerID,
		SourceRef:         task.SourceRef,
		SourceOwnerID:     task.SourceOwnerID,
		SourceCourseID:    task.SourceCourseID,
		SourceScope:       sourceScope,
		SubmitterID:       task.SubmitterID,
		SubmitterTenantID: task.SubmitterTenantID,
		ProblemRef:        task.ProblemRef,
		CodeStorageKey:    task.CodeStorageKey,
		CodeHash:          codeHash,
		InputSnapshot:     raw,
		CompositionDigest: pgtypex.Text(task.InputSnapshot.CompositionSnapshot.Digest),
		SimVector:         features,
		TargetSandboxID:   targetSandboxID,
		Priority:          task.Priority,
		Status:            task.Status,
		MaxRetries:        task.MaxRetries,
	})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// GetJudgeTask 查询任务。
func (s *txStore) GetJudgeTask(ctx context.Context, tenantID, taskID int64) (JudgeTask, error) {
	row, err := s.q.GetJudgeTask(ctx, sqlcgen.GetJudgeTaskParams{TenantID: tenantID, ID: taskID})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// GetJudgeTaskBySourceRef 按来源和题目读取已存在任务,允许实验实例下多个检查点各自幂等。
func (s *txStore) GetJudgeTaskBySourceRef(ctx context.Context, tenantID int64, sourceRef, problemRef string) (JudgeTask, error) {
	row, err := s.q.GetJudgeTaskBySourceRef(ctx, sqlcgen.GetJudgeTaskBySourceRefParams{TenantID: tenantID, SourceRef: sourceRef, ProblemRef: problemRef})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// GetJudgeTaskInfo 查询任务及其结果。
func (s *txStore) GetJudgeTaskInfo(ctx context.Context, tenantID, taskID int64) (JudgeTaskInfo, error) {
	row, err := s.q.GetJudgeTaskWithResult(ctx, sqlcgen.GetJudgeTaskWithResultParams{TenantID: tenantID, ID: taskID})
	if err != nil {
		return JudgeTaskInfo{}, err
	}
	return s.loadTaskInfo(ctx, row)
}

// ListJudgeTasksBySourceRef 查询来源下所有任务。
func (s *txStore) ListJudgeTasksBySourceRef(ctx context.Context, tenantID int64, sourceRef string) ([]JudgeTask, error) {
	rows, err := s.q.ListJudgeTasksBySourceRef(ctx, sqlcgen.ListJudgeTasksBySourceRefParams{TenantID: tenantID, SourceRef: sourceRef})
	if err != nil {
		return nil, err
	}
	return loadTasksFromRows(ctx, s, rows, func(row sqlcgen.ListJudgeTasksBySourceRefRow) sqlcgen.GetJudgeTaskRow {
		return sqlcgen.GetJudgeTaskRow(row)
	})
}

// ListRecentJudgeTasksBySubmitterProblem 查询同账号同题限频窗口内的提交任务。
func (s *txStore) ListRecentJudgeTasksBySubmitterProblem(ctx context.Context, tenantID, submitterTenantID, submitterID int64, problemRef string, windowSeconds int32) ([]JudgeTask, error) {
	rows, err := s.q.ListRecentJudgeTasksBySubmitterProblem(ctx, sqlcgen.ListRecentJudgeTasksBySubmitterProblemParams{TenantID: tenantID, SubmitterTenantID: submitterTenantID, SubmitterID: submitterID, ProblemRef: problemRef, Column5: windowSeconds})
	if err != nil {
		return nil, err
	}
	return loadTasksFromRows(ctx, s, rows, func(row sqlcgen.ListRecentJudgeTasksBySubmitterProblemRow) sqlcgen.GetJudgeTaskRow {
		return sqlcgen.GetJudgeTaskRow(row)
	})
}

// ListJudgeTasks 查询任务分页列表。
// state 取运维分组(空串不筛 / active 排队与执行中 / abnormal 失败),
// 总数按同一条件计,与列表同口径。
func (s *txStore) ListJudgeTasks(ctx context.Context, tenantID int64, sourceRef string, pendingManual bool, sourceOwnerID int64, state string, modules []string, limit, offset int32) ([]JudgeTaskInfo, int64, error) {
	rows, err := s.q.ListJudgeTasks(ctx, sqlcgen.ListJudgeTasksParams{TenantID: tenantID, Column2: sourceRef, Column3: pendingManual, Column4: sourceOwnerID, State: state, EnabledModules: modules, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountJudgeTasks(ctx, sqlcgen.CountJudgeTasksParams{TenantID: tenantID, Column2: sourceRef, Column3: pendingManual, Column4: sourceOwnerID, State: state, EnabledModules: modules})
	if err != nil {
		return nil, 0, err
	}
	items, err := s.loadTaskInfos(ctx, rows)
	return items, total, err
}

// CountJudgeTasksByState 按运维分组聚合判题任务(套用来源、人工评分与本人范围,不套用 state);
// 不属于任何分组的任务(成功、取消)不返回。
func (s *txStore) CountJudgeTasksByState(ctx context.Context, tenantID int64, sourceRef string, pendingManual bool, sourceOwnerID int64, modules []string) (pagex.FacetGroup, error) {
	rows, err := s.q.CountJudgeTasksByState(ctx, sqlcgen.CountJudgeTasksByStateParams{TenantID: tenantID, EnabledModules: modules, SourceRef: sourceRef, PendingManual: pendingManual, SourceOwnerID: sourceOwnerID})
	if err != nil {
		return nil, err
	}
	group := pagex.FacetGroup{}
	for _, row := range rows {
		if row.State == "other" {
			continue
		}
		group.Add(row.State, row.Count)
	}
	return group, nil
}

// CancelQueuedJudgeTask 取消排队任务。
func (s *txStore) CancelQueuedJudgeTask(ctx context.Context, tenantID, taskID int64) (JudgeTask, error) {
	row, err := s.q.CancelQueuedJudgeTask(ctx, sqlcgen.CancelQueuedJudgeTaskParams{TenantID: tenantID, ID: taskID})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// ResetJudgeTaskForRejudge 重置任务进入重判队列。
func (s *txStore) ResetJudgeTaskForRejudge(ctx context.Context, tenantID, taskID int64, snapshot JudgeInputSnapshot) (JudgeTask, error) {
	raw, err := jsonx.AnyBytes(snapshot, apperr.ErrJudgeSubmitInvalid)
	if err != nil {
		return JudgeTask{}, err
	}
	row, err := s.q.ResetJudgeTaskForRejudge(ctx, sqlcgen.ResetJudgeTaskForRejudgeParams{TenantID: tenantID, ID: taskID, InputSnapshot: raw, CompositionDigest: pgtypex.Text(snapshot.CompositionSnapshot.Digest)})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// DequeueJudgeTasks 跨租户领取队列任务。
func (s *txStore) DequeueJudgeTasks(ctx context.Context, limit int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]JudgeTask, error) {
	rows, err := s.q.DequeueJudgeTasks(ctx, sqlcgen.DequeueJudgeTasksParams{LeaseToken: leaseToken, LeaseUntil: timex.RequiredTimestamptz(leaseUntil), StaleBefore: timex.RequiredTimestamptz(staleBefore), Limit: limit})
	if err != nil {
		return nil, err
	}
	return loadTasksFromRows(ctx, s, rows, func(row sqlcgen.DequeueJudgeTasksRow) sqlcgen.GetJudgeTaskRow {
		return sqlcgen.GetJudgeTaskRow(row)
	})
}

// FailExpiredJudgeTasks 终止已耗尽重试次数的过期执行租约,避免任务永久停留 judging。
func (s *txStore) FailExpiredJudgeTasks(ctx context.Context, limit int32, staleBefore time.Time) ([]JudgeTask, error) {
	rows, err := s.q.FailExpiredJudgeTasks(ctx, sqlcgen.FailExpiredJudgeTasksParams{PageLimit: limit, StaleBefore: timex.RequiredTimestamptz(staleBefore)})
	if err != nil {
		return nil, err
	}
	return loadTasksFromRows(ctx, s, rows, func(row sqlcgen.FailExpiredJudgeTasksRow) sqlcgen.GetJudgeTaskRow {
		return sqlcgen.GetJudgeTaskRow(row)
	})
}

// RenewJudgeTaskLease 延长当前 worker 的执行租约,未命中表示租约已被收回或任务已终态。
func (s *txStore) RenewJudgeTaskLease(ctx context.Context, tenantID, taskID int64, leaseToken string, leaseUntil time.Time) (bool, error) {
	updated, err := s.q.RenewJudgeTaskLease(ctx, sqlcgen.RenewJudgeTaskLeaseParams{
		TenantID:   tenantID,
		ID:         taskID,
		LeaseToken: leaseToken,
		LeaseUntil: timex.RequiredTimestamptz(leaseUntil),
	})
	return updated > 0, err
}

// CompleteJudgeTask 标记任务完成。
func (s *txStore) CompleteJudgeTask(ctx context.Context, tenantID, taskID int64, leaseToken string) (JudgeTask, error) {
	row, err := s.q.CompleteJudgeTask(ctx, sqlcgen.CompleteJudgeTaskParams{TenantID: tenantID, ID: taskID, LeaseToken: leaseToken})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// RetryJudgeTask 标记任务重试入队。
func (s *txStore) RetryJudgeTask(ctx context.Context, tenantID, taskID int64, reason, leaseToken string) (JudgeTask, error) {
	row, err := s.q.RetryJudgeTask(ctx, sqlcgen.RetryJudgeTaskParams{TenantID: tenantID, ID: taskID, LastError: pgtypex.Text(reason), LeaseToken: leaseToken})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// FailJudgeTask 标记任务失败终态。
func (s *txStore) FailJudgeTask(ctx context.Context, tenantID, taskID int64, reason, leaseToken string) (JudgeTask, error) {
	row, err := s.q.FailJudgeTask(ctx, sqlcgen.FailJudgeTaskParams{TenantID: tenantID, ID: taskID, LastError: pgtypex.Text(reason), LeaseToken: leaseToken})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// CompleteManualJudgeTask 由人工评分路径在无 worker 租约时完成任务。
func (s *txStore) CompleteManualJudgeTask(ctx context.Context, tenantID, taskID int64) (JudgeTask, error) {
	row, err := s.q.CompleteManualJudgeTask(ctx, sqlcgen.CompleteManualJudgeTaskParams{TenantID: tenantID, ID: taskID})
	if err != nil {
		return JudgeTask{}, err
	}
	return s.loadTask(ctx, sqlcgen.GetJudgeTaskRow(row))
}

// AppendJudgeResult 保存下一版本判题结果。
func (s *txStore) AppendJudgeResult(ctx context.Context, result JudgeResult) (JudgeResult, error) {
	raw, err := jsonx.AnyBytes(result.Details, apperr.ErrJudgeTaskPersistFailed)
	if err != nil {
		return JudgeResult{}, err
	}
	replayRaw, err := jsonx.AnyBytes(result.Replay, apperr.ErrJudgeTaskPersistFailed)
	if err != nil {
		return JudgeResult{}, err
	}
	judgeSandboxID := pgtypex.Int8When(0, false)
	if result.JudgeSandboxRef != "" {
		id, err := parseJudgeSandboxRef(result.JudgeSandboxRef)
		if err != nil {
			return JudgeResult{}, apperr.ErrJudgeTaskPersistFailed.WithCause(err)
		}
		judgeSandboxID = pgtypex.Int8(id)
	}
	row, err := s.q.AppendJudgeResult(ctx, sqlcgen.AppendJudgeResultParams{
		TaskID:         result.TaskID,
		TenantID:       result.TenantID,
		Passed:         result.Passed,
		Score:          result.Score,
		MaxScore:       result.MaxScore,
		Details:        raw,
		ReplayTrace:    replayRaw,
		JudgeSandboxID: judgeSandboxID,
		IsRejudge:      result.IsRejudge,
	})
	if err != nil {
		return JudgeResult{}, err
	}
	details, err := decodeDetails(row.Details)
	if err != nil {
		return JudgeResult{}, err
	}
	replay, err := decodeReplayTrace(row.ReplayTrace)
	if err != nil {
		return JudgeResult{}, err
	}
	return JudgeResult{TaskID: row.TaskID, TenantID: row.TenantID, Version: row.Version, Passed: row.Passed, Score: row.Score, MaxScore: row.MaxScore, Details: details, Replay: replay, JudgeSandboxRef: judgeSandboxRef(pgtypex.Int8Value(row.JudgeSandboxID)), JudgedAt: timex.FromTimestamptz(row.JudgedAt), IsRejudge: row.IsRejudge}, nil
}

func parseJudgeSandboxRef(ref string) (int64, error) {
	const prefix = "sandbox:"
	if !strings.HasPrefix(ref, prefix) {
		return 0, fmt.Errorf("判题沙箱引用格式无效")
	}
	return parseSandboxRef(strings.TrimPrefix(ref, prefix))
}

// CreateOutbox 写入终态事件 outbox。
func (s *txStore) CreateOutbox(ctx context.Context, id int64, tenantID, taskID int64, subject string, payload any) (JudgeEventOutbox, error) {
	raw, err := jsonx.AnyBytes(payload, apperr.ErrJudgeEventPublishFailed)
	if err != nil {
		return JudgeEventOutbox{}, err
	}
	if err := validateJudgeOutboxPayload(payload, tenantID, subject); err != nil {
		return JudgeEventOutbox{}, err
	}
	subjectCode, err := judgeEventSubjectCode(subject)
	if err != nil {
		return JudgeEventOutbox{}, apperr.ErrJudgeEventPublishFailed.WithCause(err)
	}
	row, err := s.q.CreateJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxParams{ID: id, TenantID: tenantID, TaskID: taskID, Subject: subjectCode, Payload: raw})
	if err != nil {
		return JudgeEventOutbox{}, err
	}
	return outboxFromRow(row)
}

// validateJudgeOutboxPayload 校验跨模块事件的定位字段,与 contracts 中的 JSON 数字 ID 契约保持一致。
func validateJudgeOutboxPayload(payload any, tenantID int64, subject string) error {
	var eventTenantID int64
	var traceID, eventSubject string
	switch event := payload.(type) {
	case contracts.JudgeCompletedEvent:
		eventSubject = contracts.SubjectJudgeCompleted
		eventTenantID = event.TenantID
		traceID = event.TraceID
	case contracts.JudgeFailedEvent:
		eventSubject = contracts.SubjectJudgeFailed
		eventTenantID = event.TenantID
		traceID = event.TraceID
	default:
		return apperr.ErrJudgeEventPublishFailed.WithCause(fmt.Errorf("判题终态事件类型不受支持: %T", payload))
	}
	if eventTenantID != tenantID || strings.TrimSpace(traceID) == "" || eventSubject != subject {
		return apperr.ErrJudgeEventPublishFailed.WithCause(fmt.Errorf("判题终态事件的租户、追踪号或主题不匹配"))
	}
	return nil
}

// ClaimPendingOutbox 原子领取待发布事件并写入租约。
func (s *txStore) ClaimPendingOutbox(ctx context.Context, limit, maxAttempts int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]JudgeEventOutbox, error) {
	rows, err := s.q.ClaimPendingJudgeOutbox(ctx, sqlcgen.ClaimPendingJudgeOutboxParams{PageLimit: limit, MaxAttempts: maxAttempts, StaleBefore: timex.RequiredTimestamptz(staleBefore), LeaseUntil: timex.RequiredTimestamptz(leaseUntil), LeaseToken: leaseToken})
	if err != nil {
		return nil, err
	}
	out := make([]JudgeEventOutbox, 0, len(rows))
	for _, row := range rows {
		item, err := outboxFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ExhaustExpiredEventOutbox 将耗尽发布次数的过期事件置为失败终态。
func (s *txStore) ExhaustExpiredEventOutbox(ctx context.Context, maxAttempts int32, staleBefore time.Time) (int64, error) {
	return s.q.ExhaustExpiredJudgeEventOutbox(ctx, sqlcgen.ExhaustExpiredJudgeEventOutboxParams{MaxAttempts: maxAttempts, StaleBefore: timex.RequiredTimestamptz(staleBefore)})
}

// MarkOutboxPublished 标记 outbox 发布成功。
func (s *txStore) MarkOutboxPublished(ctx context.Context, tenantID, id int64, leaseToken string) (JudgeEventOutbox, error) {
	row, err := s.q.MarkJudgeOutboxPublished(ctx, sqlcgen.MarkJudgeOutboxPublishedParams{TenantID: tenantID, ID: id, LeaseToken: leaseToken})
	if err != nil {
		return JudgeEventOutbox{}, err
	}
	return outboxFromRow(row)
}

// MarkOutboxFailed 标记 outbox 发布失败。
func (s *txStore) MarkOutboxFailed(ctx context.Context, tenantID, id int64, reason, leaseToken string) (JudgeEventOutbox, error) {
	row, err := s.q.MarkJudgeOutboxFailed(ctx, sqlcgen.MarkJudgeOutboxFailedParams{TenantID: tenantID, ID: id, LastError: pgtypex.Text(reason), LeaseToken: leaseToken})
	if err != nil {
		return JudgeEventOutbox{}, err
	}
	return outboxFromRow(row)
}

// FindExactFingerprints 查询完全相同提交。
func (s *txStore) FindExactFingerprints(ctx context.Context, tenantID int64, problemRef, codeHash string) ([]SubmissionFingerprint, error) {
	digest, err := pkgcrypto.DecodeSHA256Hex(codeHash)
	if err != nil {
		return nil, apperr.ErrFingerprintRequestInvalid.WithCause(err)
	}
	rows, err := s.q.FindExactFingerprints(ctx, sqlcgen.FindExactFingerprintsParams{TenantID: tenantID, ProblemRef: problemRef, CodeHash: digest})
	if err != nil {
		return nil, err
	}
	return fingerprintsFromRows(rows)
}

func optionalSHA256Digest(value string) ([]byte, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	return pkgcrypto.DecodeSHA256Hex(value)
}

// ListFingerprintsForProblem 仅查询已授权来源集合中的同题指纹。
func (s *txStore) ListFingerprintsForProblem(ctx context.Context, tenantID int64, problemRef, excludeSourceRef string, sourceRefs []string) ([]SubmissionFingerprint, error) {
	rows, err := s.q.ListFingerprintsForProblem(ctx, sqlcgen.ListFingerprintsForProblemParams{TenantID: tenantID, ProblemRef: problemRef, Column3: excludeSourceRef, SourceRefs: sourceRefs})
	if err != nil {
		return nil, err
	}
	features := make([]sqlcgen.FindExactFingerprintsRow, 0, len(rows))
	for _, row := range rows {
		features = append(features, sqlcgen.FindExactFingerprintsRow(row))
	}
	return fingerprintsFromRows(features)
}
