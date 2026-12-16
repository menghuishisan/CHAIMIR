// sandbox repo 文件定义 M2 持久化接口和数据库事务边界,是 service 访问数据库的唯一入口。
package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/sandbox/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/storeerr"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/jsonvalue"

	"github.com/jackc/pgx/v5"
)

// PlatformCatalogStore 提供组合编译和快照登记共用的平台事务。
type PlatformCatalogStore interface {
	PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error
}

// Store 定义 service 所需的 sandbox 持久化能力,不暴露 sqlc 行类型。
type Store interface {
	PlatformCatalogStore
	CompositionReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	PlatformCompositionReadTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	AuthorizationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error
	BindCreationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的 sandbox 数据访问能力。
type TxStore interface {
	LockCompositionCatalog(context.Context, contracts.SandboxCompositionSnapshot) error
	ReadAlertMetrics(context.Context, contracts.AlertMetricQuery) (map[string]float64, error)
	GetRuntimeByCode(ctx context.Context, code string) (Runtime, error)
	GetRuntimeByID(ctx context.Context, id int64) (Runtime, error)
	GetRuntimeByIDForUpdate(ctx context.Context, id int64) (Runtime, error)
	ListRuntimes(ctx context.Context) ([]Runtime, error)
	CountAvailableRuntimeImages(ctx context.Context) (map[int64]int64, error)
	GetOrCreateRuntimeForUpdate(ctx context.Context, id int64, req RuntimeRequest, spec AdapterSpec) (Runtime, error)
	UpdateRuntime(ctx context.Context, id int64, req RuntimeRequest, spec AdapterSpec) (Runtime, error)
	GetRuntimeVerification(ctx context.Context, runtimeID, imageID int64, executionDigest string) (RuntimeVerification, error)
	ListRuntimeSelftestCandidates(context.Context) ([]RuntimeVerification, error)
	StartRuntimeSelftest(ctx context.Context, proof RuntimeVerification, detail []byte) (RuntimeVerification, error)
	FinishRuntimeSelftest(ctx context.Context, proof RuntimeVerification, attemptID string, status int16, detail []byte) (RuntimeVerification, error)
	GetRuntimeImageByID(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error)
	GetRuntimeImageByIDForUpdate(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error)
	GetRuntimeImageByVersionForShare(ctx context.Context, runtimeID int64, version string) (RuntimeImage, error)
	ListRuntimeImages(ctx context.Context, runtimeID int64) ([]RuntimeImage, error)
	CreateRuntimeImage(ctx context.Context, id, runtimeID int64, req RuntimeImageRequest) (RuntimeImage, error)
	GetCompositionSnapshot(ctx context.Context, compositionDigest string) ([]byte, error)
	ListCompositionSnapshots(ctx context.Context, compositionDigests []string) (map[string][]byte, error)
	RegisterCompositionSnapshot(ctx context.Context, compositionDigest string, snapshot []byte) error
	GetCompositionPrepullForUpdate(ctx context.Context, targetKey, compositionDigest string) (CompositionPrepull, error)
	CompositionPrepullReady(ctx context.Context, compositionDigest, targetKey string) (bool, error)
	StartCompositionPrepull(ctx context.Context, targetKey, compositionDigest, attemptID string, detail []byte, staleBefore time.Time) (CompositionPrepull, error)
	UpdateCompositionPrepull(ctx context.Context, targetKey, compositionDigest, attemptID string, status int16, desiredNodes, readyNodes int32, detail []byte) (CompositionPrepull, error)
	DisableRuntimeImage(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error)
	GetToolByCode(ctx context.Context, code string) (Tool, error)
	ListTools(ctx context.Context) ([]Tool, error)
	ListCatalogRuntimes(ctx context.Context) ([]CatalogRuntime, error)
	ListCatalogTools(ctx context.Context) ([]CatalogTool, error)
	GetOrCreateToolForUpdate(ctx context.Context, id int64, req ToolRequest, spec ToolResourceSpec) (Tool, error)
	UpdateTool(ctx context.Context, id int64, req ToolRequest, spec ToolResourceSpec) (Tool, error)
	EnsureTenantQuota(ctx context.Context, quota TenantQuota) error
	GetTenantQuotaForUpdate(ctx context.Context, tenantID int64) (TenantQuota, error)
	UpsertTenantQuota(ctx context.Context, quota TenantQuota) (TenantQuota, error)
	CountActiveSandboxes(ctx context.Context, tenantID int64) (int64, error)
	CreateSandbox(ctx context.Context, input CreateSandboxInput) (Sandbox, error)
	GetSandboxLifecycle(ctx context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error)
	LockSandboxLifecycle(ctx context.Context, tenantID, sandboxID int64, sourceRef, scopeRef string) (contracts.SandboxLifecycle, error)
	GetSandbox(ctx context.Context, tenantID, sandboxID int64) (Sandbox, error)
	GetSandboxForUpdate(ctx context.Context, tenantID, sandboxID int64) (Sandbox, error)
	LockSandboxChain(ctx context.Context, tenantID, sandboxID int64) error
	GetActiveSandboxLifecycle(ctx context.Context, tenantID int64, sourceRef string) (contracts.SandboxLifecycle, error)
	GetSavedWorkspaceKey(ctx context.Context, tenantID int64, sourceRef, componentID string) (string, error)
	ListSandboxesByScopeRef(ctx context.Context, tenantID int64, scopeRef string) ([]Sandbox, error)
	ListImageRevocationCandidates(ctx context.Context, admittedImageURLs []string, afterID int64, limit int32) ([]Sandbox, error)
	ListRecycleCandidates(ctx context.Context, readyDeadline time.Time, limit int32) ([]Sandbox, error)
	ListPendingSandboxStarts(ctx context.Context, deadline time.Time, limit int32) ([]Sandbox, error)
	ClaimSandboxResources(ctx context.Context, tenantID, sandboxID int64, expectedStatus int16, leaseDuration time.Duration) (Sandbox, bool, error)
	ClaimSandboxRecycle(ctx context.Context, tenantID, sandboxID int64, expectedStatus int16, leaseDuration time.Duration, imageRevoked bool) (Sandbox, bool, error)
	ClaimExpiredSandboxSnapshotCleanup(ctx context.Context, tenantID, sandboxID int64, leaseDuration time.Duration) (Sandbox, bool, error)
	RenewSandboxResourceLease(ctx context.Context, tenantID, sandboxID int64, leaseToken string, leaseDuration time.Duration) (bool, error)
	ReleaseSandboxResourceLease(ctx context.Context, tenantID, sandboxID int64, leaseToken string) (bool, error)
	CompleteSandboxRecycle(ctx context.Context, tenantID, sandboxID int64, leaseToken string) (bool, error)
	CompleteExpiredSandboxSnapshotCleanup(ctx context.Context, tenantID, sandboxID int64, leaseToken string) (bool, error)
	StartRetainedSandbox(ctx context.Context, tenantID, sandboxID int64) (bool, error)
	QueueSandboxRecycle(ctx context.Context, tenantID, sandboxID int64, expectedStatus int16) (bool, error)
	MarkIdleSandboxes(ctx context.Context) error
	ListSnapshotCleanupCandidates(ctx context.Context, limit int32) ([]Sandbox, error)
	UpdateSandboxPhaseStatus(ctx context.Context, tenantID, sandboxID int64, phase, status int16) (Sandbox, error)
	MarkSandboxActive(ctx context.Context, sb Sandbox, accountID, expectedRevision int64) (int64, error)
	UpdateSandboxCode(ctx context.Context, tenantID, sandboxID int64, key, hash string) error
	UpdateSandboxAuthorizedAccounts(ctx context.Context, tenantID, sandboxID int64, accountIDs []int64) (Sandbox, error)
	RevokeSandboxSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) ([]int64, error)
	UpdateSandboxSnapshot(ctx context.Context, tenantID, sandboxID int64, leaseToken, ref string, domains []string, createdAt, expireAt time.Time) (Sandbox, error)
	CreateSandboxLifecycleOutbox(context.Context, int64, Sandbox, string, string, string, time.Time) (SandboxLifecycleOutbox, error)
	GetSandboxImageRevocationOutbox(context.Context, int64, int64) (SandboxLifecycleOutbox, error)
	ClaimSandboxLifecycleOutboxByID(context.Context, int64, int64, int32, time.Time, time.Time) (SandboxLifecycleOutbox, bool, error)
	ClaimPendingSandboxLifecycleOutbox(context.Context, int32, int32, time.Time, time.Time) ([]SandboxLifecycleOutbox, error)
	MarkSandboxLifecycleOutboxPublished(context.Context, int64, int64, string) (SandboxLifecycleOutbox, error)
	MarkSandboxLifecycleOutboxFailed(context.Context, int64, int64, string, string) (SandboxLifecycleOutbox, error)
	StatsByTenant(ctx context.Context, tenantID int64) (TenantQuota, int64, error)
}

