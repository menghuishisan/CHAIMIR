package sandbox

import (
	"context"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
)

type chainRequestIdentity struct {
	TenantID  int64
	AccountID int64
	SourceRef string
	IsSystem  bool
}

func (id chainRequestIdentity) valid() bool {
	if id.IsSystem {
		return id.TenantID > 0 && id.AccountID == 0 && auth.ValidSourceRef(id.SourceRef)
	}
	return id.TenantID > 0 && id.AccountID > 0 && id.SourceRef == ""
}

type chainAction struct {
	operation       string
	runtimeInstance string
	payload         map[string]any
	target          string
}

func (s *Service) ChainDeploy(ctx context.Context, req contracts.SandboxChainDeployRequest) (map[string]any, error) {
	return s.runChainAction(ctx, chainRequestIdentity{TenantID: req.TenantID, SourceRef: req.SourceRef, IsSystem: true}, req.SandboxID, chainAction{
		operation: ChainOperationDeploy, runtimeInstance: req.RuntimeInstance, payload: req.Payload,
	})
}

func (s *Service) ChainSendTx(ctx context.Context, req contracts.SandboxChainTxRequest) (map[string]any, error) {
	return s.runChainAction(ctx, chainRequestIdentity{TenantID: req.TenantID, SourceRef: req.SourceRef, IsSystem: true}, req.SandboxID, chainAction{
		operation: ChainOperationTransaction, runtimeInstance: req.RuntimeInstance, payload: req.Payload,
	})
}

func (s *Service) ChainQuery(ctx context.Context, req contracts.SandboxChainQueryRequest) (map[string]any, error) {
	return s.runChainAction(ctx, chainRequestIdentity{TenantID: req.TenantID, SourceRef: req.SourceRef, IsSystem: true}, req.SandboxID, chainAction{
		operation: ChainOperationQuery, runtimeInstance: req.RuntimeInstance, target: req.Target,
	})
}

func (s *Service) runChainAction(ctx context.Context, id chainRequestIdentity, sandboxID int64, action chainAction) (map[string]any, error) {
	valid := id.valid() && sandboxID > 0 && strings.TrimSpace(action.runtimeInstance) != ""
	switch action.operation {
	case ChainOperationDeploy:
		if !valid || len(action.payload) == 0 {
			return nil, apperr.ErrSandboxDeployRequestInvalid
		}
	case ChainOperationTransaction:
		if !valid || len(action.payload) == 0 {
			return nil, apperr.ErrSandboxTxRequestInvalid
		}
	case ChainOperationQuery:
		if !valid || strings.TrimSpace(action.target) == "" {
			return nil, apperr.ErrSandboxContractRequestInvalid
		}
	default:
		return nil, apperr.ErrSandboxCapabilityUnavailable
	}
	if !id.IsSystem {
		sb, err := s.sandboxForOwner(ctx, id.TenantID, id.AccountID, sandboxID)
		if err != nil {
			return nil, err
		}
		// 事务内同时复核模块检查所依据的来源和当前成员资格。
		id.SourceRef = sb.SourceRef
	}
	var out map[string]any
	execute := func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapability(ctx, tx, id, sandboxID, action.runtimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, action.operation); err != nil {
			return err
		}
		if _, err := activateSandbox(ctx, tx, sb, id.AccountID); err != nil {
			return err
		}
		switch action.operation {
		case ChainOperationDeploy:
			out, err = cap.Deploy(ctx, sb, runtime, action.payload)
		case ChainOperationTransaction:
			out, err = cap.SendTx(ctx, sb, runtime, action.payload)
		case ChainOperationQuery:
			out, err = cap.Query(ctx, sb, runtime, action.target)
		}
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	}
	var err error
	if action.operation == ChainOperationQuery {
		err = s.store.TenantTx(ctx, id.TenantID, execute)
	} else {
		err = s.withSandboxChainLock(ctx, id.TenantID, sandboxID, execute)
	}
	return out, err
}

// runtimeForSandboxInstance 从不可变组合快照选择指定运行时实例,并恢复编译后的适配器。
func (s *Service) runtimeForSandboxInstance(ctx context.Context, tx TxStore, sb Sandbox, instanceCode string) (Runtime, error) {
	instanceCode = strings.TrimSpace(instanceCode)
	if instanceCode == "" {
		return Runtime{}, apperr.ErrSandboxContractRequestInvalid
	}
	snapshot, err := s.admittedCompositionSnapshot(sb)
	if err != nil {
		return Runtime{}, err
	}
	frozenRuntime, frozenImage, err := runtimeSnapshotForInstance(snapshot, instanceCode)
	if err != nil {
		return Runtime{}, apperr.ErrSandboxCapabilityUnavailable.WithCause(err)
	}
	runtime, _, err := admittedRuntimeSnapshot(ctx, tx, frozenRuntime, frozenImage)
	if err != nil {
		return Runtime{}, apperr.ErrSandboxCapabilityUnavailable.WithCause(err)
	}
	return runtime, nil
}

