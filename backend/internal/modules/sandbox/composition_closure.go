package sandbox

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/apperr"
	"chaimir/pkg/jsonvalue"
)

// BuildImageClosure 从已冻结的工作负载投影镜像闭包。目录准入和快照登记归调用方。
func BuildImageClosure(snapshot contracts.SandboxCompositionSnapshot) ([]contracts.ImageClosureItem, error) {
	closure := make([]contracts.ImageClosureItem, 0, len(snapshot.Runtimes)+len(snapshot.Components))
	seen := map[string]struct{}{}
	add := func(category, code string, component workload.ComponentSpec, imageURL, version string) error {
		if component.PrepullHold && category != "workspace" {
			return fmt.Errorf("组件 %s/%s 无权提供工作区常驻容器", category, code)
		}
		url := strings.TrimSpace(imageURL)
		if url == "" {
			url = strings.TrimSpace(component.ImageURL)
		}
		if url == "" {
			return nil
		}
		item := contracts.ImageClosureItem{Category: category, Code: code, ImageURL: url, Version: strings.TrimSpace(version), PrepullCommand: append([]string(nil), component.PrepullCommand...), PrepullHold: component.PrepullHold}
		for _, mount := range component.EphemeralMounts {
			item.EphemeralMounts = append(item.EphemeralMounts, contracts.ImageClosureMount{Name: mount.Name, MountPath: mount.MountPath})
		}
		keyBytes, err := json.Marshal(struct {
			URL             string
			Command         []string
			Hold            bool
			EphemeralMounts []contracts.ImageClosureMount
		}{item.ImageURL, item.PrepullCommand, item.PrepullHold, item.EphemeralMounts})
		if err != nil {
			return fmt.Errorf("镜像闭包去重身份编码失败: %w", err)
		}
		if _, ok := seen[string(keyBytes)]; ok {
			return nil
		}
		seen[string(keyBytes)] = struct{}{}
		if item.Version == "" {
			item.Version = workload.ImageDisplayVersion(url)
		}
		closure = append(closure, item)
		return nil
	}
	workspace, err := workspaceFromSnapshot(snapshot)
	if err != nil {
		return nil, err
	}
	for _, component := range append(append([]workload.ComponentSpec(nil), workspace.Workload.Containers...), workspace.Archive) {
		if err := add("workspace", component.Name, component, "", ""); err != nil {
			return nil, err
		}
	}
	// 去重保留首个来源。快照摘要允许重排实例和组件，来源也必须保持稳定。
	runtimes := slices.Clone(snapshot.Runtimes)
	slices.SortFunc(runtimes, func(a, b contracts.CompiledRuntimeSnapshot) int { return cmp.Compare(a.InstanceCode, b.InstanceCode) })
	for _, runtime := range runtimes {
		var adapter AdapterSpec
		if err := jsonvalue.DecodeKnownFields(runtime.AdapterSpec, &adapter); err != nil {
			return nil, fmt.Errorf("运行时 %s 适配器快照无效: %w", runtime.InstanceCode, err)
		}
		prefix := runtime.InstanceCode + "/"
		if err := add("runtime", prefix+runtime.Code, adapter.RuntimeContainer, runtime.ImageURL, runtime.ImageVersion); err != nil {
			return nil, err
		}
		for _, component := range adapter.InfraSidecars {
			if err := add("runtime", prefix+component.Name, component, "", ""); err != nil {
				return nil, err
			}
		}
		for _, pod := range adapter.Pods {
			for _, component := range pod.InitContainers {
				if err := add("runtime", prefix+pod.Name+"/init/"+component.Name, component, "", ""); err != nil {
					return nil, err
				}
			}
			for _, component := range pod.Containers {
				if podContainerIsReferenceOnly(component) {
					continue
				}
				if err := add("runtime", prefix+pod.Name+"/"+component.Name, component, "", ""); err != nil {
					return nil, err
				}
			}
		}
	}
	components := slices.Clone(snapshot.Components)
	slices.SortFunc(components, func(a, b contracts.CompiledComponentSnapshot) int {
		return cmp.Or(cmp.Compare(a.Category, b.Category), cmp.Compare(a.Code, b.Code))
	})
	for _, component := range components {
		var resource ToolResourceSpec
		if err := jsonvalue.DecodeKnownFields(component.ResourceSpec, &resource); err != nil {
			return nil, fmt.Errorf("组件 %s 工作负载快照无效: %w", component.Code, err)
		}
		if component.Category != "tool" && component.Category != "infra" {
			return nil, fmt.Errorf("组件 %s 类别无效", component.Code)
		}
		for _, item := range resource.Components {
			if err := add(component.Category, component.Code, item, "", ""); err != nil {
				return nil, err
			}
		}
	}
	snapshot.PrivateSidecars = slices.Clone(snapshot.PrivateSidecars)
	slices.SortFunc(snapshot.PrivateSidecars, func(a, b contracts.SandboxPrivateSidecarSpec) int { return cmp.Compare(a.Name, b.Name) })
	snapshot.ImageClosure = closure
	if err := contracts.AppendPrivateSidecarImageClosure(&snapshot); err != nil {
		return nil, err
	}
	return snapshot.ImageClosure, nil
}

func validateCompositionImageClosure(snapshot contracts.SandboxCompositionSnapshot) error {
	closure, err := BuildImageClosure(snapshot)
	if err != nil {
		return apperr.ErrSandboxImageAttestationInvalid.WithCause(err)
	}
	if !contracts.EqualImageClosure(closure, snapshot.ImageClosure) {
		return apperr.ErrSandboxImageAttestationInvalid.WithCause(fmt.Errorf("组合镜像闭包与冻结工作负载不一致"))
	}
	return nil
}

func validateCompositionImageAdmission(cfg config.SandboxConfig, closure []contracts.ImageClosureItem) error {
	if len(closure) == 0 {
		return apperr.ErrSandboxImageAttestationInvalid.WithCause(fmt.Errorf("冻结组合缺少镜像闭包"))
	}
	if item, found := firstUnadmittedImage(cfg, closure); found {
		return apperr.ErrSandboxImageAttestationInvalid.WithCause(fmt.Errorf("组件 %s/%s 的冻结镜像未准入: %s", item.Category, item.Code, item.ImageURL))
	}
	return nil
}

func firstUnadmittedImage(cfg config.SandboxConfig, closure []contracts.ImageClosureItem) (contracts.ImageClosureItem, bool) {
	for _, item := range closure {
		if cfg.AttestedDigest(item.ImageURL) == "" {
			return item, true
		}
	}
	return contracts.ImageClosureItem{}, false
}