// CreateSandboxInput 描述 repo 创建沙箱记录时需要的完整字段。
type CreateSandboxInput struct {
	ID                int64
	TenantID          int64
	SourceRef         string
	ScopeRef          string
	CompositionDigest string
	AccessProfile     string
	OwnerAccountID    int64
	SharedAccountIDs  []int64
	Phase             int16
	Status            int16
	SnapshotEnabled   bool
	CodeStorageKey    string
	CodeHash          string
	InitCodeRef       string
	InitScriptRef     string
	SnapshotRef       string
	SnapshotDomains   []string
	SnapshotCreatedAt time.Time
	SnapshotExpireAt  time.Time
	KeepAliveUntil    time.Time
	ExpireAt          time.Time
}

type store struct {
	database *db.DB
}

type txStore struct {
	q *sqlcgen.Queries
}

// NewStore 创建 sandbox 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB) Store {
	return &store{database: database}
}

func (s *store) CompositionReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	return s.database.WithTenantReadTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

func (s *store) PlatformCompositionReadTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return s.database.WithAppReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// JoinTenantTx 只借用调用方同数据库、同租户事务，锁与写入随该事务提交。
func (s *store) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
	if err == nil && !joined {
		return fmt.Errorf("沙箱操作缺少同租户事务")
	}
	return err
}

// PlatformTx 在应用连接中访问运行时、镜像和工具等平台级表。
func (s *store) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("sandbox store 未初始化")
	}
	return s.database.WithPlatformTx(ctx, "sandbox", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// TenantTx 在注入 RLS 租户变量后访问租户内沙箱表。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("sandbox store 未初始化")
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// AuthorizationTx 只为共享授权写入借用调用方事务，连接撤权延后到持有者成功提交。
func (s *store) AuthorizationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("sandbox store 未初始化")
	}
	return s.database.WithTenantMutationTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	}, notify)
}

func (s *store) BindCreationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("sandbox store 未初始化")
	}
	joined, err := s.database.JoinTenantMutationTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	}, notify)
	if err == nil && !joined {
		return fmt.Errorf("绑定沙箱需要调用方的同租户事务")
	}
	return err
}