// ChainReset 调用统一链重置能力。
func (s *Service) ChainReset(ctx context.Context, req contracts.SandboxChainResetRequest) error {
	id := chainRequestIdentity{TenantID: req.TenantID, SourceRef: req.SourceRef, IsSystem: true}
	if !id.valid() || req.SandboxID <= 0 || strings.TrimSpace(req.RuntimeInstance) == "" {
		return apperr.ErrSandboxContractRequestInvalid
	}
	return s.withSandboxChainLock(ctx, req.TenantID, req.SandboxID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapability(ctx, tx, id, req.SandboxID, req.RuntimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, chainOperationReset); err != nil {
			return err
		}
		instance := strings.TrimSpace(req.RuntimeInstance)
		plan := CreateSandboxPlan{Sandbox: sb, Runtimes: []RuntimePlan{{InstanceCode: instance, Runtime: runtime}}}
		if strings.TrimSpace(runtime.AdapterSpec.CapabilityCommands.ResetStrategy) == "recreate_runtime" {
			var snapshot contracts.SandboxCompositionSnapshot
			snapshot, err = verifiedCompositionSnapshot(sb)
			if err != nil {
				return apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
			}
			plan, err = s.loadPreparedSnapshotPlan(ctx, tx, snapshot)
			if err != nil {
				return err
			}
			plan.Sandbox = sb
		}
		if _, err := activateSandbox(ctx, tx, sb, 0); err != nil {
			return err
		}
		if err := s.resetRuntimeForPlan(ctx, plan, instance, cap); err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
}

// withSandboxChainLock 持有数据库事务级 advisory lock,覆盖真实插件调用的整个生命周期。
func (s *Service) withSandboxChainLock(ctx context.Context, tenantID, sandboxID int64, fn func(context.Context, TxStore) error) error {
	return s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockSandboxChain(ctx, tenantID, sandboxID); err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return fn(ctx, tx)
	})
}

// chainCapability 查询沙箱运行时并解析链能力实现器。
func (s *Service) chainCapability(ctx context.Context, tx TxStore, id chainRequestIdentity, sandboxID int64, runtimeInstance string) (Sandbox, Runtime, chainCapabilityHandler, error) {
	sb, err := tx.GetSandbox(ctx, id.TenantID, sandboxID)
	if err != nil {
		return Sandbox{}, Runtime{}, nil, apperr.ErrSandboxNotFound.WithCause(err)
	}
	if sb.SourceRef != strings.TrimSpace(id.SourceRef) || (!id.IsSystem && !sandboxAccountAuthorized(sb, id.AccountID)) {
		return Sandbox{}, Runtime{}, nil, apperr.ErrSandboxOwnershipInvalid
	}
	if !sandboxExecAllowed(sb) {
		return Sandbox{}, Runtime{}, nil, apperr.ErrSandboxStateInvalid
	}
	runtime, err := s.runtimeForSandboxInstance(ctx, tx, sb, runtimeInstance)
	if err != nil {
		return Sandbox{}, Runtime{}, nil, err
	}
	cap, err := s.resolveCapability(runtime)
	if err != nil {
		return Sandbox{}, Runtime{}, nil, err
	}
	return sb, runtime, cap, nil
}

func (s *Service) markSandboxExecutionActive(ctx context.Context, sb Sandbox, accountID int64) error {
	return s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		_, err := activateSandbox(ctx, tx, sb, accountID)
		return err
	})
}

func activateSandbox(ctx context.Context, tx TxStore, sb Sandbox, accountID int64) (int64, error) {
	if !sandboxExecAllowed(sb) {
		return 0, apperr.ErrSandboxStateInvalid
	}
	return tx.MarkSandboxActive(ctx, sb, accountID, 0)
}

