package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/ids"
	"chaimir/pkg/jsonvalue"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/limitio"
	"chaimir/pkg/logging"
	"chaimir/pkg/snowflake"
	"chaimir/pkg/terminal"
)

// Orchestrator 定义 M2 service 需要的 K8s 编排能力。
type Orchestrator interface {
	// CreateSandboxResources 创建 Namespace、资源限制、默认拒绝网络、PVC、Pod 和工具 Service。
	CreateSandboxResources(ctx context.Context, plan CreateSandboxPlan, archives []RuntimeInitArchive) error
	// DestroySandboxResources 删除普通沙箱资源。
	DestroySandboxResources(ctx context.Context, sb Sandbox) error
	// CleanupExpiredPreparationResources 回收过期运行时自检命名空间和组合预拉取资源。
	CleanupExpiredPreparationResources(ctx context.Context) error
	// StopComputeKeepSnapshot 释放计算工作负载但保留快照命名空间。
	StopComputeKeepSnapshot(ctx context.Context, sb Sandbox) error
	// CreateSnapshot 创建 CSI VolumeSnapshot 并返回 namespaced 引用与实际覆盖卷域。
	CreateSnapshot(ctx context.Context, plan CreateSandboxPlan, retention time.Duration) (SnapshotResult, error)
	// ResourceUsage 汇总沙箱当前已申请资源,用于状态查询返回资源用量。
	ResourceUsage(ctx context.Context, sb Sandbox) (contracts.SandboxResourceUsage, error)
	// PrepareWorkspaceArchive 停止计算写入，仅挂载原工作区卷提供最终归档。
	PrepareWorkspaceArchive(ctx context.Context, plan CreateSandboxPlan) error
	// StopSandboxCompute 正常删除全部计算 Pod 并等待退出，保留卷与运行配置。
	StopSandboxCompute(ctx context.Context, sb Sandbox) error
	// Exec 在沙箱容器中执行受控命令。
	Exec(ctx context.Context, namespace, container string, command []string, stdin []byte, tty bool) ([]byte, []byte, error)
	// ExecStream 在沙箱容器中执行交互式命令并透传流。
	ExecStream(ctx context.Context, namespace, container string, command []string, stdin io.Reader, stdout io.Writer, stderr io.Writer, tty bool, sizes terminal.SizeQueue) error
	// ResetSandboxRuntime 清空目标账本并重注入材料，保留工作区和其他实例数据。
	ResetSandboxRuntime(ctx context.Context, plan CreateSandboxPlan, runtimeInstance string, archives []RuntimeInitArchive) error
	// PrepullComposition 等待完整镜像闭包就绪；进度变化时同步回报，回报失败中止本轮。
	PrepullComposition(ctx context.Context, attempt CompositionPrepull, target PrepullTarget, specs []PrepullImageSpec, progress func(PrepullResult) error) (PrepullResult, error)
	// CurrentPrepullTarget 返回当前集群与实际调度节点的身份。
	CurrentPrepullTarget(ctx context.Context) (PrepullTarget, error)
	// DeletePrepullDaemonSet 只回收指定尝试的临时对象。
	DeletePrepullDaemonSet(ctx context.Context, attempt CompositionPrepull) error
	// ToolReady 校验 Web 工具容器已达到可代理状态。
	ToolReady(ctx context.Context, sb Sandbox, tool Tool) error
	// SnapshotSupported 返回当前集群是否安装并启用 CSI 快照能力。
	SnapshotSupported(ctx context.Context) (bool, error)
}

// sandboxExecFailure 保留统一的输出超限错误,其余底层执行失败映射到调用场景已有错误码。
func sandboxExecFailure(fallback *apperr.Error, err error, stderr []byte) error {
	if errors.Is(err, limitio.ErrLimitExceeded) {
		return apperr.ErrSandboxExecOutputLimitExceeded.WithCause(err)
	}
	return fallback.WithCause(fmt.Errorf("%w: %s", err, string(stderr)))
}

// PrepullResult 描述 K8s 预拉取 DaemonSet 的真实节点状态。
type PrepullResult struct {
	DesiredNodes int32
	ReadyNodes   int32
	DaemonSet    string
	Detail       []byte
}

type chainCapabilityHandler interface {
	Deploy(ctx context.Context, sb Sandbox, runtime Runtime, payload map[string]any) (map[string]any, error)
	SendTx(ctx context.Context, sb Sandbox, runtime Runtime, payload map[string]any) (map[string]any, error)
	Query(ctx context.Context, sb Sandbox, runtime Runtime, target string) (map[string]any, error)
	Reset(ctx context.Context, sb Sandbox, runtime Runtime) error
}

// objectStorage 描述 M2 需要复用的统一对象存储能力,生产实现来自 platform/storage。
type objectStorage interface {
	PutTemporary(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) error
	CopyObject(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) (int64, error)
	Delete(ctx context.Context, bucket, key string) error
	Put(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, bucket, key string) (io.ReadCloser, error)
	BucketCode() string
	BucketAttach() string
}

// Service 承载 sandbox 模块业务编排,依赖 repo 接口和平台横切能力。
type Service struct {
	*CompositionReader
	store                Store
	ids                  snowflake.Generator
	cfg                  config.SandboxConfig
	materialFiles        storage.Service
	materialScanRequired bool
	objectStorage        objectStorage
	orchestrator         Orchestrator
	audit                audit.Writer
	auditAccounts        contracts.AccountReader
	identity             contracts.TenantModuleChecker
	bus                  eventbus.Bus
	sessions             ws.SessionCloser
	capabilities         chainCapabilityRegistry
	asyncMu              sync.Mutex
	saveTimers           map[int64]*time.Timer
	asyncTasks           sync.WaitGroup
	closing              bool
	closeOnce            sync.Once
	closeErr             error
}

// resolvedSandboxCreateDependencies 是创建或发布前校验沙箱模板时解析出的 M2 能力快照。
type resolvedSandboxCreateDependencies struct {
	Plan  CreateSandboxPlan
	Quota TenantQuota
}