// PrivilegedTx 用于后台回收扫描本模块租户表候选,不得作为普通业务路径使用。
func (s *store) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("sandbox store 未初始化")
	}
	return s.database.WithPrivilegedModuleTx(ctx, "sandbox", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// GetRuntimeByCode 查询运行时定义。
func (s *txStore) GetRuntimeByCode(ctx context.Context, code string) (Runtime, error) {
	row, err := s.q.GetRuntimeByCode(ctx, code)
	if err != nil {
		return Runtime{}, err
	}
	return runtimeFromRow(row)
}

// GetRuntimeByID 按主键查询运行时定义。
func (s *txStore) GetRuntimeByID(ctx context.Context, id int64) (Runtime, error) {
	row, err := s.q.GetRuntimeByID(ctx, id)
	if err != nil {
		return Runtime{}, err
	}
	return runtimeFromRow(row)
}

// GetRuntimeByIDForUpdate 锁定运行时定义,供同一事务精确比较执行契约并更新。
func (s *txStore) GetRuntimeByIDForUpdate(ctx context.Context, id int64) (Runtime, error) {
	if _, err := s.q.GetRuntimeByIDForUpdate(ctx, id); err != nil {
		return Runtime{}, err
	}
	return s.GetRuntimeByID(ctx, id)
}

// CountAvailableRuntimeImages 按运行时统计可用镜像版本数;没有可用镜像的运行时不在结果里。
func (s *txStore) CountAvailableRuntimeImages(ctx context.Context) (map[int64]int64, error) {
	rows, err := s.q.CountAvailableRuntimeImagesByRuntime(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(rows))
	for _, row := range rows {
		out[row.RuntimeID] = row.Count
	}
	return out, nil
}

// ListRuntimes 查询运行时列表。
func (s *txStore) ListRuntimes(ctx context.Context) ([]Runtime, error) {
	rows, err := s.q.ListRuntimes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Runtime, 0, len(rows))
	for _, row := range rows {
		item, err := runtimeFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// GetOrCreateRuntimeForUpdate 以唯一约束等待并发登记后，锁行读取最新状态。
func (s *txStore) GetOrCreateRuntimeForUpdate(ctx context.Context, id int64, req RuntimeRequest, spec AdapterSpec) (Runtime, error) {
	rawSpec, err := jsonBytes(spec)
	if err != nil {
		return Runtime{}, err
	}
	digest, err := RuntimeExecutionDigest(req.Eco, req.AdapterLevel, spec, req.CapabilityImpl, req.PluginRef)
	if err != nil {
		return Runtime{}, err
	}
	if err := s.q.EnsureRuntime(ctx, sqlcgen.EnsureRuntimeParams{
		ID: id, Code: req.Code, Name: req.Name, Eco: req.Eco, AdapterLevel: req.AdapterLevel,
		AdapterSpec: rawSpec, CapabilityImpl: pgtypex.Text(req.CapabilityImpl), PluginRef: pgtypex.Text(req.PluginRef),
		Column9: digest, Status: runtimeCatalogStatus(req.Status),
	}); err != nil {
		return Runtime{}, err
	}
	lockedID, err := s.q.GetRuntimeByCodeForUpdate(ctx, req.Code)
	if err != nil {
		return Runtime{}, err
	}
	return s.GetRuntimeByID(ctx, lockedID)
}

func runtimeCatalogStatus(status int16) int16 {
	if status == RuntimeStatusDisabled {
		return RuntimeStatusDisabled
	}
	return RuntimeStatusAvailable
}

func (s *txStore) UpdateRuntime(ctx context.Context, id int64, req RuntimeRequest, spec AdapterSpec) (Runtime, error) {
	rawSpec, err := jsonBytes(spec)
	if err != nil {
		return Runtime{}, err
	}
	digest, err := RuntimeExecutionDigest(req.Eco, req.AdapterLevel, spec, req.CapabilityImpl, req.PluginRef)
	if err != nil {
		return Runtime{}, err
	}
	if err := s.q.UpdateRuntime(ctx, sqlcgen.UpdateRuntimeParams{
		ID: id, Name: req.Name, Eco: req.Eco, AdapterLevel: req.AdapterLevel, AdapterSpec: rawSpec,
		CapabilityImpl: pgtypex.Text(req.CapabilityImpl), PluginRef: pgtypex.Text(req.PluginRef),
		Column8: digest, Status: runtimeCatalogStatus(req.Status),
	}); err != nil {
		return Runtime{}, err
	}
	if err := s.ensureRuntimeVerifications(ctx, id); err != nil {
		return Runtime{}, err
	}
	return s.GetRuntimeByID(ctx, id)
}

func (s *txStore) ensureRuntimeVerifications(ctx context.Context, runtimeID int64) error {
	return s.q.EnsureRuntimeVerifications(ctx, sqlcgen.EnsureRuntimeVerificationsParams{
		ID: runtimeID, SelftestDetail: []byte(`{"result":"queued"}`),
	})
}

func (s *txStore) GetRuntimeVerification(ctx context.Context, runtimeID, imageID int64, executionDigest string) (RuntimeVerification, error) {
	row, err := s.q.GetRuntimeVerification(ctx, sqlcgen.GetRuntimeVerificationParams{
		RuntimeID: runtimeID, ImageID: imageID, Column3: executionDigest,
	})
	if err != nil {
		return RuntimeVerification{}, err
	}
	return runtimeVerificationFromRow(row.RuntimeID, row.ImageID, row.ExecutionDigest, row.SelftestStatus, row.SelftestDetail), nil
}

func (s *txStore) ListRuntimeSelftestCandidates(ctx context.Context) ([]RuntimeVerification, error) {
	rows, err := s.q.ListRuntimeSelftestCandidates(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RuntimeVerification, 0, len(rows))
	for _, row := range rows {
		out = append(out, runtimeVerificationFromRow(row.RuntimeID, row.ImageID, row.ExecutionDigest, row.SelftestStatus, row.SelftestDetail))
	}
	return out, nil
}

func (s *txStore) StartRuntimeSelftest(ctx context.Context, proof RuntimeVerification, detail []byte) (RuntimeVerification, error) {
	row, err := s.q.StartRuntimeSelftest(ctx, sqlcgen.StartRuntimeSelftestParams{
		RuntimeID: proof.RuntimeID, ImageID: proof.ImageID, Column3: proof.ExecutionDigest, SelftestDetail: detail,
	})
	if err != nil {
		return RuntimeVerification{}, err
	}
	return runtimeVerificationFromRow(row.RuntimeID, row.ImageID, row.ExecutionDigest, row.SelftestStatus, row.SelftestDetail), nil
}

func (s *txStore) FinishRuntimeSelftest(ctx context.Context, proof RuntimeVerification, attemptID string, status int16, detail []byte) (RuntimeVerification, error) {
	row, err := s.q.FinishRuntimeSelftest(ctx, sqlcgen.FinishRuntimeSelftestParams{
		RuntimeID: proof.RuntimeID, ImageID: proof.ImageID, Column3: proof.ExecutionDigest,
		SelftestStatus: status, SelftestDetail: detail, AttemptID: attemptID,
	})
	if err != nil {
		return RuntimeVerification{}, err
	}
	return runtimeVerificationFromRow(row.RuntimeID, row.ImageID, row.ExecutionDigest, row.SelftestStatus, row.SelftestDetail), nil
}

// GetRuntimeImageByID 查询指定镜像。
func (s *txStore) GetRuntimeImageByID(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	row, err := s.q.GetRuntimeImageByID(ctx, sqlcgen.GetRuntimeImageByIDParams{ID: imageID, RuntimeID: runtimeID})
	if err != nil {
		return RuntimeImage{}, err
	}
	return runtimeImageFromRow(row), nil
}

// GetRuntimeImageByIDForUpdate 锁定镜像准入记录，与引用它的组合证明撤销保持一致。
func (s *txStore) GetRuntimeImageByIDForUpdate(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	if _, err := s.q.GetRuntimeImageByIDForUpdate(ctx, sqlcgen.GetRuntimeImageByIDForUpdateParams{ID: imageID, RuntimeID: runtimeID}); err != nil {
		return RuntimeImage{}, err
	}
	return s.GetRuntimeImageByID(ctx, runtimeID, imageID)
}

// GetRuntimeImageByVersionForShare 锁定新组合选中的镜像版本，与目录下架串行化。
func (s *txStore) GetRuntimeImageByVersionForShare(ctx context.Context, runtimeID int64, version string) (RuntimeImage, error) {
	imageID, err := s.q.GetRuntimeImageByVersionForShare(ctx, sqlcgen.GetRuntimeImageByVersionForShareParams{RuntimeID: runtimeID, Version: version})
	if err != nil {
		return RuntimeImage{}, err
	}
	return s.GetRuntimeImageByID(ctx, runtimeID, imageID)
}

// ListRuntimeImages 查询运行时镜像列表。
func (s *txStore) ListRuntimeImages(ctx context.Context, runtimeID int64) ([]RuntimeImage, error) {
	rows, err := s.q.ListRuntimeImages(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	out := make([]RuntimeImage, 0, len(rows))
	for _, row := range rows {
		out = append(out, runtimeImageFromRow(row))
	}
	return out, nil
}

// CreateRuntimeImage 新增运行时镜像版本。
func (s *txStore) CreateRuntimeImage(ctx context.Context, id, runtimeID int64, req RuntimeImageRequest) (RuntimeImage, error) {
	if _, err := s.q.CreateRuntimeImage(ctx, sqlcgen.CreateRuntimeImageParams{
		ID: id, RuntimeID: runtimeID, ImageUrl: req.ImageURL, Version: req.Version,
	}); err != nil {
		if db.IsUniqueViolation(err) {
			return RuntimeImage{}, apperr.ErrSandboxImageConflict.WithCause(err)
		}
		return RuntimeImage{}, err
	}
	if err := s.ensureRuntimeVerifications(ctx, runtimeID); err != nil {
		return RuntimeImage{}, err
	}
	return s.GetRuntimeImageByID(ctx, runtimeID, id)
}

// GetCompositionSnapshot 按摘要读取冻结的组合快照。
func (s *txStore) GetCompositionSnapshot(ctx context.Context, compositionDigest string) ([]byte, error) {
	row, err := s.q.GetCompositionSnapshot(ctx, compositionDigest)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), row...), nil
}

func (s *txStore) ListCompositionSnapshots(ctx context.Context, compositionDigests []string) (map[string][]byte, error) {
	rows, err := s.q.ListCompositionSnapshots(ctx, compositionDigests)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(rows))
	for _, row := range rows {
		out[row.CompositionDigest] = row.Snapshot
	}
	return out, nil
}

// RegisterCompositionSnapshot 登记编译后的组合快照,供预拉取和启动阶段复用同一事实来源。
func (s *txStore) RegisterCompositionSnapshot(ctx context.Context, compositionDigest string, snapshot []byte) error {
	return s.q.RegisterCompositionSnapshot(ctx, sqlcgen.RegisterCompositionSnapshotParams{
		CompositionDigest: compositionDigest,
		Snapshot:          snapshot,
	})
}

// GetCompositionPrepullForUpdate 锁定某个组合摘要的预拉取证明。
func (s *txStore) GetCompositionPrepullForUpdate(ctx context.Context, targetKey, compositionDigest string) (CompositionPrepull, error) {
	row, err := s.q.GetCompositionPrepullForUpdate(ctx, sqlcgen.GetCompositionPrepullForUpdateParams{Column1: targetKey, CompositionDigest: compositionDigest})
	if err != nil {
		return CompositionPrepull{}, err
	}
	return compositionPrepullFromValues(row.TargetKey, row.CompositionDigest, row.Status, row.AttemptID, row.ImageClosure, row.DesiredNodes, row.ReadyNodes, row.Detail, row.StartedAt)
}

