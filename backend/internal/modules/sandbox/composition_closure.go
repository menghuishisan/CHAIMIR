package sandbox

import (
	"encoding/json"
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/workload"
)

// imageClosureForSnapshot derives the immutable image closure from the frozen workload snapshot.
// Callers own catalog admission and snapshot digesting.
func imageClosureForSnapshot(snapshot contracts.SandboxCompositionSnapshot) ([]contracts.ImageClosureItem, error) {
	closure := make([]contracts.ImageClosureItem, 0, len(snapshot.Runtimes)+len(snapshot.Components))
	seen := map[string]struct{}{}
	add := func(category, code string, component workload.ComponentSpec, imageURL, version string) {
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
	for _, runtime := range snapshot.Runtimes {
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
	for _, component := range snapshot.Components {
		var resource ToolResourceSpec
		if err := jsonx.DecodeStrictKnownFields(component.ResourceSpec, &resource); err != nil {
			return nil, fmt.Errorf("组件 %s 工作负载快照无效: %w", component.Code, err)
		}
		for _, item := range resource.Components {
			add(component.Category, component.Code, item, "", "")
		}
	}
	withClosure := snapshot
	withClosure.ImageClosure = closure
	if err := contracts.AppendPrivateSidecarImageClosure(&withClosure); err != nil {
		return nil, err
	}
	return withClosure.ImageClosure, nil
}