// ServiceDeps 是 sandbox service 的装配依赖集合。
type ServiceDeps struct {
	Store                Store
	IDs                  snowflake.Generator
	Config               config.SandboxConfig
	MaterialFiles        storage.Service
	MaterialScanRequired bool
	Storage              *storage.Storage
	Orchestrator         Orchestrator
	Audit                audit.Writer
	AuditAccounts        contracts.AccountReader
	Identity             contracts.TenantModuleChecker
	EventBus             eventbus.Bus
	Sessions             ws.SessionCloser
}

// NewService 构造 sandbox 服务,不接收数据库连接,由装配层传入 Store。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Store == nil {
		return nil, fmt.Errorf("sandbox service 缺少 store")
	}
	if deps.IDs == nil {
		return nil, fmt.Errorf("sandbox service 缺少 ID 生成器")
	}
	if deps.Orchestrator == nil {
		return nil, fmt.Errorf("sandbox service 缺少 K8s 编排器")
	}
	if deps.Storage == nil {
		return nil, fmt.Errorf("sandbox service 缺少统一对象存储")
	}
	if deps.Audit == nil {
		return nil, fmt.Errorf("sandbox service 缺少审计写入器")
	}
	if deps.Identity == nil {
		return nil, fmt.Errorf("sandbox service 缺少租户模块授权")
	}
	if deps.AuditAccounts == nil {
		return nil, fmt.Errorf("sandbox service 缺少审计账号读取器")
	}
	if deps.EventBus == nil {
		return nil, fmt.Errorf("sandbox service 缺少事件总线")
	}
	return &Service{
		CompositionReader: NewCompositionReader(deps.Store), store: deps.Store,
		ids:                  deps.IDs,
		cfg:                  deps.Config,
		objectStorage:        deps.Storage,
		materialFiles:        deps.MaterialFiles,
		materialScanRequired: deps.MaterialScanRequired,
		orchestrator:         deps.Orchestrator,
		audit:                deps.Audit,
		auditAccounts:        deps.AuditAccounts,
		identity:             deps.Identity,
		bus:                  deps.EventBus,
		sessions:             deps.Sessions,
		capabilities:         builtInChainCapabilities(),
		saveTimers:           map[int64]*time.Timer{},
	}, nil
}

// Close 停止登记异步任务，立即触发待保存内容并等待已受理工作及补偿完成。
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		s.asyncMu.Lock()
		s.closing = true
		for _, timer := range s.saveTimers {
			timer.Reset(0)
		}
		s.asyncMu.Unlock()
		s.asyncTasks.Wait()
	})
	return s.closeErr
}

func (s *Service) finishAsync(err error) {
	s.asyncMu.Lock()
	if s.closing && err != nil {
		s.closeErr = errors.Join(s.closeErr, err)
	}
	s.asyncMu.Unlock()
	s.asyncTasks.Done()
}

// ValidateSandboxTemplate 校验教师/业务模块声明的实验环境能解析到当前可调度的运行时、镜像和工具。
func (s *Service) ValidateSandboxTemplate(ctx context.Context, req contracts.SandboxCreateRequest) error {
	input := normalizeSandboxCreateRequest(req)
	if err := validateCreateRequest(input); err != nil {
		return err
	}
	digest, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot)
	if err != nil || digest != req.CompositionSnapshot.Digest {
		return apperr.ErrSandboxCreateRequestInvalid
	}
	if err := s.validateSnapshotCapability(ctx, input.SnapshotEnabled); err != nil {
		return err
	}
	return s.store.TenantTx(ctx, input.TenantID, func(ctx context.Context, tx TxStore) error {
		_, err := s.resolveSandboxCreateDependencies(ctx, tx, input, false)
		return err
	})
}

// validateSnapshotCapability 在数据库事务开始前检查当前集群的快照能力。
func (s *Service) validateSnapshotCapability(ctx context.Context, enabled bool) error {
	if !enabled {
		return nil
	}
	supported, err := s.orchestrator.SnapshotSupported(ctx)
	if err != nil {
		return apperr.ErrSandboxSnapshotUnavailable.WithCause(err)
	}
	if !supported {
		return apperr.ErrSandboxSnapshotUnavailable
	}
	return nil
}

// CreateSandbox 创建沙箱控制面记录并异步推进 K8s 启动。
func (s *Service) CreateSandbox(ctx context.Context, req contracts.SandboxCreateRequest) (contracts.SandboxInfo, error) {
	digest, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot)
	if err != nil || strings.TrimSpace(req.CompositionSnapshot.Digest) == "" || req.CompositionSnapshot.Digest != digest {
		return contracts.SandboxInfo{}, apperr.ErrSandboxCreateRequestInvalid
	}
	input := normalizeSandboxCreateRequest(req)
	if err := validateCreateRequest(input); err != nil {
		return contracts.SandboxInfo{}, err
	}
	// 用户模块开关在业务入口校验；本契约也承接已受理判题和对局的异步资源编排。
	sharedAccountIDs, err := normalizeSandboxSharedAccountIDs(input.OwnerAccountID, input.AuthorizedAccountIDs)
	if err != nil {
		return contracts.SandboxInfo{}, err
	}
	idempotentSource := isSingletonSandboxSource(input.SourceRef, input.ScopeRef, input.CompositionSnapshot.Spec.AccessProfile)
	if input.SnapshotEnabled && idempotentSource {
		var existingID int64
		if err := s.store.TenantTx(ctx, input.TenantID, func(ctx context.Context, tx TxStore) error {
			var err error
			existingID, err = findSingletonSandboxID(ctx, tx, input.TenantID, input.ScopeRef)
			return err
		}); err != nil {
			return contracts.SandboxInfo{}, apperr.ErrSandboxCreateFailed.WithCause(err)
		}
		if existingID > 0 {
			return s.GetSandbox(ctx, input.TenantID, existingID)
		}
	}
	if err := s.validateSnapshotCapability(ctx, input.SnapshotEnabled); err != nil {
		return contracts.SandboxInfo{}, err
	}
	var created Sandbox
	var accepted contracts.SandboxInfo
	var existingID int64
	if err := s.store.TenantTx(ctx, input.TenantID, func(ctx context.Context, tx TxStore) error {
		if idempotentSource {
			var err error
			existingID, err = findSingletonSandboxID(ctx, tx, input.TenantID, input.ScopeRef)
			if err != nil {
				return apperr.ErrSandboxCreateFailed.WithCause(err)
			}
			if existingID > 0 {
				return nil
			}
		}
		var err error
		created, accepted, err = s.acceptSandbox(ctx, tx, input, sharedAccountIDs)
		return err
	}); err != nil {
		if idempotentSource && errors.Is(err, apperr.ErrConflict) {
			return s.singletonSandboxInfo(ctx, input.TenantID, input.ScopeRef)
		}
		return contracts.SandboxInfo{}, err
	}
	if existingID > 0 {
		return s.GetSandbox(ctx, input.TenantID, existingID)
	}
	s.startAcceptedSandbox(ctx, created)
	return accepted, nil
}