func (s *txStore) CompositionPrepullReady(ctx context.Context, compositionDigest, targetKey string) (bool, error) {
	return s.q.CompositionPrepullReady(ctx, sqlcgen.CompositionPrepullReadyParams{CompositionDigest: compositionDigest, Column2: targetKey})
}

// StartCompositionPrepull 把已核对的组合闭包标记为进行中。
func (s *txStore) StartCompositionPrepull(ctx context.Context, targetKey, compositionDigest, attemptID string, detail []byte, staleBefore time.Time) (CompositionPrepull, error) {
	row, err := s.q.StartCompositionPrepull(ctx, sqlcgen.StartCompositionPrepullParams{
		Column1: targetKey, CompositionDigest: compositionDigest,
		AttemptID: attemptID, Detail: detail, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore),
	})
	if err != nil {
		return CompositionPrepull{}, err
	}
	return compositionPrepullFromValues(row.TargetKey, row.CompositionDigest, row.Status, row.AttemptID, row.ImageClosure, row.DesiredNodes, row.ReadyNodes, row.Detail, row.StartedAt)
}

// UpdateCompositionPrepull 仅允许当前进行中的同次尝试写回进度或终态。
func (s *txStore) UpdateCompositionPrepull(ctx context.Context, targetKey, compositionDigest, attemptID string, status int16, desiredNodes, readyNodes int32, detail []byte) (CompositionPrepull, error) {
	row, err := s.q.UpdateCompositionPrepull(ctx, sqlcgen.UpdateCompositionPrepullParams{
		TargetKey: targetKey, CompositionDigest: compositionDigest, AttemptID: attemptID,
		Status: status, DesiredNodes: desiredNodes, ReadyNodes: readyNodes, Detail: detail,
	})
	if err != nil {
		return CompositionPrepull{}, err
	}
	return compositionPrepullFromValues(row.TargetKey, row.CompositionDigest, row.Status, row.AttemptID, row.ImageClosure, row.DesiredNodes, row.ReadyNodes, row.Detail, row.StartedAt)
}

// DisableRuntimeImage 下架目录版本，保留冻结组合及其证明。
func (s *txStore) DisableRuntimeImage(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	if err := s.q.DisableRuntimeImage(ctx, sqlcgen.DisableRuntimeImageParams{ID: imageID, RuntimeID: runtimeID}); err != nil {
		return RuntimeImage{}, err
	}
	return s.GetRuntimeImageByID(ctx, runtimeID, imageID)
}

// GetToolByCode 查询工具定义。
func (s *txStore) GetToolByCode(ctx context.Context, code string) (Tool, error) {
	row, err := s.q.GetToolByCode(ctx, code)
	if err != nil {
		return Tool{}, err
	}
	return toolFromValues(row.ID, row.Code, row.Name, row.Category, row.Kind, row.EcoTags, row.ResourceSpec, row.Status)
}

// ListTools 查询工具列表。
func (s *txStore) ListTools(ctx context.Context) ([]Tool, error) {
	rows, err := s.q.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Tool, 0, len(rows))
	for _, row := range rows {
		item, err := toolFromValues(row.ID, row.Code, row.Name, row.Category, row.Kind, row.EcoTags, row.ResourceSpec, row.Status)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ListCatalogRuntimes 查询编排目录里的可用运行时,并把平铺的镜像行按运行时合并。
// SQL 已按 runtime_code 排序,故顺序扫描即可分组,不需要额外 map。
func (s *txStore) ListCatalogRuntimes(ctx context.Context) ([]CatalogRuntime, error) {
	rows, err := s.q.ListCatalogRuntimes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]CatalogRuntime, 0, len(rows))
	for _, row := range rows {
		if len(out) == 0 || out[len(out)-1].Code != row.RuntimeCode {
			var adapter AdapterSpec
			if len(row.AdapterSpec) > 0 {
				if err := jsonvalue.DecodeKnownFields(row.AdapterSpec, &adapter); err != nil {
					return nil, err
				}
			}
			out = append(out, CatalogRuntime{Code: row.RuntimeCode, Name: row.RuntimeName, Eco: row.Eco, AdapterLevel: row.AdapterLevel, CapabilityImpl: row.CapabilityImpl.String, PluginRef: row.PluginRef.String, AdapterSpec: adapter})
		}
		current := &out[len(out)-1]
		current.Images = append(current.Images, RuntimeImage{Version: row.ImageVersion, ImageURL: row.ImageUrl})
	}
	return out, nil
}

// ListCatalogTools 查询编排目录里的可用工具。
func (s *txStore) ListCatalogTools(ctx context.Context) ([]CatalogTool, error) {
	rows, err := s.q.ListCatalogTools(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]CatalogTool, 0, len(rows))
	for _, row := range rows {
		resourceSpec, err := toolResourceSpecFromJSON(row.ResourceSpec)
		if err != nil {
			return nil, err
		}
		out = append(out, CatalogTool{
			Category: row.Category, Code: row.Code, Name: row.Name, Kind: row.Kind,
			EcoTags: row.EcoTags, ResourceSpec: resourceSpec, Capabilities: resourceSpec.Capabilities,
		})
	}
	return out, nil
}

// GetOrCreateToolForUpdate 等待并发登记后锁行，确保变更比较使用最新声明。
func (s *txStore) GetOrCreateToolForUpdate(ctx context.Context, id int64, req ToolRequest, spec ToolResourceSpec) (Tool, error) {
	rawSpec, err := jsonBytes(spec)
	if err != nil {
		return Tool{}, err
	}
	if err := s.q.EnsureTool(ctx, sqlcgen.EnsureToolParams{
		ID: id, Code: req.Code, Name: req.Name, Kind: req.Kind, EcoTags: req.EcoTags, ResourceSpec: rawSpec, Status: req.Status,
	}); err != nil {
		return Tool{}, err
	}
	row, err := s.q.GetToolByCodeForUpdate(ctx, req.Code)
	if err != nil {
		return Tool{}, err
	}
	return toolFromValues(row.ID, row.Code, row.Name, row.Category, row.Kind, row.EcoTags, row.ResourceSpec, row.Status)
}

// UpdateTool 更新已锁定的工具定义。
func (s *txStore) UpdateTool(ctx context.Context, id int64, req ToolRequest, spec ToolResourceSpec) (Tool, error) {
	rawSpec, err := jsonBytes(spec)
	if err != nil {
		return Tool{}, err
	}
	row, err := s.q.UpdateTool(ctx, sqlcgen.UpdateToolParams{
		ID:           id,
		Name:         req.Name,
		Kind:         req.Kind,
		EcoTags:      req.EcoTags,
		ResourceSpec: rawSpec,
		Status:       req.Status,
	})
	if err != nil {
		return Tool{}, err
	}
	return toolFromValues(row.ID, row.Code, row.Name, row.Category, row.Kind, row.EcoTags, row.ResourceSpec, row.Status)
}

// EnsureTenantQuota 只在缺失时写入默认配额。
func (s *txStore) EnsureTenantQuota(ctx context.Context, quota TenantQuota) error {
	return s.q.EnsureTenantQuota(ctx, sqlcgen.EnsureTenantQuotaParams{
		TenantID:                quota.TenantID,
		MaxConcurrentSandbox:    quota.MaxConcurrentSandbox,
		MaxCpu:                  quota.MaxCPU,
		MaxMemoryMb:             quota.MaxMemoryMB,
		IdleTimeoutMin:          quota.IdleTimeoutMin,
		MaxLifetimeMin:          quota.MaxLifetimeMin,
		MaxKeepaliveMin:         quota.MaxKeepaliveMin,
		MaxSnapshotRetentionMin: quota.MaxSnapshotRetentionMin,
	})
}

