package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/config"
)

type compositionCatalog struct {
	requirements    []CompositionRequirement
	spec            contracts.SandboxCompositionSpec
	runtimePlans    []RuntimePlan
	runtimeAdapters map[string]AdapterSpec
	selected        []contracts.CompositionComponentRef
	tools           map[string]Tool
}

// loadCompositionCatalog 在调用方事务中共用原目录、参数、兼容性和依赖展开规则。
// 场景访问边界由最终编译检查,连接预览不替题库或业务调用者选择访问配置。
func loadCompositionCatalog(ctx context.Context, tx TxStore, cfg config.SandboxConfig, spec contracts.SandboxCompositionSpec) (compositionCatalog, error) {
	runtimePlans := make([]RuntimePlan, 0, len(spec.Runtimes))
	runtimeAdapters := make(map[string]AdapterSpec, len(spec.Runtimes))
	runtimeCapabilities := make([]CapabilityConstraints, 0, len(spec.Runtimes))
	for _, ref := range spec.Runtimes {
		instance := ref.InstanceCode
		runtime, err := tx.GetRuntimeByCode(ctx, ref.Code)
		if err != nil {
			return compositionCatalog{}, apperr.ErrSandboxRuntimeNotFound.WithCause(err)
		}
		if runtime.Status != RuntimeStatusAvailable || runtime.SelftestStatus != RuntimeSelftestPassed {
			return compositionCatalog{}, fmt.Errorf("运行时 %s 尚未通过平台自检", runtime.Code)
		}
		if err := runtime.AdapterSpec.Capabilities.Normalize(); err != nil {
			return compositionCatalog{}, fmt.Errorf("运行时 %s 能力无效: %w", runtime.Code, err)
		}
		if err := validateComponentParams(ref.Params, runtime.AdapterSpec.Capabilities.ConfigSchema); err != nil {
			return compositionCatalog{}, fmt.Errorf("运行时 %s 参数无效: %w", runtime.Code, err)
		}
		image, err := tx.GetRuntimeImageByVersionForShare(ctx, runtime.ID, ref.ImageVersion)
		if err != nil {
			return compositionCatalog{}, apperr.ErrSandboxRuntimeImageNotFound.WithCause(err)
		}
		if image.SelftestStatus != RuntimeSelftestPassed || image.ExecutionDigest != runtime.ExecutionDigest {
			return compositionCatalog{}, apperr.ErrSandboxRuntimeUnavailable.WithCause(fmt.Errorf("运行时 %s 的镜像版本 %s 尚未通过当前执行契约自检", runtime.Code, image.Version))
		}
		if err := validateRuntimeImages(cfg, runtime, image); err != nil {
			return compositionCatalog{}, err
		}
		runtimePlans = append(runtimePlans, RuntimePlan{InstanceCode: instance, Runtime: runtime, Image: image})
		runtimeAdapters[instance] = runtime.AdapterSpec
		runtimeCapabilities = append(runtimeCapabilities, runtime.AdapterSpec.Capabilities)
	}

	if err := validateRuntimeIsolation(runtimePlans); err != nil {
		return compositionCatalog{}, err
	}
	aggregatedCapabilities := aggregateRuntimeCapabilities(runtimeCapabilities)
	tools, err := tx.ListTools(ctx)
	if err != nil {
		return compositionCatalog{}, err
	}
	toolByCode := make(map[string]Tool, len(tools))
	for _, item := range tools {
		if item.Status != ToolStatusAvailable || !item.ResourceSpec.imagesAdmitted(cfg) {
			continue
		}
		if err := item.ResourceSpec.Capabilities.Normalize(); err != nil {
			return compositionCatalog{}, fmt.Errorf("组件 %s 能力无效: %w", item.Code, err)
		}
		toolByCode[item.Code] = item
	}
	var selected []contracts.CompositionComponentRef
	selected = append(selected, spec.Infra...)
	selected = append(selected, spec.Tools...)
	explicitInfraCount := len(spec.Infra)
	selectedCodes := map[string]struct{}{}
	for _, ref := range selected {
		code := strings.TrimSpace(ref.Code)
		if code == "" {
			return compositionCatalog{}, fmt.Errorf("组合包含空组件编码")
		}
		if _, exists := selectedCodes[code]; exists {
			return compositionCatalog{}, fmt.Errorf("组件 %s 重复选择", code)
		}
		selectedCodes[code] = struct{}{}
	}
	runtimesByInstance := runtimeCapabilitiesByInstance(runtimePlans)
	providers := make(map[string][]string)
	for _, tool := range toolByCode {
		caps := tool.ResourceSpec.Capabilities
		if tool.Category != "infra" || strings.TrimSpace(caps.Placement) != "sandbox" {
			continue
		}
		for _, cap := range caps.Provides {
			providers[cap.Name+"@"+cap.Version] = append(providers[cap.Name+"@"+cap.Version], tool.Code)
		}
	}
	for cap, codes := range providers {
		slices.Sort(codes)
		providers[cap] = slices.Compact(codes)
	}
	var unresolved []CompositionRequirement
	expandDependencies := func(owner string, required []CapabilityRef) error {
		for _, capability := range required {
			if capabilityProvided(runtimesByInstance, selected, toolByCode, capability, owner) {
				continue
			}
			candidates := []string{}
			for _, code := range providers[capability.Name+"@"+capability.Version] {
				if _, alias := runtimeAdapters[code]; code != owner && !alias && providesCapability(toolByCode[code].ResourceSpec.Capabilities.Provides, capability) {
					candidates = append(candidates, code)
				}
			}
			if len(candidates) != 1 {
				unresolved = append(unresolved, CompositionRequirement{SourceComponent: owner, Capability: capability, Candidates: candidates})
				continue
			}
			provider := candidates[0]
			if err := validateComponentParams(nil, toolByCode[provider].ResourceSpec.Capabilities.ConfigSchema); err != nil {
				if _, ok := errors.AsType[*jsonschema.ValidationError](err); !ok {
					return err
				}
				unresolved = append(unresolved, CompositionRequirement{SourceComponent: owner, Capability: capability, Candidates: candidates})
				continue
			}
			selected = append(selected, contracts.CompositionComponentRef{Code: provider, Selection: "auto"})
		}
		return nil
	}
	for _, runtime := range runtimePlans {
		if err := expandDependencies(runtime.InstanceCode, runtime.Runtime.AdapterSpec.Capabilities.Requires); err != nil {
			return compositionCatalog{}, err
		}
	}
	for idx := 0; idx < len(selected); idx++ {
		ref := selected[idx]
		code := strings.TrimSpace(ref.Code)
		if _, exists := runtimeAdapters[code]; exists {
			return compositionCatalog{}, fmt.Errorf("组件 %s 与运行时实例别名重复", code)
		}
		selection := strings.TrimSpace(ref.Selection)
		if selection != "explicit" && selection != "auto" {
			return compositionCatalog{}, fmt.Errorf("组件 %s 的选择来源无效", code)
		}
		if idx < explicitInfraCount+len(spec.Tools) && selection != "explicit" {
			return compositionCatalog{}, fmt.Errorf("教师声明的组件 %s 必须标记为 explicit", code)
		}
		tool, ok := toolByCode[code]
		if !ok {
			return compositionCatalog{}, fmt.Errorf("组件 %s 不可用", code)
		}
		expectedCategory := "infra"
		if idx >= explicitInfraCount && idx < explicitInfraCount+len(spec.Tools) {
			expectedCategory = "tool"
		}
		if tool.Category != expectedCategory {
			return compositionCatalog{}, fmt.Errorf("组件 %s 的目录类别与声明位置不一致", code)
		}
		if strings.TrimSpace(tool.ResourceSpec.Capabilities.Placement) != "sandbox" {
			return compositionCatalog{}, fmt.Errorf("组件 %s 不能部署到沙箱", code)
		}
		if err := validateComponentParams(ref.Params, tool.ResourceSpec.Capabilities.ConfigSchema); err != nil {
			return compositionCatalog{}, fmt.Errorf("组件 %s 参数无效: %w", code, err)
		}
		if err := expandDependencies(code, tool.ResourceSpec.Capabilities.Requires); err != nil {
			return compositionCatalog{}, err
		}
	}
	// 唯一候选及其传递依赖可能同时满足先前有歧义的需求。
	requirements := slices.DeleteFunc(unresolved, func(need CompositionRequirement) bool {
		return capabilityProvided(runtimesByInstance, selected, toolByCode, need.Capability, need.SourceComponent)
	})
	if err := validateCompositionConflicts(aggregatedCapabilities, selected, toolByCode); err != nil {
		return compositionCatalog{}, err
	}
	if err := validateCapabilityCardinality(aggregatedCapabilities, selected, toolByCode); err != nil {
		return compositionCatalog{}, err
	}
	autoInfra := selected[explicitInfraCount+len(spec.Tools):]
	slices.SortFunc(autoInfra, func(a, b contracts.CompositionComponentRef) int { return strings.Compare(a.Code, b.Code) })
	spec.Infra = append(append([]contracts.CompositionComponentRef(nil), spec.Infra...), autoInfra...)
	spec.Tools = append([]contracts.CompositionComponentRef(nil), spec.Tools...)
	return compositionCatalog{requirements: requirements, spec: spec, runtimePlans: runtimePlans, runtimeAdapters: runtimeAdapters, selected: selected, tools: toolByCode}, nil
}