// PrepareBoundSandbox defers all persistent effects to the adopting transaction.
func (s *Service) PrepareBoundSandbox(ctx context.Context, req contracts.SandboxCreateRequest) (contracts.PreparedSandboxCreation, error) {
	digest, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot)
	if err != nil || req.CompositionSnapshot.Digest != digest {
		return nil, apperr.ErrSandboxCreateRequestInvalid
	}
	input := normalizeSandboxCreateRequest(req)
	if err := validateCreateRequest(input); err != nil {
		return nil, err
	}
	if len(input.AuthorizedAccountIDs) != 0 || input.SourceRef == input.ScopeRef {
		return nil, apperr.ErrSandboxCreateRequestInvalid
	}
	if err := s.validateSnapshotCapability(ctx, input.SnapshotEnabled); err != nil {
		return nil, err
	}
	return func(ctx context.Context, accounts []int64) (contracts.SandboxInfo, error) {
		shared, err := normalizeSandboxSharedAccountIDs(input.OwnerAccountID, accounts)
		if err != nil {
			return contracts.SandboxInfo{}, err
		}
		var created Sandbox
		var accepted contracts.SandboxInfo
		err = s.store.BindCreationTx(ctx, input.TenantID, func(ctx context.Context, tx TxStore) error {
			archive, err := s.findSavedWorkspaceArchive(ctx, tx, input.TenantID, input.SourceRef, input.CompositionSnapshot.Spec.ID)
			if err != nil {
				return err
			}
			boundInput := input
			if archive != "" {
				boundInput.InitCodeRef = archive
			}
			created, accepted, err = s.acceptSandbox(ctx, tx, boundInput, shared)
			return err
		}, func(ctx context.Context) error {
			s.startAcceptedSandbox(ctx, created)
			return nil
		})
		return accepted, err
	}, nil
}

func (s *Service) acceptSandbox(ctx context.Context, tx TxStore, input contracts.SandboxCreateRequest, shared []int64) (Sandbox, contracts.SandboxInfo, error) {
	resolved, err := s.resolveSandboxCreateDependencies(ctx, tx, input, true)
	if err != nil {
		return Sandbox{}, contracts.SandboxInfo{}, err
	}
	if err := s.requireCompositionPrepull(ctx, tx, input.CompositionSnapshot.Digest); err != nil {
		return Sandbox{}, contracts.SandboxInfo{}, err
	}
	sb, err := s.createSandboxRecord(ctx, tx, input, shared, resolved.Quota)
	if err != nil {
		return Sandbox{}, contracts.SandboxInfo{}, err
	}
	accepted, err := s.sandboxInfo(ctx, sb)
	if err != nil {
		return Sandbox{}, contracts.SandboxInfo{}, err
	}
	return sb, accepted, s.writeSystemAudit(ctx, input.TenantID, "sandbox.create", "sandbox", sb.ID, map[string]any{"source_ref": input.SourceRef})
}

func (s *Service) startAcceptedSandbox(ctx context.Context, created Sandbox) {
	s.scheduleSandboxStart(ctx, created.TenantID, created.ID)
	s.broadcastProgress(ctx, created.TenantID, created.ID, SandboxPhaseAllocating, SandboxStatusCreating, logging.TraceFromContext(ctx))
}

// UpdateSandboxAuthorizedAccounts 原子替换沙箱共享账号集合。
func (s *Service) UpdateSandboxAuthorizedAccounts(ctx context.Context, req contracts.SandboxAuthorizedAccountsRequest) error {
	if req.TenantID <= 0 || req.SandboxID <= 0 || strings.TrimSpace(req.SourceRef) == "" {
		return apperr.ErrSandboxContractRequestInvalid
	}
	var revoked []int64
	return s.store.AuthorizationTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		sb, err := tx.GetSandboxForUpdate(ctx, req.TenantID, req.SandboxID)
		if err != nil {
			return apperr.ErrSandboxNotFound.WithCause(err)
		}
		if sb.SourceRef != strings.TrimSpace(req.SourceRef) {
			return apperr.ErrSandboxOwnershipInvalid
		}
		accountIDs, err := normalizeSandboxSharedAccountIDs(sb.OwnerAccountID, req.AuthorizedAccountIDs)
		if err != nil {
			return err
		}
		next := make(map[int64]struct{}, len(accountIDs))
		for _, accountID := range accountIDs {
			next[accountID] = struct{}{}
		}
		for _, accountID := range sb.SharedAccountIDs {
			if _, ok := next[accountID]; !ok {
				revoked = append(revoked, accountID)
			}
		}
		_, err = tx.UpdateSandboxAuthorizedAccounts(ctx, req.TenantID, req.SandboxID, accountIDs)
		return err
	}, func(ctx context.Context) error {
		return s.notifySandboxRevocation(ctx, req.TenantID, req.SandboxID, revoked)
	})
}