// sandboxCapabilitiesFromSnapshot 按工作区归属和命名实例投影能力，不合并不同实例的执行入口。
func (s *Service) sandboxCapabilitiesFromSnapshot(snapshot contracts.SandboxCompositionSnapshot, tools []SandboxTool) (contracts.SandboxCapabilities, error) {
	workspace, err := workspaceFromSnapshot(snapshot)
	if err != nil {
		return contracts.SandboxCapabilities{}, err
	}
	ops := workspace.Workload.Ops
	out := contracts.SandboxCapabilities{
		FileWorkspace:   len(ops.ReadFile) > 0 && len(ops.WriteFile) > 0 && len(ops.ListFiles) > 0 && len(ops.PackTar) > 0,
		Terminal:        len(ops.Terminal) > 0,
		ChainOperations: map[string][]string{},
	}
	for _, tool := range tools {
		if tool.Kind == SandboxToolKindCommand {
			out.CommandTools = true
			break
		}
	}
	for _, frozen := range snapshot.Runtimes {
		runtime, _, err := runtimeSnapshotForInstance(snapshot, frozen.InstanceCode)
		if err != nil {
			return contracts.SandboxCapabilities{}, err
		}
		if operations := s.capabilities.runtimeChainOperations(runtime); len(operations) > 0 {
			out.ChainOperations[frozen.InstanceCode] = operations
		}
	}
	return out, nil
}

func (r chainCapabilityRegistry) runtimeChainOperations(runtime Runtime) []string {
	if _, err := r.lookup(runtime); err != nil {
		return []string{}
	}
	out := []string{}
	for _, action := range []string{ChainOperationDeploy, ChainOperationTransaction, ChainOperationQuery} {
		if ensureRuntimeAction(runtime, action) == nil {
			out = append(out, action)
		}
	}
	return out
}

// resolveCapability 只从服务端注册表解析 L2/L3 能力,禁止按 plugin_ref 动态加载任意代码。
func (s *Service) resolveCapability(runtime Runtime) (chainCapabilityHandler, error) {
	factory, err := s.capabilities.lookup(runtime)
	if err != nil {
		return nil, err
	}
	return factory(s.orchestrator), nil
}

// Factories let catalog compilation check registration without constructing execution handlers.
type chainCapabilityFactory func(Orchestrator) chainCapabilityHandler

type chainCapabilityRegistry map[chainCapabilityKey]chainCapabilityFactory

func builtInChainCapabilities() chainCapabilityRegistry {
	return chainCapabilityRegistry{
		{level: RuntimeAdapterLevelStandard, ref: BuiltinExecCapability}: func(orchestrator Orchestrator) chainCapabilityHandler {
			return execChainCapability{orchestrator: orchestrator}
		},
	}
}

func (r chainCapabilityRegistry) lookup(runtime Runtime) (chainCapabilityFactory, error) {
	key := runtimeCapabilityKey(runtime.AdapterLevel, runtime.CapabilityImpl, runtime.PluginRef)
	factory := r[key]
	if key.ref == "" || factory == nil {
		return nil, apperr.ErrSandboxCapabilityUnavailable
	}
	return factory, nil
}

type chainCapabilityKey struct {
	level int16
	ref   string
}

func runtimeCapabilityKey(level int16, implementation, plugin string) chainCapabilityKey {
	switch level {
	case RuntimeAdapterLevelStandard:
		return chainCapabilityKey{level: level, ref: strings.TrimSpace(implementation)}
	case RuntimeAdapterLevelPlugin:
		return chainCapabilityKey{level: level, ref: strings.TrimSpace(plugin)}
	default:
		return chainCapabilityKey{}
	}
}

// ensureRuntimeAction enforces the runtime's declared native action boundary before invoking a capability.
func ensureRuntimeAction(runtime Runtime, action string) error {
	if runtime.AdapterLevel == RuntimeAdapterLevelPlugin {
		return nil
	}
	var command []string
	switch action {
	case ChainOperationDeploy:
		command = runtime.AdapterSpec.CapabilityCommands.Deploy.Command
	case ChainOperationTransaction:
		command = runtime.AdapterSpec.CapabilityCommands.Tx.Command
	case chainOperationReset:
		if runtime.AdapterSpec.CapabilityCommands.ResetStrategy == "recreate_runtime" {
			return nil
		}
		command = runtime.AdapterSpec.CapabilityCommands.Reset.Command
	case ChainOperationQuery:
		command = runtime.AdapterSpec.CapabilityCommands.Query.Command
	default:
		return apperr.ErrSandboxCapabilityUnavailable
	}
	if len(command) == 0 {
		return apperr.ErrSandboxCapabilityUnavailable
	}
	return nil
}
