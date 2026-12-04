package sandbox

import (
	"context"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/pkg/apperr"
)

// ChainDeploy 调用统一链部署能力。
func (s *Service) ChainDeploy(ctx context.Context, req contracts.SandboxChainDeployRequest) (map[string]any, error) {
	if req.TenantID <= 0 || req.SandboxID <= 0 || strings.TrimSpace(req.RuntimeInstance) == "" || len(req.Payload) == 0 || !validSourceRef(req.SourceRef) {
		return nil, apperr.ErrSandboxDeployRequestInvalid
	}
	var out map[string]any
	err := s.withSandboxChainLock(ctx, req.TenantID, req.SandboxID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapability(ctx, tx, req.TenantID, req.SandboxID, req.SourceRef, req.RuntimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, ChainOperationDeploy); err != nil {
			return err
		}
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
			return err
		}
		out, err = cap.Deploy(ctx, sb, runtime, req.Payload)
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
	return out, err
}

// runtimeForSandboxInstance 从不可变组合快照选择指定运行时实例,并恢复编译后的适配器。
func (s *Service) runtimeForSandboxInstance(ctx context.Context, tx TxStore, sb Sandbox, instanceCode string) (Runtime, error) {
	instanceCode = strings.TrimSpace(instanceCode)
	if instanceCode == "" {
		return Runtime{}, apperr.ErrSandboxContractRequestInvalid
	}
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil {
		return Runtime{}, apperr.ErrSandboxCapabilityUnavailable.WithCause(err)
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

// ChainSendTx 调用统一链交易能力。
func (s *Service) ChainSendTx(ctx context.Context, req contracts.SandboxChainTxRequest) (map[string]any, error) {
	if req.TenantID <= 0 || req.SandboxID <= 0 || strings.TrimSpace(req.RuntimeInstance) == "" || len(req.Payload) == 0 || !validSourceRef(req.SourceRef) {
		return nil, apperr.ErrSandboxTxRequestInvalid
	}
	var out map[string]any
	err := s.withSandboxChainLock(ctx, req.TenantID, req.SandboxID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapability(ctx, tx, req.TenantID, req.SandboxID, req.SourceRef, req.RuntimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, ChainOperationTransaction); err != nil {
			return err
		}
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
			return err
		}
		out, err = cap.SendTx(ctx, sb, runtime, req.Payload)
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
	return out, err
}

// ChainQuery 调用统一链查询能力。
func (s *Service) ChainQuery(ctx context.Context, req contracts.SandboxChainQueryRequest) (map[string]any, error) {
	if req.TenantID <= 0 || req.SandboxID <= 0 || strings.TrimSpace(req.RuntimeInstance) == "" || req.Target == "" || !validSourceRef(req.SourceRef) {
		return nil, apperr.ErrSandboxContractRequestInvalid
	}
	var out map[string]any
	err := s.store.TenantTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapability(ctx, tx, req.TenantID, req.SandboxID, req.SourceRef, req.RuntimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, ChainOperationQuery); err != nil {
			return err
		}
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
			return err
		}
		out, err = cap.Query(ctx, sb, runtime, req.Target)
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
	return out, err
}

// ChainReset 调用统一链重置能力。
func (s *Service) ChainReset(ctx context.Context, req contracts.SandboxChainResetRequest) error {
	if req.TenantID <= 0 || req.SandboxID <= 0 || strings.TrimSpace(req.RuntimeInstance) == "" || !validSourceRef(req.SourceRef) {
		return apperr.ErrSandboxContractRequestInvalid
	}
	return s.withSandboxChainLock(ctx, req.TenantID, req.SandboxID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapability(ctx, tx, req.TenantID, req.SandboxID, req.SourceRef, req.RuntimeInstance)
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
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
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

// ChainDeployForOwner 校验用户归属后调用统一链部署能力,供用户工作台使用。
func (s *Service) ChainDeployForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, runtimeInstance string, payload map[string]any) (map[string]any, error) {
	if tenantID <= 0 || accountID <= 0 || sandboxID <= 0 || strings.TrimSpace(runtimeInstance) == "" || len(payload) == 0 {
		return nil, apperr.ErrSandboxDeployRequestInvalid
	}
	if _, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID); err != nil {
		return nil, err
	}

	var out map[string]any
	err := s.withSandboxChainLock(ctx, tenantID, sandboxID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapabilityForOwner(ctx, tx, tenantID, accountID, sandboxID, runtimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, ChainOperationDeploy); err != nil {
			return err
		}
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
			return err
		}
		out, err = cap.Deploy(ctx, sb, runtime, payload)
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
	return out, err
}

// ChainSendTxForOwner 校验用户归属后调用统一链交易能力,避免工具容器直连链节点。
func (s *Service) ChainSendTxForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, runtimeInstance string, payload map[string]any) (map[string]any, error) {
	if tenantID <= 0 || accountID <= 0 || sandboxID <= 0 || strings.TrimSpace(runtimeInstance) == "" || len(payload) == 0 {
		return nil, apperr.ErrSandboxTxRequestInvalid
	}
	if _, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID); err != nil {
		return nil, err
	}

	var out map[string]any
	err := s.withSandboxChainLock(ctx, tenantID, sandboxID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapabilityForOwner(ctx, tx, tenantID, accountID, sandboxID, runtimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, ChainOperationTransaction); err != nil {
			return err
		}
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
			return err
		}
		out, err = cap.SendTx(ctx, sb, runtime, payload)
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
	return out, err
}