func (s *Service) RevokeSandboxSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) error {
	if tenantID <= 0 || accountID <= 0 {
		return apperr.ErrSandboxContractRequestInvalid
	}
	for _, source := range sourceRefs {
		if source != strings.TrimSpace(source) || !auth.ValidSourceRef(source) {
			return apperr.ErrSandboxContractRequestInvalid
		}
		if !auth.ServiceSourceRefAuthorized(ctx, source) {
			return apperr.ErrServiceUnauthorized
		}
	}
	var changed []int64
	return s.store.AuthorizationTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		changed, err = tx.RevokeSandboxSharedAccount(ctx, tenantID, accountID, sourceRefs)
		return err
	}, func(ctx context.Context) error {
		var failures []error
		for _, sandboxID := range changed {
			if err := s.notifySandboxRevocation(ctx, tenantID, sandboxID, []int64{accountID}); err != nil {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	})
}

func (s *Service) notifySandboxRevocation(ctx context.Context, tenantID, sandboxID int64, revoked []int64) error {
	var failures []error
	if err := publishSandboxSessionsRevoked(ctx, s.bus, tenantID, sandboxID, revoked); err != nil {
		failures = append(failures, fmt.Errorf("广播沙箱成员连接撤权失败: %w", err))
	}
	for _, accountID := range revoked {
		if err := s.closeSandboxSessions(tenantID, accountID, sandboxID); err != nil {
			failures = append(failures, fmt.Errorf("关闭已撤销沙箱成员连接失败: tenant_id=%d sandbox_id=%d account_id=%d: %w", tenantID, sandboxID, accountID, err))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return apperr.ErrSandboxToolProxyUnavailable.WithCause(err)
	}
	return nil
}

func isSingletonSandboxSource(sourceRef, scopeRef string, profile contracts.SandboxAccessProfile) bool {
	return sourceRef == scopeRef && profile != contracts.SandboxAccessContestBattle
}

func findSingletonSandboxID(ctx context.Context, tx TxStore, tenantID int64, scopeRef string) (int64, error) {
	items, err := tx.ListSandboxesByScopeRef(ctx, tenantID, scopeRef)
	if err != nil {
		return 0, err
	}
	for _, item := range items {
		if isSingletonSandboxSource(item.SourceRef, scopeRef, contracts.SandboxAccessProfile(item.AccessProfile)) {
			return item.ID, nil
		}
	}
	return 0, nil
}

// singletonSandboxInfo 在创建冲突后沿同一单例身份重读已提交的沙箱。
func (s *Service) singletonSandboxInfo(ctx context.Context, tenantID int64, scopeRef string) (contracts.SandboxInfo, error) {
	var existingID int64
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		existingID, err = findSingletonSandboxID(ctx, tx, tenantID, scopeRef)
		return err
	}); err != nil {
		return contracts.SandboxInfo{}, apperr.ErrSandboxCreateFailed.WithCause(err)
	}
	if existingID == 0 {
		return contracts.SandboxInfo{}, apperr.ErrSandboxCreateFailed
	}
	return s.GetSandbox(ctx, tenantID, existingID)
}

// resolveSandboxCreateDependencies 用同一套规则服务发布前校验和真实创建,避免 M7 与 M2 对运行时/工具可用性判断分叉。
func (s *Service) resolveSandboxCreateDependencies(ctx context.Context, tx TxStore, input contracts.SandboxCreateRequest, enforceLiveCapacity bool) (resolvedSandboxCreateDependencies, error) {
	plan, err := s.loadSnapshotPlan(ctx, tx, input.CompositionSnapshot, true)
	if err != nil {
		return resolvedSandboxCreateDependencies{}, err
	}
	if _, err := s.capabilities.prepareInitChainSteps(plan); err != nil {
		return resolvedSandboxCreateDependencies{}, err
	}
	if err := tx.EnsureTenantQuota(ctx, s.defaultTenantQuota(input.TenantID)); err != nil {
		return resolvedSandboxCreateDependencies{}, apperr.ErrSandboxQuotaInvalid.WithCause(err)
	}
	quota, err := tx.GetTenantQuotaForUpdate(ctx, input.TenantID)
	if err != nil {
		return resolvedSandboxCreateDependencies{}, apperr.ErrSandboxQuotaInvalid.WithCause(err)
	}
	active := int64(0)
	if enforceLiveCapacity {
		active, err = tx.CountActiveSandboxes(ctx, input.TenantID)
		if err != nil {
			return resolvedSandboxCreateDependencies{}, apperr.ErrSandboxCreateFailed.WithCause(err)
		}
	}
	plan.Sandbox.SnapshotEnabled = input.SnapshotEnabled
	if err := validateQuotaForCreate(input, quota, active, s.cfg, plan); err != nil {
		return resolvedSandboxCreateDependencies{}, err
	}
	return resolvedSandboxCreateDependencies{Plan: plan, Quota: quota}, nil
}

func (s *Service) requireCompositionPrepull(ctx context.Context, tx TxStore, digest string) error {
	target, err := s.orchestrator.CurrentPrepullTarget(ctx)
	if err != nil {
		return apperr.ErrSandboxRuntimeUnavailable.WithCause(err)
	}
	ready, err := tx.CompositionPrepullReady(ctx, digest, target.Key)
	if err != nil {
		return apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("读取冻结组合预拉取证明失败: composition_digest=%s: %w", digest, err))
	}
	if !ready {
		return apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("冻结组合预拉取尚未完成: composition_digest=%s", digest))
	}
	return nil
}

// adapterSpecForPrivateSidecarValidation aggregates every runtime container so private names cannot collide with another runtime instance.
func adapterSpecForPrivateSidecarValidation(plan CreateSandboxPlan) AdapterSpec {
	out := plan.Workspace.adapter()
	for _, plan := range plan.Runtimes {
		adapter := plan.Runtime.AdapterSpec
		out.InfraSidecars = append(out.InfraSidecars, adapter.RuntimeContainer)
		out.InfraSidecars = append(out.InfraSidecars, adapter.InfraSidecars...)
		for _, pod := range adapter.Pods {
			out.InfraSidecars = append(out.InfraSidecars, pod.Containers...)
		}
	}
	return out
}