// GetTenantQuotaForUpdate 查询租户资源配额并加锁,防止创建并发竞态。
func (s *txStore) GetTenantQuotaForUpdate(ctx context.Context, tenantID int64) (TenantQuota, error) {
	row, err := s.q.GetTenantQuotaForUpdate(ctx, tenantID)
	if err != nil {
		return TenantQuota{}, err
	}
	return quotaFromRow(row), nil
}

// UpsertTenantQuota 新建或更新租户资源配额。
func (s *txStore) UpsertTenantQuota(ctx context.Context, quota TenantQuota) (TenantQuota, error) {
	row, err := s.q.UpsertTenantQuota(ctx, sqlcgen.UpsertTenantQuotaParams{
		TenantID:                quota.TenantID,
		MaxConcurrentSandbox:    quota.MaxConcurrentSandbox,
		MaxCpu:                  quota.MaxCPU,
		MaxMemoryMb:             quota.MaxMemoryMB,
		IdleTimeoutMin:          quota.IdleTimeoutMin,
		MaxLifetimeMin:          quota.MaxLifetimeMin,
		MaxKeepaliveMin:         quota.MaxKeepaliveMin,
		MaxSnapshotRetentionMin: quota.MaxSnapshotRetentionMin,
	})
	if err != nil {
		return TenantQuota{}, err
	}
	return quotaFromRow(row), nil
}

// CountActiveSandboxes 统计租户活跃沙箱数。
func (s *txStore) CountActiveSandboxes(ctx context.Context, tenantID int64) (int64, error) {
	return s.q.CountActiveSandboxes(ctx, tenantID)
}

