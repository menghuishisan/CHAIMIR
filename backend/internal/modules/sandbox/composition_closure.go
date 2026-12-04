package sandbox

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/workload"
)

// BuildImageClosure 从已冻结的工作负载投影镜像闭包。目录准入和快照登记归调用方。
func BuildImageClosure(snapshot contracts.SandboxCompositionSnapshot) ([]contracts.ImageClosureItem, error) {
	closure := make([]contracts.ImageClosureItem, 0, len(snapshot.Runtimes)+len(snapshot.Components))
	seen := map[string]struct{}{}
	var invalidHold string
	add := func(category, code string, component workload.ComponentSpec, imageURL, version string) {
		if component.PrepullHold && category != "workspace" {
			invalidHold = category + "/" + code
			return
		}
		url := strings.TrimSpace(imageURL)
		if url == "" {
			url = strings.TrimSpace(component.ImageURL)
		}
		if url == "" {
			return
		}
		item := contracts.ImageClosureItem{Category: category, Code: code, ImageURL: url, Version: strings.TrimSpace(version), PrepullCommand: append([]string(nil), component.PrepullCommand...), PrepullHold: component.PrepullHold}
		for _, mount := range component.EphemeralMounts {
			item.EphemeralMounts = append(item.EphemeralMounts, contracts.ImageClosureMount{Name: mount.Name, MountPath: mount.MountPath})
		}
		keyBytes, _ := json.Marshal(struct {
			URL             string
			Command         []string
			Hold            bool
			EphemeralMounts []contracts.ImageClosureMount
		}{item.ImageURL, item.PrepullCommand, item.PrepullHold, item.EphemeralMounts})
		if _, ok := seen[string(keyBytes)]; ok {
			return
		}
		seen[string(keyBytes)] = struct{}{}
		if item.Version == "" {
			item.Version = workload.ImageDisplayVersion(url)
		}
		closure = append(closure, item)
	}
	workspace, err := workspaceFromSnapshot(snapshot)
	if err != nil {
		return nil, err
	}
	for _, component := range append(append([]workload.ComponentSpec(nil), workspace.Workload.Containers...), workspace.Archive) {
		add("workspace", component.Name, component, "", "")
	}
	// 去重保留首个来源。快照摘要允许重排实例和组件，来源也必须保持稳定。
	runtimes := slices.Clone(snapshot.Runtimes)
	slices.SortFunc(runtimes, func(a, b contracts.CompiledRuntimeSnapshot) int { return cmp.Compare(a.InstanceCode, b.InstanceCode) })
	for _, runtime := range runtimes {
		var adapter AdapterSpec
		if err := jsonx.DecodeStrictKnownFields(runtime.AdapterSpec, &adapter); err != nil {
			return nil, fmt.Errorf("运行时 %s 适配器快照无效: %w", runtime.InstanceCode, err)
		}
		prefix := runtime.InstanceCode + "/"
		add("runtime", prefix+runtime.Code, adapter.RuntimeContainer, runtime.ImageURL, runtime.ImageVersion)
		for _, component := range adapter.InfraSidecars {
			add("runtime", prefix+component.Name, component, "", "")
		}
		for _, pod := range adapter.Pods {
			for _, component := range pod.InitContainers {
				add("runtime", prefix+pod.Name+"/init/"+component.Name, component, "", "")
			}
			for _, component := range pod.Containers {
				add("runtime", prefix+pod.Name+"/"+component.Name, component, "", "")
			}
		}
	}
	components := slices.Clone(snapshot.Components)
	slices.SortFunc(components, func(a, b contracts.CompiledComponentSnapshot) int {
		return cmp.Or(cmp.Compare(a.Category, b.Category), cmp.Compare(a.Code, b.Code))
	})
	for _, component := range components {
		var resource ToolResourceSpec
		if err := jsonx.DecodeStrictKnownFields(component.ResourceSpec, &resource); err != nil {
			return nil, fmt.Errorf("组件 %s 工作负载快照无效: %w", component.Code, err)
		}
		if component.Category != "tool" && component.Category != "infra" {
			return nil, fmt.Errorf("组件 %s 类别无效", component.Code)
		}
		for _, item := range resource.Components {
			add(component.Category, component.Code, item, "", "")
		}
	}
	if invalidHold != "" {
		return nil, fmt.Errorf("组件 %s 无权提供工作区常驻容器", invalidHold)
	}
	snapshot.PrivateSidecars = slices.Clone(snapshot.PrivateSidecars)
	slices.SortFunc(snapshot.PrivateSidecars, func(a, b contracts.SandboxPrivateSidecarSpec) int { return cmp.Compare(a.Name, b.Name) })
	snapshot.ImageClosure = closure
	if err := contracts.AppendPrivateSidecarImageClosure(&snapshot); err != nil {
		return nil, err
	}
	return snapshot.ImageClosure, nil
}