func (s *Service) sandboxRecord(ctx context.Context, tenantID, sandboxID int64) (Sandbox, error) {
	var sb Sandbox
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		sb, err = tx.GetSandbox(ctx, tenantID, sandboxID)
		if err != nil {
			return apperr.ErrSandboxNotFound.WithCause(err)
		}
		return nil
	})
	return sb, err
}

func (s *Service) sandboxForSource(ctx context.Context, tenantID, sandboxID int64, source string) (Sandbox, error) {
	sb, err := s.sandboxRecord(ctx, tenantID, sandboxID)
	if err != nil {
		return Sandbox{}, err
	}
	if sb.SourceRef != strings.TrimSpace(source) {
		return Sandbox{}, apperr.ErrSandboxOwnershipInvalid
	}
	return sb, nil
}

func (s *Service) sandboxForOwner(ctx context.Context, tenantID, accountID, sandboxID int64) (Sandbox, error) {
	sb, err := s.sandboxRecord(ctx, tenantID, sandboxID)
	if err != nil {
		return Sandbox{}, err
	}
	if !sandboxAccountAuthorized(sb, accountID) {
		return Sandbox{}, apperr.ErrSandboxOwnershipInvalid
	}
	if err := s.requireSandboxModule(ctx, sb); err != nil {
		return Sandbox{}, err
	}
	return sb, nil
}

func (s *Service) requireSandboxModule(ctx context.Context, sb Sandbox) error {
	module := contracts.TenantModuleFromSourceRef(sb.SourceRef)
	if module == "" {
		return apperr.ErrSandboxOwnershipInvalid
	}
	return s.identity.RequireTenantModules(ctx, sb.TenantID, module)
}

// 只读入口没有执行时的活跃登记，需在跨模块校验后复核来源和成员资格。
func (s *Service) sandboxForObservation(ctx context.Context, tenantID, accountID, sandboxID int64) (Sandbox, error) {
	initial, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return Sandbox{}, err
	}
	current, err := s.sandboxForSource(ctx, tenantID, sandboxID, initial.SourceRef)
	if err != nil {
		return Sandbox{}, err
	}
	if !sandboxAccountAuthorized(current, accountID) {
		return Sandbox{}, apperr.ErrSandboxOwnershipInvalid
	}
	return current, nil
}

// GetSandboxForOwner 查询用户自己的沙箱,防止同租户内横向访问。
func (s *Service) GetSandboxForOwner(ctx context.Context, tenantID, accountID, sandboxID int64) (contracts.SandboxInfo, error) {
	sb, err := s.sandboxForObservation(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxInfo{}, err
	}
	return s.sandboxInfo(ctx, sb)
}

func (s *Service) planForExistingSandbox(ctx context.Context, sb Sandbox) (CreateSandboxPlan, error) {
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil {
		return CreateSandboxPlan{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	plan, err := s.planForSnapshot(ctx, snapshot)
	if err != nil {
		return CreateSandboxPlan{}, err
	}
	plan.Sandbox = sb
	return plan, nil
}

// planForSnapshot 按冻结规格装载完整工作负载，并核验准确版本证明和当前镜像安全准入。
func (s *Service) planForSnapshot(ctx context.Context, snapshot contracts.SandboxCompositionSnapshot) (CreateSandboxPlan, error) {
	var plan CreateSandboxPlan
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		plan, err = s.loadPreparedSnapshotPlan(ctx, tx, snapshot)
		return err
	}); err != nil {
		return CreateSandboxPlan{}, err
	}
	return plan, nil
}

func (s *Service) loadPreparedSnapshotPlan(ctx context.Context, tx TxStore, snapshot contracts.SandboxCompositionSnapshot) (CreateSandboxPlan, error) {
	plan, err := s.loadSnapshotPlan(ctx, tx, snapshot, true)
	if err != nil {
		return CreateSandboxPlan{}, err
	}
	if err := s.requireCompositionPrepull(ctx, tx, snapshot.Digest); err != nil {
		return CreateSandboxPlan{}, err
	}
	return plan, nil
}