// CreateSandbox 创建沙箱实例记录。
func (s *txStore) CreateSandbox(ctx context.Context, input CreateSandboxInput) (Sandbox, error) {
	accessProfile, err := sandboxAccessProfileCode(input.AccessProfile)
	if err != nil {
		return Sandbox{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	snapshotDomains, err := jsonBytes(input.SnapshotDomains)
	if err != nil {
		return Sandbox{}, fmt.Errorf("编码沙箱快照域失败: %w", err)
	}
	codeHash, err := optionalSHA256HexBytea(input.CodeHash)
	if err != nil {
		return Sandbox{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	row, err := s.q.CreateSandbox(ctx, sqlcgen.CreateSandboxParams{
		ID:                input.ID,
		TenantID:          input.TenantID,
		SourceRef:         input.SourceRef,
		ScopeRef:          input.ScopeRef,
		CompositionDigest: input.CompositionDigest,
		AccessProfile:     accessProfile,
		OwnerAccountID:    input.OwnerAccountID,
		Phase:             input.Phase,
		Status:            input.Status,
		SnapshotEnabled:   input.SnapshotEnabled,
		CodeStorageKey:    input.CodeStorageKey,
		CodeHash:          codeHash,
		InitCodeRef:       pgtypex.Text(input.InitCodeRef),
		InitScriptRef:     pgtypex.Text(input.InitScriptRef),
		SnapshotRef:       pgtypex.Text(input.SnapshotRef),
		SnapshotDomains:   snapshotDomains,
		SnapshotCreatedAt: pgtypex.Timestamptz(input.SnapshotCreatedAt),
		SnapshotExpireAt:  pgtypex.Timestamptz(input.SnapshotExpireAt),
		KeepAliveUntil:    pgtypex.Timestamptz(input.KeepAliveUntil),
		ExpireAt:          pgtypex.RequiredTimestamptz(input.ExpireAt),
	})
	if db.IsUniqueViolation(err) {
		return Sandbox{}, apperr.ErrConflict.WithCause(err)
	}
	if db.IsForeignKeyViolation(err) {
		return Sandbox{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	if err != nil {
		return Sandbox{}, err
	}
	if err := s.q.InsertSandboxAccessGrants(ctx, sqlcgen.InsertSandboxAccessGrantsParams{
		TenantID: input.TenantID, SandboxID: input.ID, AccountIds: input.SharedAccountIDs,
	}); err != nil {
		if db.IsForeignKeyViolation(err) {
			return Sandbox{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
		}
		return Sandbox{}, err
	}
	return s.loadSandbox(ctx, row)
}

// 复用同一租户查询，轮询无需再加载组合快照和访问授权。
func (s *txStore) GetSandboxLifecycle(ctx context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	row, err := s.q.GetSandbox(ctx, sqlcgen.GetSandboxParams{TenantID: tenantID, ID: sandboxID})
	if storeerr.IsMissing(err) {
		return contracts.SandboxLifecycle{}, apperr.ErrSandboxNotFound.WithCause(err)
	}
	if err != nil {
		return contracts.SandboxLifecycle{}, err
	}
	return sandboxLifecycle(row), nil
}

func (s *txStore) LockSandboxLifecycle(ctx context.Context, tenantID, sandboxID int64, sourceRef, scopeRef string) (contracts.SandboxLifecycle, error) {
	row, err := s.q.GetSandboxForUpdate(ctx, sqlcgen.GetSandboxForUpdateParams{TenantID: tenantID, ID: sandboxID})
	if err != nil {
		return contracts.SandboxLifecycle{}, err
	}
	if row.SourceRef != sourceRef || row.ScopeRef != scopeRef {
		return contracts.SandboxLifecycle{}, apperr.ErrSandboxOwnershipInvalid
	}
	return sandboxLifecycle(row), nil
}

func sandboxLifecycle(row sqlcgen.Sandbox) contracts.SandboxLifecycle {
	return contracts.SandboxLifecycle{SandboxID: row.ID, Phase: row.Phase, Status: row.Status}
}

// GetSandbox 查询单个沙箱。
func (s *txStore) GetSandbox(ctx context.Context, tenantID, sandboxID int64) (Sandbox, error) {
	row, err := s.q.GetSandbox(ctx, sqlcgen.GetSandboxParams{TenantID: tenantID, ID: sandboxID})
	if err != nil {
		return Sandbox{}, err
	}
	return s.loadSandbox(ctx, row)
}

// GetSandboxForUpdate 持有沙箱权威行锁，串行化生命周期、文件写入与归档保存。
func (s *txStore) GetSandboxForUpdate(ctx context.Context, tenantID, sandboxID int64) (Sandbox, error) {
	row, err := s.q.GetSandboxForUpdate(ctx, sqlcgen.GetSandboxForUpdateParams{TenantID: tenantID, ID: sandboxID})
	if err != nil {
		return Sandbox{}, err
	}
	return s.loadSandbox(ctx, row)
}

// LockSandboxChain 在当前事务内持有单沙箱链操作锁,直到真实能力调用完成后事务提交。
func (s *txStore) LockSandboxChain(ctx context.Context, tenantID, sandboxID int64) error {
	return s.q.LockSandboxChain(ctx, sandboxID)
}

func (s *txStore) GetSavedWorkspaceKey(ctx context.Context, tenantID int64, sourceRef, componentID string) (string, error) {
	key, err := s.q.GetSavedWorkspaceKey(ctx, sqlcgen.GetSavedWorkspaceKeyParams{TenantID: tenantID, SourceRef: sourceRef, ComponentID: componentID})
	if storeerr.IsMissing(err) {
		return "", nil
	}
	return key, err
}

func (s *txStore) GetActiveSandboxLifecycle(ctx context.Context, tenantID int64, sourceRef string) (contracts.SandboxLifecycle, error) {
	rows, err := s.q.ListSandboxesBySourceRef(ctx, sqlcgen.ListSandboxesBySourceRefParams{TenantID: tenantID, SourceRef: sourceRef})
	if err != nil {
		return contracts.SandboxLifecycle{}, err
	}
	switch len(rows) {
	case 0:
		return contracts.SandboxLifecycle{}, apperr.ErrSandboxNotFound
	case 1:
		return sandboxLifecycle(rows[0]), nil
	default:
		return contracts.SandboxLifecycle{}, apperr.ErrConflict
	}
}

// ListSandboxesByScopeRef 查询生命周期作用域下仍未销毁的沙箱。
func (s *txStore) ListSandboxesByScopeRef(ctx context.Context, tenantID int64, scopeRef string) ([]Sandbox, error) {
	rows, err := s.q.ListSandboxesByScopeRef(ctx, sqlcgen.ListSandboxesByScopeRefParams{TenantID: tenantID, ScopeRef: scopeRef})
	if err != nil {
		return nil, err
	}
	return s.loadSandboxes(ctx, rows)
}

// ListRecycleCandidates 查询需要回收的沙箱候选。
func (s *txStore) ListImageRevocationCandidates(ctx context.Context, admittedImageURLs []string, afterID int64, limit int32) ([]Sandbox, error) {
	rows, err := s.q.ListImageRevocationCandidates(ctx, sqlcgen.ListImageRevocationCandidatesParams{
		AfterID: afterID, AdmittedImageUrls: admittedImageURLs, PageLimit: limit,
	})
	if err != nil {
		return nil, err
	}
	return s.loadSandboxes(ctx, rows)
}

func (s *txStore) ListRecycleCandidates(ctx context.Context, readyDeadline time.Time, limit int32) ([]Sandbox, error) {
	rows, err := s.q.ListRecycleCandidates(ctx, sqlcgen.ListRecycleCandidatesParams{
		ReadyDeadline: pgtypex.RequiredTimestamptz(readyDeadline), PageLimit: limit,
	})
	if err != nil {
		return nil, err
	}
	return s.loadSandboxes(ctx, rows)
}

func (s *txStore) ListPendingSandboxStarts(ctx context.Context, deadline time.Time, limit int32) ([]Sandbox, error) {
	rows, err := s.q.ListPendingSandboxStarts(ctx, sqlcgen.ListPendingSandboxStartsParams{
		UpdatedAt: pgtypex.RequiredTimestamptz(deadline), Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	return s.loadSandboxes(ctx, rows)
}

// ClaimSandboxRecycle 原子领取候选沙箱并生成唯一租约令牌。
func (s *txStore) ClaimSandboxRecycle(ctx context.Context, tenantID, sandboxID int64, expectedStatus int16, leaseDuration time.Duration, imageRevoked bool) (Sandbox, bool, error) {
	leaseToken := rand.Text()
	row, err := s.q.ClaimSandboxRecycle(ctx, sqlcgen.ClaimSandboxRecycleParams{
		TenantID:       tenantID,
		ID:             sandboxID,
		ExpectedStatus: expectedStatus,
		LeaseToken:     leaseToken,
		LeaseSeconds:   int64(leaseDuration.Seconds()),
		ImageRevoked:   imageRevoked,
	})
	if storeerr.IsMissing(err) {
		return Sandbox{}, false, nil
	}
	if err != nil {
		return Sandbox{}, false, err
	}
	item, err := s.loadSandbox(ctx, row)
	return item, err == nil, err
}

// ClaimExpiredSandboxSnapshotCleanup 原子领取已过期快照的清理任务。
func (s *txStore) ClaimExpiredSandboxSnapshotCleanup(ctx context.Context, tenantID, sandboxID int64, leaseDuration time.Duration) (Sandbox, bool, error) {
	leaseToken := rand.Text()
	row, err := s.q.ClaimExpiredSandboxSnapshotCleanup(ctx, sqlcgen.ClaimExpiredSandboxSnapshotCleanupParams{
		TenantID: tenantID, ID: sandboxID, LeaseToken: leaseToken, LeaseSeconds: int64(leaseDuration.Seconds()),
	})
	if storeerr.IsMissing(err) {
		return Sandbox{}, false, nil
	}
	if err != nil {
		return Sandbox{}, false, err
	}
	item, err := s.loadSandbox(ctx, row)
	return item, err == nil, err
}

// RenewSandboxResourceLease 仅延长仍有效且令牌匹配的资源执行租约。
func (s *txStore) RenewSandboxResourceLease(ctx context.Context, tenantID, sandboxID int64, leaseToken string, leaseDuration time.Duration) (bool, error) {
	rows, err := s.q.RenewSandboxResourceLease(ctx, sqlcgen.RenewSandboxResourceLeaseParams{
		TenantID:     tenantID,
		ID:           sandboxID,
		LeaseToken:   leaseToken,
		LeaseSeconds: int64(leaseDuration.Seconds()),
	})
	return rows > 0, err
}

// ReleaseSandboxResourceLease 通过令牌释放失败任务的租约。
func (s *txStore) ReleaseSandboxResourceLease(ctx context.Context, tenantID, sandboxID int64, leaseToken string) (bool, error) {
	rows, err := s.q.ReleaseSandboxResourceLease(ctx, sqlcgen.ReleaseSandboxResourceLeaseParams{
		TenantID: tenantID, ID: sandboxID, LeaseToken: leaseToken,
	})
	return rows > 0, err
}

// CompleteSandboxRecycle 仅允许当前未过期租约持有者提交回收终态。
func (s *txStore) CompleteSandboxRecycle(ctx context.Context, tenantID, sandboxID int64, leaseToken string) (bool, error) {
	rows, err := s.q.CompleteSandboxRecycle(ctx, sqlcgen.CompleteSandboxRecycleParams{
		TenantID: tenantID, ID: sandboxID, LeaseToken: leaseToken,
	})
	return rows > 0, err
}

// CompleteExpiredSandboxSnapshotCleanup 清空已删除快照的引用并释放当前租约。
func (s *txStore) CompleteExpiredSandboxSnapshotCleanup(ctx context.Context, tenantID, sandboxID int64, leaseToken string) (bool, error) {
	rows, err := s.q.CompleteExpiredSandboxSnapshotCleanup(ctx, sqlcgen.CompleteExpiredSandboxSnapshotCleanupParams{
		TenantID: tenantID, ID: sandboxID, LeaseToken: leaseToken,
	})
	return rows > 0, err
}

// StartRetainedSandbox 原子领取暂停恢复或未过期快照恢复，保留原有初始化阶段。
func (s *txStore) StartRetainedSandbox(ctx context.Context, tenantID, sandboxID int64) (bool, error) {
	rows, err := s.q.StartRetainedSandbox(ctx, sqlcgen.StartRetainedSandboxParams{
		TenantID: tenantID, ID: sandboxID,
	})
	return rows > 0, err
}

// ClaimSandboxResources 与回收共用资源租约，防止跨副本并发创建和删除。
func (s *txStore) ClaimSandboxResources(ctx context.Context, tenantID, sandboxID int64, expectedStatus int16, leaseDuration time.Duration) (Sandbox, bool, error) {
	token := rand.Text()
	row, err := s.q.ClaimSandboxResources(ctx, sqlcgen.ClaimSandboxResourcesParams{
		TenantID: tenantID, ID: sandboxID, LeaseToken: token, LeaseSeconds: int64(leaseDuration.Seconds()), ExpectedStatus: expectedStatus,
	})
	if storeerr.IsMissing(err) {
		return Sandbox{}, false, nil
	}
	if err != nil {
		return Sandbox{}, false, err
	}
	item, err := s.loadSandbox(ctx, row)
	return item, err == nil, err
}

// QueueSandboxRecycle 将来源级联任务持久化为可重试回收状态。
func (s *txStore) QueueSandboxRecycle(ctx context.Context, tenantID, sandboxID int64, expectedStatus int16) (bool, error) {
	rows, err := s.q.QueueSandboxRecycle(ctx, sqlcgen.QueueSandboxRecycleParams{
		TenantID: tenantID, ID: sandboxID, ExpectedStatus: expectedStatus,
	})
	return rows > 0, err
}

// MarkIdleSandboxes 将超时的运行中沙箱标记为空闲。
func (s *txStore) MarkIdleSandboxes(ctx context.Context) error {
	return s.q.MarkIdleSandboxes(ctx)
}

// ListSnapshotCleanupCandidates 查询快照保留到期候选。
func (s *txStore) ListSnapshotCleanupCandidates(ctx context.Context, limit int32) ([]Sandbox, error) {
	rows, err := s.q.ListSnapshotCleanupCandidates(ctx, limit)
	if err != nil {
		return nil, err
	}
	return s.loadSandboxes(ctx, rows)
}

// UpdateSandboxPhaseStatus 更新沙箱阶段和状态。
func (s *txStore) UpdateSandboxPhaseStatus(ctx context.Context, tenantID, sandboxID int64, phase, status int16) (Sandbox, error) {
	row, err := s.q.UpdateSandboxPhaseStatus(ctx, sqlcgen.UpdateSandboxPhaseStatusParams{TenantID: tenantID, ID: sandboxID, Phase: phase, Status: status})
	if err != nil {
		return Sandbox{}, err
	}
	return s.loadSandbox(ctx, row)
}

// MarkSandboxActive 返回持锁版本。账号入口传入已验证的账号，文件写入另传正数期望版本。
func (s *txStore) MarkSandboxActive(ctx context.Context, sb Sandbox, accountID, expectedRevision int64) (int64, error) {
	row, err := s.q.MarkSandboxActive(ctx, sqlcgen.MarkSandboxActiveParams{
		TenantID: sb.TenantID, ID: sb.ID, ExpectedRevision: pgtypex.Int8When(expectedRevision, expectedRevision != 0),
	})
	if storeerr.IsMissing(err) {
		if expectedRevision != 0 {
			return 0, apperr.ErrConflict.WithCause(err)
		}
		return 0, apperr.ErrSandboxStateInvalid.WithCause(err)
	}
	if err != nil {
		return 0, apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	if row.SourceRef != sb.SourceRef || row.CompositionDigest != sb.CompositionDigest {
		return 0, apperr.ErrConflict
	}
	if accountID != 0 && accountID != row.OwnerAccountID {
		// 成员变更先锁沙箱行。等锁结束后用下一条语句读取已提交的授权集合。
		grants, err := s.q.ListSandboxAccessGrants(ctx, sqlcgen.ListSandboxAccessGrantsParams{TenantID: sb.TenantID, SandboxID: sb.ID})
		if err != nil {
			return 0, apperr.ErrSandboxStatePersistFailed.WithCause(err)
		}
		if !slices.Contains(grants, accountID) {
			return 0, apperr.ErrSandboxOwnershipInvalid
		}
	}
	return row.WorkspaceRevision, nil
}

// UpdateSandboxCode 持锁更新当前归档指针。
func (s *txStore) UpdateSandboxCode(ctx context.Context, tenantID, sandboxID int64, key, hash string) error {
	digest, err := pkgcrypto.DecodeSHA256Hex(hash)
	if err != nil {
		return err
	}
	rows, err := s.q.UpdateSandboxCode(ctx, sqlcgen.UpdateSandboxCodeParams{TenantID: tenantID, ID: sandboxID, CodeStorageKey: key, CodeHash: digest})
	if err != nil {
		return err
	}
	if rows != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

func optionalSHA256HexBytea(value string) ([]byte, error) {
	if value == "" {
		return nil, nil
	}
	digest, err := pkgcrypto.DecodeSHA256Hex(value)
	if err != nil {
		return nil, err
	}
	return digest, nil
}

// UpdateSandboxAuthorizedAccounts 持久化共享账号集合。
func (s *txStore) UpdateSandboxAuthorizedAccounts(ctx context.Context, tenantID, sandboxID int64, accountIDs []int64) (Sandbox, error) {
	row, err := s.q.UpdateSandboxAuthorizedAccounts(ctx, sqlcgen.UpdateSandboxAuthorizedAccountsParams{TenantID: tenantID, ID: sandboxID})
	if err != nil {
		return Sandbox{}, apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	if err := s.q.ReplaceSandboxAccessGrants(ctx, sqlcgen.ReplaceSandboxAccessGrantsParams{
		TenantID: tenantID, SandboxID: sandboxID, AccountIds: accountIDs,
	}); err != nil {
		if db.IsForeignKeyViolation(err) {
			return Sandbox{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
		}
		return Sandbox{}, apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	return s.loadSandbox(ctx, row)
}

func (s *txStore) RevokeSandboxSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) ([]int64, error) {
	return s.q.RevokeSandboxSharedAccount(ctx, sqlcgen.RevokeSandboxSharedAccountParams{TenantID: tenantID, AccountID: accountID, SourceRefs: sourceRefs})
}

// UpdateSandboxSnapshot 更新沙箱快照引用和真实覆盖卷域。
func (s *txStore) UpdateSandboxSnapshot(ctx context.Context, tenantID, sandboxID int64, leaseToken, ref string, domains []string, createdAt, expireAt time.Time) (Sandbox, error) {
	snapshotDomains, err := jsonBytes(domains)
	if err != nil {
		return Sandbox{}, fmt.Errorf("编码沙箱快照域失败: %w", err)
	}
	row, err := s.q.UpdateSandboxSnapshot(ctx, sqlcgen.UpdateSandboxSnapshotParams{
		TenantID:          tenantID,
		ID:                sandboxID,
		LeaseToken:        leaseToken,
		SnapshotRef:       pgtypex.Text(ref),
		SnapshotDomains:   snapshotDomains,
		SnapshotCreatedAt: pgtypex.Timestamptz(createdAt),
		SnapshotExpireAt:  pgtypex.Timestamptz(expireAt),
	})
	if err != nil {
		return Sandbox{}, err
	}
	return s.loadSandbox(ctx, row)
}

// CreateSandboxLifecycleOutbox 在状态转换事务内保存生命周期事件。
func (s *txStore) CreateSandboxLifecycleOutbox(ctx context.Context, id int64, sb Sandbox, eventType, reason, traceID string, occurredAt time.Time) (SandboxLifecycleOutbox, error) {
	eventTypeCode, err := sandboxLifecycleEventCode(eventType)
	if err != nil {
		return SandboxLifecycleOutbox{}, err
	}
	row, err := s.q.CreateSandboxLifecycleOutbox(ctx, sqlcgen.CreateSandboxLifecycleOutboxParams{ID: id, TenantID: sb.TenantID, SandboxID: sb.ID, Reason: reason, TraceID: traceID, EventType: eventTypeCode, OccurredAt: pgtypex.RequiredTimestamptz(occurredAt)})
	if err != nil {
		return SandboxLifecycleOutbox{}, err
	}
	return sandboxLifecycleOutbox(sqlcgen.CreateSandboxLifecycleOutboxRow(row))
}

func (s *txStore) GetSandboxImageRevocationOutbox(ctx context.Context, tenantID, sandboxID int64) (SandboxLifecycleOutbox, error) {
	row, err := s.q.GetSandboxImageRevocationOutbox(ctx, sqlcgen.GetSandboxImageRevocationOutboxParams{TenantID: tenantID, SandboxID: sandboxID})
	if err != nil {
		return SandboxLifecycleOutbox{}, err
	}
	return sandboxLifecycleOutbox(sqlcgen.CreateSandboxLifecycleOutboxRow(row))
}

// ClaimSandboxLifecycleOutboxByID immediately claims a lifecycle event created by the current transition.
func (s *txStore) ClaimSandboxLifecycleOutboxByID(ctx context.Context, tenantID, id int64, maxAttempts int32, staleBefore, leaseUntil time.Time) (SandboxLifecycleOutbox, bool, error) {
	leaseToken := rand.Text()
	row, err := s.q.ClaimSandboxLifecycleOutboxByID(ctx, sqlcgen.ClaimSandboxLifecycleOutboxByIDParams{TenantID: tenantID, ID: id, MaxAttempts: maxAttempts, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore), LeaseToken: leaseToken, LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil)})
	if storeerr.IsMissing(err) {
		return SandboxLifecycleOutbox{}, false, nil
	}
	if err != nil {
		return SandboxLifecycleOutbox{}, false, err
	}
	item, err := sandboxLifecycleOutbox(sqlcgen.CreateSandboxLifecycleOutboxRow(row))
	return item, err == nil, err
}

// ClaimPendingSandboxLifecycleOutbox 跨租户领取待发布或失败待重试的回收事件。
func (s *txStore) ClaimPendingSandboxLifecycleOutbox(ctx context.Context, limit, maxAttempts int32, staleBefore, leaseUntil time.Time) ([]SandboxLifecycleOutbox, error) {
	leaseToken := rand.Text()
	rows, err := s.q.ClaimPendingSandboxLifecycleOutbox(ctx, sqlcgen.ClaimPendingSandboxLifecycleOutboxParams{LeaseToken: leaseToken, LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil), StaleBefore: pgtypex.RequiredTimestamptz(staleBefore), PageLimit: limit, MaxAttempts: maxAttempts})
	if err != nil {
		return nil, err
	}
	out := make([]SandboxLifecycleOutbox, 0, len(rows))
	for _, row := range rows {
		item, err := sandboxLifecycleOutbox(sqlcgen.CreateSandboxLifecycleOutboxRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// MarkSandboxLifecycleOutboxPublished 标记回收事件发布成功。
func (s *txStore) MarkSandboxLifecycleOutboxPublished(ctx context.Context, tenantID, id int64, leaseToken string) (SandboxLifecycleOutbox, error) {
	row, err := s.q.MarkSandboxLifecycleOutboxPublished(ctx, sqlcgen.MarkSandboxLifecycleOutboxPublishedParams{TenantID: tenantID, ID: id, LeaseToken: leaseToken})
	if err != nil {
		return SandboxLifecycleOutbox{}, err
	}
	return sandboxLifecycleOutbox(sqlcgen.CreateSandboxLifecycleOutboxRow(row))
}

// MarkSandboxLifecycleOutboxFailed 标记回收事件发布失败并保留脱敏原因。
func (s *txStore) MarkSandboxLifecycleOutboxFailed(ctx context.Context, tenantID, id int64, reason, leaseToken string) (SandboxLifecycleOutbox, error) {
	row, err := s.q.MarkSandboxLifecycleOutboxFailed(ctx, sqlcgen.MarkSandboxLifecycleOutboxFailedParams{TenantID: tenantID, ID: id, LastError: pgtypex.Text(reason), LeaseToken: leaseToken})
	if err != nil {
		return SandboxLifecycleOutbox{}, err
	}
	return sandboxLifecycleOutbox(sqlcgen.CreateSandboxLifecycleOutboxRow(row))
}

// StatsByTenant 查询租户配额和活跃数量。
func (s *txStore) StatsByTenant(ctx context.Context, tenantID int64) (TenantQuota, int64, error) {
	row, err := s.q.StatsByTenant(ctx, tenantID)
	if err != nil {
		return TenantQuota{}, 0, err
	}
	return TenantQuota{
		TenantID:                tenantID,
		MaxConcurrentSandbox:    row.MaxConcurrentSandbox,
		MaxCPU:                  row.MaxCpu,
		MaxMemoryMB:             row.MaxMemoryMb,
		IdleTimeoutMin:          row.IdleTimeoutMin,
		MaxLifetimeMin:          row.MaxLifetimeMin,
		MaxKeepaliveMin:         row.MaxKeepaliveMin,
		MaxSnapshotRetentionMin: row.MaxSnapshotRetentionMin,
	}, row.ActiveSandboxCount, nil
}

func (s *txStore) loadSandbox(ctx context.Context, row sqlcgen.Sandbox) (Sandbox, error) {
	snapshot, err := s.GetCompositionSnapshot(ctx, row.CompositionDigest)
	if err != nil {
		return Sandbox{}, err
	}
	accounts, err := s.q.ListSandboxAccessGrants(ctx, sqlcgen.ListSandboxAccessGrantsParams{
		TenantID: row.TenantID, SandboxID: row.ID,
	})
	if err != nil {
		return Sandbox{}, err
	}
	return sandboxFromRow(row, snapshot, accounts)
}

func (s *txStore) loadSandboxes(ctx context.Context, rows []sqlcgen.Sandbox) ([]Sandbox, error) {
	if len(rows) == 0 {
		return []Sandbox{}, nil
	}
	digests := make([]string, 0, len(rows))
	seenDigests := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if _, ok := seenDigests[row.CompositionDigest]; !ok {
			digests = append(digests, row.CompositionDigest)
			seenDigests[row.CompositionDigest] = struct{}{}
		}
	}
	snapshotRows, err := s.q.ListCompositionSnapshots(ctx, digests)
	if err != nil {
		return nil, err
	}
	snapshots := make(map[string][]byte, len(snapshotRows))
	for _, snapshotRow := range snapshotRows {
		snapshots[snapshotRow.CompositionDigest] = snapshotRow.Snapshot
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	grants, err := s.q.ListSandboxAccessGrantsForSandboxes(ctx, ids)
	if err != nil {
		return nil, err
	}
	accountsBySandbox := make(map[[2]int64][]int64, len(rows))
	for _, grant := range grants {
		key := [2]int64{grant.TenantID, grant.SandboxID}
		accountsBySandbox[key] = append(accountsBySandbox[key], grant.AccountID)
	}
	out := make([]Sandbox, 0, len(rows))
	for _, row := range rows {
		snapshot, ok := snapshots[row.CompositionDigest]
		if !ok {
			return nil, fmt.Errorf("沙箱 %d 的冻结组合 %s 不存在", row.ID, row.CompositionDigest)
		}
		item, err := sandboxFromRow(row, snapshot, accountsBySandbox[[2]int64{row.TenantID, row.ID}])
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// LockCompositionCatalog 固定目录锁顺序，保持准入读取与证明写入之间的一致性。
func (s *txStore) LockCompositionCatalog(ctx context.Context, snapshot contracts.SandboxCompositionSnapshot) error {
	runtimeIDs := make([]int64, 0, len(snapshot.Runtimes))
	imageIDs := make([]int64, 0, len(snapshot.Runtimes))
	toolIDs := make([]int64, 0, len(snapshot.Components))
	for _, item := range snapshot.Runtimes {
		runtimeIDs = append(runtimeIDs, item.RuntimeID)
		imageIDs = append(imageIDs, item.ImageID)
	}
	for _, item := range snapshot.Components {
		toolIDs = append(toolIDs, item.ComponentID)
	}
	if _, err := s.q.LockCompositionRuntimes(ctx, runtimeIDs); err != nil {
		return err
	}
	if _, err := s.q.LockCompositionImages(ctx, imageIDs); err != nil {
		return err
	}
	_, err := s.q.LockCompositionTools(ctx, toolIDs)
	return err
}