// ChainQueryForOwner 校验用户归属后调用统一链查询能力,返回前由能力实现负责结果脱敏。
func (s *Service) ChainQueryForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, runtimeInstance, target string) (map[string]any, error) {
	if tenantID <= 0 || accountID <= 0 || sandboxID <= 0 || strings.TrimSpace(runtimeInstance) == "" || target == "" {
		return nil, apperr.ErrSandboxContractRequestInvalid
	}
	if _, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID); err != nil {
		return nil, err
	}

	var out map[string]any
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		sb, runtime, cap, err := s.chainCapabilityForOwner(ctx, tx, tenantID, accountID, sandboxID, runtimeInstance)
		if err != nil {
			return err
		}
		if err := ensureRuntimeAction(runtime, ChainOperationQuery); err != nil {
			return err
		}
		if err := markSandboxExecutionActiveTx(ctx, tx, sb); err != nil {
			return err
		}
		out, err = cap.Query(ctx, sb, runtime, target)
		if err != nil {
			return apperr.ErrSandboxChainFailed.WithCause(err)
		}
		return nil
	})
	return out, err
}

// chainCapability 查询沙箱运行时并解析链能力实现器。
func (s *Service) chainCapability(ctx context.Context, tx TxStore, tenantID, sandboxID int64, sourceRef, runtimeInstance string) (Sandbox, Runtime, chainCapabilityHandler, error) {
	sb, err := tx.GetSandbox(ctx, tenantID, sandboxID)
	if err != nil {
		return Sandbox{}, Runtime{}, nil, apperr.ErrSandboxNotFound.WithCause(err)
	}
	if sb.SourceRef != strings.TrimSpace(sourceRef) {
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

// chainCapabilityForOwner 查询用户自己的沙箱运行时并解析链能力实现器。
func (s *Service) chainCapabilityForOwner(ctx context.Context, tx TxStore, tenantID, accountID, sandboxID int64, runtimeInstance string) (Sandbox, Runtime, chainCapabilityHandler, error) {
	sb, err := tx.GetSandbox(ctx, tenantID, sandboxID)
	if err != nil {
		return Sandbox{}, Runtime{}, nil, apperr.ErrSandboxNotFound.WithCause(err)
	}
	if !sandboxAccountAuthorized(sb, accountID) {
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

// markSandboxExecutionActive 记录链能力调用活跃度,并把 ready/idle 沙箱切回 running。
func (s *Service) markSandboxExecutionActive(ctx context.Context, sb Sandbox) error {
	return s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		return markSandboxExecutionActiveTx(ctx, tx, sb)
	})
}

func markSandboxExecutionActiveTx(ctx context.Context, tx TxStore, sb Sandbox) error {
	if !sandboxExecAllowed(sb) {
		return apperr.ErrSandboxStateInvalid
	}
	if _, err := tx.MarkSandboxActive(ctx, sb.TenantID, sb.ID); err != nil {
		return apperr.ErrSandboxStatePersistFailed.WithCause(err)
	}
	return nil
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