// 预拉取允许接入中状态；创建、恢复和平台能力自检还须通过运行时接入自检。
func (s *Service) loadSnapshotPlan(ctx context.Context, tx TxStore, snapshot contracts.SandboxCompositionSnapshot, requireSelftest bool) (CreateSandboxPlan, error) {
	plan, err := compositionPlanFromSnapshot(snapshot)
	if err != nil {
		return CreateSandboxPlan{}, err
	}
	if err := tx.LockCompositionCatalog(ctx, snapshot); err != nil {
		return CreateSandboxPlan{}, err
	}
	runtimeAdapters := make(map[string]AdapterSpec, len(snapshot.Runtimes))
	for index := range plan.Runtimes {
		frozen := &plan.Runtimes[index]
		runtime, err := tx.GetRuntimeByID(ctx, frozen.Runtime.ID)
		if err != nil {
			return CreateSandboxPlan{}, apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		if runtime.Code != frozen.Runtime.Code {
			return CreateSandboxPlan{}, apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("冻结运行时身份无效: runtime_id=%d composition_digest=%s", runtime.ID, snapshot.Digest))
		}
		if requireSelftest {
			proof, err := tx.GetRuntimeVerification(ctx, frozen.Runtime.ID, frozen.Image.ID, frozen.Runtime.ExecutionDigest)
			if err != nil {
				return CreateSandboxPlan{}, apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("冻结镜像与执行契约缺少通过证明: runtime_id=%d image_id=%d execution_digest=%s composition_digest=%s: %w", frozen.Runtime.ID, frozen.Image.ID, frozen.Runtime.ExecutionDigest, snapshot.Digest, err))
			}
			if proof.SelftestStatus != RuntimeSelftestPassed {
				return CreateSandboxPlan{}, apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("冻结镜像与执行契约尚未通过自检: runtime_id=%d image_id=%d", frozen.Runtime.ID, frozen.Image.ID))
			}
		}

		runtime.Eco = frozen.Runtime.Eco
		runtime.AdapterSpec = frozen.Runtime.AdapterSpec
		runtime.ExecutionDigest = frozen.Runtime.ExecutionDigest
		runtime.AdapterLevel, runtime.CapabilityImpl, runtime.PluginRef = frozen.Runtime.AdapterLevel, frozen.Runtime.CapabilityImpl, frozen.Runtime.PluginRef
		image, err := tx.GetRuntimeImageByID(ctx, frozen.Runtime.ID, frozen.Image.ID)
		if err != nil {
			return CreateSandboxPlan{}, apperr.ErrSandboxRuntimeImageNotFound.WithCause(err)
		}
		if image.RuntimeID != frozen.Runtime.ID || image.ImageURL != frozen.Image.ImageURL || image.Version != frozen.Image.Version {
			return CreateSandboxPlan{}, apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("镜像与冻结声明不一致: runtime_id=%d image_id=%d composition_digest=%s status=%d", runtime.ID, image.ID, snapshot.Digest, image.Status))
		}
		frozen.Runtime, frozen.Image = runtime, image
		runtimeAdapters[frozen.InstanceCode] = runtime.AdapterSpec
	}
	toolByCode := make(map[string]Tool, len(snapshot.Components))
	for index := range plan.Tools {
		frozen := &plan.Tools[index]
		tool, err := tx.GetToolByCode(ctx, frozen.Code)
		if err != nil {
			return CreateSandboxPlan{}, apperr.ErrSandboxToolNotFound.WithCause(err)
		}
		if tool.ID != frozen.ID {
			return CreateSandboxPlan{}, apperr.ErrSandboxToolIncompatible
		}
		tool.ResourceSpec, tool.Kind, tool.Category = frozen.ResourceSpec, frozen.Kind, frozen.Category
		*frozen = tool
		toolByCode[tool.Code] = tool
	}
	if err := validateCompositionNetworkRules(runtimeAdapters, toolByCode); err != nil {
		return CreateSandboxPlan{}, err
	}
	if err := validatePrivateSidecars(plan.PrivateSidecars, s.cfg, adapterSpecForPrivateSidecarValidation(plan)); err != nil {
		return CreateSandboxPlan{}, err
	}
	if err := validateCompositionImageClosure(snapshot); err != nil {
		return CreateSandboxPlan{}, err
	}
	if err := validateCompositionImageAdmission(s.cfg, snapshot.ImageClosure); err != nil {
		return CreateSandboxPlan{}, err
	}
	if _, err := servicesForPlan(plan); err != nil {
		return CreateSandboxPlan{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	return plan, nil
}

func compositionPlanFromSnapshot(snapshot contracts.SandboxCompositionSnapshot) (CreateSandboxPlan, error) {
	plan := CreateSandboxPlan{InitChainSteps: snapshot.Spec.InitChainSteps}
	adapters := make(map[string]AdapterSpec, len(snapshot.Runtimes))
	for _, frozen := range snapshot.Runtimes {
		runtime, image, err := runtimeFromSnapshot(frozen)
		if err != nil {
			return CreateSandboxPlan{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
		}
		adapters[frozen.InstanceCode] = runtime.AdapterSpec
		plan.Runtimes = append(plan.Runtimes, RuntimePlan{InstanceCode: frozen.InstanceCode, Runtime: runtime, Image: image})
	}
	var err error
	plan.StartupOrder, err = compileStartupOrder(snapshot.Spec, slices.Concat(snapshot.Spec.Infra, snapshot.Spec.Tools))
	if err != nil {
		return CreateSandboxPlan{}, err
	}
	plan.Workspace, err = workspaceFromSnapshot(snapshot)
	if err != nil {
		return CreateSandboxPlan{}, err
	}
	plan.PrivateSidecars, plan.PrivateLinks, err = compilePrivateSidecars(snapshot.Spec.AccessProfile, snapshot.PrivateSidecars, plan.Workspace, adapters)
	if err != nil {
		return CreateSandboxPlan{}, err
	}
	for _, frozen := range snapshot.Components {
		spec, err := toolResourceSpecFromJSON(frozen.ResourceSpec)
		if err != nil {
			return CreateSandboxPlan{}, apperr.ErrSandboxToolIncompatible.WithCause(err)
		}
		plan.Tools = append(plan.Tools, Tool{ID: frozen.ComponentID, Code: frozen.Code, Kind: frozen.Kind, Category: frozen.Category, ResourceSpec: spec})
	}
	return plan, nil
}

// cleanupPlanForSandbox 只解析原资源，不授予当前目录的创建或执行权限。
func cleanupPlanForSandbox(sb Sandbox) (CreateSandboxPlan, error) {
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil {
		return CreateSandboxPlan{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	plan, err := compositionPlanFromSnapshot(snapshot)
	plan.Sandbox = sb
	return plan, err
}

// Stats 返回租户级沙箱资源统计。
func (s *Service) Stats(ctx context.Context, tenantID int64) (contracts.SandboxQuotaStats, error) {
	var quota TenantQuota
	var active int64
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.EnsureTenantQuota(ctx, s.defaultTenantQuota(tenantID)); err != nil {
			return apperr.ErrSandboxQuotaInvalid.WithCause(err)
		}
		var err error
		quota, active, err = tx.StatsByTenant(ctx, tenantID)
		if err != nil {
			return apperr.ErrSandboxQuotaInvalid.WithCause(err)
		}
		return nil
	}); err != nil {
		return contracts.SandboxQuotaStats{}, err
	}
	return contracts.SandboxQuotaStats{
		TenantID:                tenantID,
		ActiveSandboxCount:      active,
		MaxConcurrentSandbox:    quota.MaxConcurrentSandbox,
		MaxCPU:                  quota.MaxCPU,
		MaxMemoryMB:             quota.MaxMemoryMB,
		IdleTimeoutMin:          quota.IdleTimeoutMin,
		MaxLifetimeMin:          quota.MaxLifetimeMin,
		MaxKeepaliveMin:         quota.MaxKeepaliveMin,
		MaxSnapshotRetentionMin: quota.MaxSnapshotRetentionMin,
	}, nil
}

// EnsureTenantQuota 建立租户配额基线且不覆盖管理员已有配置。
func (s *Service) EnsureTenantQuota(ctx context.Context, tenantID int64) error {
	if tenantID <= 0 {
		return apperr.ErrSandboxQuotaInvalid
	}
	quota := s.defaultTenantQuota(tenantID)
	if err := validateQuota(quota); err != nil {
		return err
	}
	return s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.EnsureTenantQuota(ctx, quota); err != nil {
			return apperr.ErrSandboxQuotaPersistFailed.WithCause(err)
		}
		return nil
	})
}

// defaultTenantQuota 从唯一配置源构造新租户配额。
func (s *Service) defaultTenantQuota(tenantID int64) TenantQuota {
	return TenantQuota{
		TenantID:                tenantID,
		MaxConcurrentSandbox:    s.cfg.TenantDefaultMaxConcurrent,
		MaxCPU:                  s.cfg.TenantDefaultMaxCPU,
		MaxMemoryMB:             s.cfg.TenantDefaultMaxMemoryMB,
		IdleTimeoutMin:          s.cfg.TenantDefaultIdleTimeoutMin,
		MaxLifetimeMin:          s.cfg.TenantDefaultMaxLifetimeMin,
		MaxKeepaliveMin:         s.cfg.TenantDefaultMaxKeepaliveMin,
		MaxSnapshotRetentionMin: s.cfg.TenantDefaultSnapshotMin,
	}
}

// createSandboxRecord 计算过期时间后创建沙箱主记录,首次保存成功后才登记代码归档。
func (s *Service) createSandboxRecord(ctx context.Context, tx TxStore, req contracts.SandboxCreateRequest, sharedAccountIDs []int64, quota TenantQuota) (Sandbox, error) {
	now := timex.Now()
	id := s.ids.Generate()
	keepAliveUntil := time.Time{}
	if req.KeepAlive {
		keepAliveUntil = now.Add(time.Duration(req.KeepAliveMinutes) * time.Minute)
	}
	snapshotExpireAt := time.Time{}
	if req.SnapshotEnabled {
		snapshotExpireAt = now.Add(time.Duration(req.SnapshotRetentionMinutes) * time.Minute)
	}
	return tx.CreateSandbox(ctx, CreateSandboxInput{
		ID:                id,
		TenantID:          req.TenantID,
		SourceRef:         req.SourceRef,
		ScopeRef:          req.ScopeRef,
		CompositionDigest: req.CompositionSnapshot.Digest,
		AccessProfile:     string(req.CompositionSnapshot.Spec.AccessProfile),
		OwnerAccountID:    req.OwnerAccountID,
		SharedAccountIDs:  sharedAccountIDs,
		Phase:             SandboxPhaseAllocating,
		Status:            SandboxStatusCreating,
		SnapshotEnabled:   req.SnapshotEnabled,
		InitCodeRef:       req.InitCodeRef,
		InitScriptRef:     req.InitScriptRef,
		KeepAliveUntil:    keepAliveUntil,
		SnapshotExpireAt:  snapshotExpireAt,
		ExpireAt:          now.Add(time.Duration(quota.MaxLifetimeMin) * time.Minute),
	})
}

// toolEndpoint 按工具类型生成前端工作台入口,只有 web-embed 走沙箱反向代理。
func toolEndpoint(sandboxID int64, tool Tool) string {
	switch tool.Kind {
	case SandboxToolKindBuiltin:
		return renderBuiltinToolEndpoint(sandboxID, tool.ResourceSpec)
	case SandboxToolKindTerminal:
		return "/api/v1/sandbox/sandboxes/" + ids.Format(sandboxID) + "/terminal"
	case SandboxToolKindCommand:
		return "/api/v1/sandbox/sandboxes/" + ids.Format(sandboxID) + "/command-tools/" + tool.Code + "/run"
	default:
		return "/api/v1/sandbox/sandboxes/" + ids.Format(sandboxID) + "/tools/" + tool.Code + "/"
	}
}

// renderBuiltinToolEndpoint 渲染平台内置工具端点模板,模板已在注册规则中限定到 sandbox 模块路径。
func renderBuiltinToolEndpoint(sandboxID int64, spec ToolResourceSpec) string {
	return strings.ReplaceAll(strings.TrimSpace(spec.BuiltinEndpoint), "{sandbox_id}", ids.Format(sandboxID))
}

// GetSandbox 读取当前生命周期、冻结能力及可用的资源观测。
func (s *Service) GetSandbox(ctx context.Context, tenantID, sandboxID int64) (contracts.SandboxInfo, error) {
	sb, err := s.sandboxRecord(ctx, tenantID, sandboxID)
	if err != nil {
		return contracts.SandboxInfo{}, err
	}
	return s.sandboxInfo(ctx, sb)
}

func (s *Service) sandboxInfo(ctx context.Context, sb Sandbox) (contracts.SandboxInfo, error) {
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil {
		return contracts.SandboxInfo{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	tools, err := s.currentSandboxTools(ctx, sb, snapshot)
	if err != nil {
		return contracts.SandboxInfo{}, err
	}
	out := sandboxInfoFromModel(sb, snapshot, tools)
	out.Capabilities, err = s.sandboxCapabilitiesFromSnapshot(snapshot, tools)
	if err != nil {
		return contracts.SandboxInfo{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	if s.orchestrator != nil && shouldLoadLiveResourceUsage(sb) {
		usageCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ResourceUsageTimeoutSeconds))
		usage, err := s.orchestrator.ResourceUsage(usageCtx, sb)
		cancel()
		if err != nil {
			// 用量属于独立观测结果，未知明确为 null，不覆盖生命周期或伪装成零。
			logging.ErrorContext(ctx, "sandbox resource usage unavailable", apperr.ErrSandboxResourceUsageFailed.WithCause(err), slog.Int64("tenant_id", sb.TenantID), slog.Int64("sandbox_id", sb.ID))
		} else {
			out.ResourceUsage = &usage
		}
	}
	return out, nil
}

// verifiedCompositionSnapshot 严格解码沙箱的组合快照并核对摘要,是读取快照的唯一入口。
func verifiedCompositionSnapshot(sb Sandbox) (contracts.SandboxCompositionSnapshot, error) {
	var snapshot contracts.SandboxCompositionSnapshot
	if err := jsonvalue.DecodeKnownFields(sb.CompositionSnapshot, &snapshot); err != nil {
		return contracts.SandboxCompositionSnapshot{}, err
	}
	digest, err := contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		return contracts.SandboxCompositionSnapshot{}, fmt.Errorf("沙箱组合快照无效: %w", err)
	}
	if digest != sb.CompositionDigest || snapshot.Digest != sb.CompositionDigest {
		return contracts.SandboxCompositionSnapshot{}, fmt.Errorf("沙箱组合快照无效")
	}
	return snapshot, nil
}

// runtimeSnapshotForInstance 只解析已校验的冻结组合，拓扑实例化对编译快照幂等。
func runtimeSnapshotForInstance(snapshot contracts.SandboxCompositionSnapshot, instance string) (Runtime, RuntimeImage, error) {
	var frozen contracts.CompiledRuntimeSnapshot
	found := false
	for _, item := range snapshot.Runtimes {
		if item.InstanceCode == instance {
			if found {
				return Runtime{}, RuntimeImage{}, fmt.Errorf("运行时实例重复")
			}
			frozen = item
			found = true
		}
	}
	if !found || frozen.RuntimeID <= 0 || frozen.ImageID <= 0 || strings.TrimSpace(frozen.Code) == "" {
		return Runtime{}, RuntimeImage{}, fmt.Errorf("运行时实例未包含在快照中或身份不完整")
	}
	return runtimeFromSnapshot(frozen)
}

func runtimeFromSnapshot(frozen contracts.CompiledRuntimeSnapshot) (Runtime, RuntimeImage, error) {
	var adapter AdapterSpec
	if err := jsonvalue.DecodeKnownFields(frozen.AdapterSpec, &adapter); err != nil {
		return Runtime{}, RuntimeImage{}, err
	}
	return Runtime{
		ID: frozen.RuntimeID, Code: frozen.Code, Eco: frozen.Eco, ExecutionDigest: frozen.ExecutionDigest,
		AdapterLevel: frozen.AdapterLevel, CapabilityImpl: frozen.CapabilityImpl, PluginRef: frozen.PluginRef,
		AdapterSpec: MaterializeRuntimeTopology(frozen.InstanceCode, adapter),
	}, RuntimeImage{ID: frozen.ImageID, RuntimeID: frozen.RuntimeID, Version: frozen.ImageVersion, ImageURL: frozen.ImageURL, ExecutionDigest: frozen.ExecutionDigest}, nil
}

func (s *Service) workspaceForSandbox(sb Sandbox) (workspaceExecution, error) {
	w, err := s.workspaceSpecForSandbox(sb)
	if err != nil {
		return workspaceExecution{}, err
	}
	return w.execution()
}

func (s *Service) workspaceSpecForSandbox(sb Sandbox) (WorkspaceSpec, error) {
	snapshot, err := s.admittedCompositionSnapshot(sb)
	if err != nil {
		return WorkspaceSpec{}, err
	}
	return workspaceFromSnapshot(snapshot)
}

func (s *Service) admittedCompositionSnapshot(sb Sandbox) (contracts.SandboxCompositionSnapshot, error) {
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil {
		return contracts.SandboxCompositionSnapshot{}, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	if err := validateCompositionImageClosure(snapshot); err != nil {
		return contracts.SandboxCompositionSnapshot{}, err
	}
	if err := validateCompositionImageAdmission(s.cfg, snapshot.ImageClosure); err != nil {
		return contracts.SandboxCompositionSnapshot{}, err
	}
	return snapshot, nil
}

// admittedRuntimeSnapshot 复核冻结身份与准确版本自检，执行声明始终取冻结快照。
func admittedRuntimeSnapshot(ctx context.Context, tx TxStore, frozenRuntime Runtime, frozenImage RuntimeImage) (Runtime, RuntimeImage, error) {
	runtime, err := tx.GetRuntimeByID(ctx, frozenRuntime.ID)
	if err != nil {
		return Runtime{}, RuntimeImage{}, err
	}
	image, err := tx.GetRuntimeImageByID(ctx, frozenRuntime.ID, frozenImage.ID)
	if err != nil {
		return Runtime{}, RuntimeImage{}, err
	}
	if runtime.Code != frozenRuntime.Code || image.RuntimeID != frozenRuntime.ID || image.Version != frozenImage.Version || image.ImageURL != frozenImage.ImageURL {
		return Runtime{}, RuntimeImage{}, fmt.Errorf("运行时或镜像身份与冻结声明不符")
	}
	proof, err := tx.GetRuntimeVerification(ctx, frozenRuntime.ID, frozenImage.ID, frozenRuntime.ExecutionDigest)
	if err != nil {
		return Runtime{}, RuntimeImage{}, err
	}
	if proof.SelftestStatus != RuntimeSelftestPassed {
		return Runtime{}, RuntimeImage{}, fmt.Errorf("冻结镜像与执行契约尚未通过自检")
	}
	runtime.Eco = frozenRuntime.Eco
	runtime.ExecutionDigest = frozenRuntime.ExecutionDigest
	runtime.AdapterSpec = frozenRuntime.AdapterSpec
	runtime.AdapterLevel = frozenRuntime.AdapterLevel
	runtime.CapabilityImpl = frozenRuntime.CapabilityImpl
	runtime.PluginRef = frozenRuntime.PluginRef
	return runtime, image, nil
}

// shouldLoadLiveResourceUsage 判断当前状态是否存在稳定计算资源,避免创建/回收阶段把 metrics 暂无数据当成业务失败。
func shouldLoadLiveResourceUsage(sb Sandbox) bool {
	return sb.Status == SandboxStatusReady || sb.Status == SandboxStatusRunning || sb.Status == SandboxStatusPaused || sb.Status == SandboxStatusIdle
}
