// platform_catalog_runtime 定义平台目录使用的声明式运行时插件适配器。
package main

import (
	"fmt"
	"strings"

	"chaimir/internal/modules/sandbox"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/workload"
)

// genericRuntimeAdapterSpec 从 runtime manifest 生成统一的可执行适配器。
// 运行时镜像自己提供链能力 helper;平台只声明平台私有工作区 sidecar,
// 不把教师可选工具或 base/chain-tools 伪装成链适配器。
func genericRuntimeAdapterSpec(manifest platformRuntimeManifest, runtimeImageURL, archiveImageURL string, cfg config.SandboxConfig) (map[string]any, error) {
	if strings.TrimSpace(runtimeImageURL) == "" || strings.TrimSpace(archiveImageURL) == "" {
		return nil, fmt.Errorf("运行时、工作区和私有归档镜像地址不能为空")
	}
	selftest, err := platformManifestSelftestCommand(manifest.Selftest)
	if err != nil {
		return nil, err
	}
	if len(selftest) == 0 {
		return nil, fmt.Errorf("运行时必须声明 selftest.commands")
	}
	ports := make([]workload.PortSpec, 0, len(manifest.Ports))
	for _, port := range manifest.Ports {
		if strings.TrimSpace(port.Name) == "" || port.ContainerPort <= 0 {
			return nil, fmt.Errorf("运行时端口声明无效")
		}
		protocol := defaultProtocol(port.Protocol)
		ports = append(ports, workload.PortSpec{Name: port.Name, ContainerPort: port.ContainerPort, ServicePort: port.ContainerPort, Protocol: protocol})
	}
	if len(ports) == 0 {
		return nil, fmt.Errorf("运行时必须声明至少一个端口")
	}
	if manifest.Runtime.AdapterLevel == sandbox.RuntimeAdapterLevelHosted && !workload.ValidCommand(manifest.Runtime.ProtocolSelftest.Command) {
		return nil, fmt.Errorf("L1 runtime must declare runtime.protocol_selftest.command")
	}
	if manifest.Runtime.AdapterLevel != sandbox.RuntimeAdapterLevelHosted && len(manifest.Runtime.ProtocolSelftest.Command) != 0 {
		return nil, fmt.Errorf("runtime.protocol_selftest.command is only valid for L1 runtimes")
	}
	nativeHelper := strings.TrimSpace(manifest.Runtime.Native.Helper)
	nativeProfile := strings.TrimSpace(manifest.Runtime.Native.Profile)
	nativeTarget := strings.TrimSpace(manifest.Runtime.Native.ExecTarget)
	resetStrategy := strings.TrimSpace(manifest.Runtime.Native.ResetStrategy)
	if nativeHelper != "" || nativeProfile != "" || nativeTarget != "" || resetStrategy != "" || len(manifest.Runtime.Native.Actions) != 0 {
		if nativeHelper == "" || nativeProfile == "" || nativeTarget == "" {
			return nil, fmt.Errorf("运行时 native helper/profile/exec_target 必须同时声明")
		}
		if !workload.ValidNonShellCommand([]string{nativeHelper}) {
			return nil, fmt.Errorf("运行时 native helper 必须是受控可执行路径")
		}
		if !strings.Contains(nativeTarget, "/") {
			return nil, fmt.Errorf("运行时 native exec_target 必须使用 pod/container")
		}
	}
	initAssetTarget := "sandbox/init-assets"
	env, err := mergeRuntimeWorkloadEnv([]workload.EnvVarSpec{
		{Name: "HOME", Value: "/runtime-state/adapter-home"},
	}, manifest.Runtime.Workload.Env)
	if err != nil {
		return nil, err
	}
	secretEnv, err := secretEnvFromManifest(manifest.SecretsRequired, "runtime")
	if err != nil {
		return nil, err
	}
	initContainers, err := normalizeRuntimeInitContainers(manifest.Runtime.Workload.InitContainers, runtimeImageURL)
	if err != nil {
		return nil, err
	}
	initAssetSidecar := map[string]any{
		"name": "init-assets", "image_url": archiveImageURL, "command": []string{"sleep", "2147483647"},
		"resources":                 map[string]any{"requests": map[string]string{"cpu": "50m", "memory": "64Mi"}, "limits": map[string]string{"cpu": "250m", "memory": "256Mi"}},
		"read_only_root_filesystem": true, "labels": map[string]string{"chaimir.io/student-access": "false", "chaimir.io/sensitivity": "runtime-assets"}, "mount_workspace": false, "run_as_user": int64(1000), "run_as_group": int64(1000),
		"mount_domains": []string{"runtime-state", sandbox.VolumeDomainPublicAssets}, "writable_mount_domains": []string{"runtime-state", sandbox.VolumeDomainPublicAssets},
		"ephemeral_mounts": []map[string]any{{"name": "init-assets-tmp", "mount_path": "/tmp"}},
		"prepull_command":  []string{"tar", "--help"}, "prepull_hold": false,
	}
	initAssets := append([]sandbox.InitAssetSpec(nil), manifest.Runtime.InitAssets...)
	infraSidecars := []any{initAssetSidecar}
	runtimeContainer := map[string]any{
		"name": "runtime", "image_url": runtimeImageURL, "ports": ports,
		"env":                       env,
		"secret_env":                secretEnv,
		"resources":                 map[string]any{"requests": map[string]string{"cpu": manifest.Resources.CPURequest, "memory": manifest.Resources.MemoryRequest}, "limits": map[string]string{"cpu": manifest.Resources.CPULimit, "memory": manifest.Resources.MemoryLimit}},
		"read_only_root_filesystem": manifest.Security.ReadOnlyRootFilesystem,
		"labels":                    map[string]string{"chaimir.io/student-access": "false"}, "mount_workspace": manifest.Runtime.Native.MountWorkspace,
		"mount_domains": []string{"runtime-state", "public-assets"}, "writable_mount_domains": []string{"runtime-state", "public-assets"},
		"prepull_command": selftest,
	}
	if probe := manifest.Runtime.Workload.ReadinessProbe; probe != nil {
		validated := *probe
		if err := sandbox.NormalizeAndValidateProbe(&validated, ports, cfg); err != nil {
			return nil, fmt.Errorf("校验运行时 readiness_probe: %w", err)
		}
		if validated.Type != "" {
			runtimeContainer["readiness_probe"] = validated
		}
	}
	spec := map[string]any{
		"workspace_dir": "/workspace",
		"volume_domains": []map[string]any{
			{"name": "workspace", "mount_path": "/workspace", "student_access": "read_write", "persistence": "object_storage_code", "snapshot_scope": "always"},
			{"name": "public-assets", "mount_path": "/public-assets", "student_access": "read_only", "persistence": "ephemeral", "snapshot_scope": "never"},
			{"name": "runtime-state", "mount_path": "/runtime-state", "student_access": "none", "persistence": "ephemeral", "snapshot_scope": "snapshot_enabled"},
			{"name": "runtime-tmp", "mount_path": "/tmp", "student_access": "none", "persistence": "ephemeral", "snapshot_scope": "never"},
		},
		"runtime_container": runtimeContainer,
		"infra_sidecars":    infraSidecars,
		"pods": []workload.PodSpec{
			{Name: "sandbox", InitContainers: initContainers, Containers: []workload.ComponentSpec{{Name: "runtime"}}},
		},
		"init_asset_ops": map[string]any{
			"exec_target": initAssetTarget,
			"unpack_tar":  []string{"tar", "-C", "{{domain}}", "-xf", "-"},
		},
		"capability_commands": capabilityCommandSet(nativeHelper, nativeTarget, resetStrategy, manifest.Runtime.Native.Actions),
		"init_assets":         initAssets,
		"capabilities":        manifest.Capabilities,
		"selftest":            runtimeSelftestSpec(manifest),
	}
	if manifest.Runtime.AdapterLevel == sandbox.RuntimeAdapterLevelHosted {
		spec["protocol_selftest"] = append([]string(nil), manifest.Runtime.ProtocolSelftest.Command...)
	}
	return spec, nil
}

// mergeRuntimeWorkloadEnv 合并 manifest 明确声明的运行期非敏感环境变量。
func mergeRuntimeWorkloadEnv(base, extra []workload.EnvVarSpec) ([]workload.EnvVarSpec, error) {
	out := append([]workload.EnvVarSpec(nil), base...)
	index := make(map[string]int, len(out))
	for position, item := range out {
		index[item.Name] = position
	}
	for _, item := range extra {
		item.Name = strings.TrimSpace(item.Name)
		if item.Name == "" {
			return nil, fmt.Errorf("runtime.workload.env 包含空环境变量名")
		}
		if current, exists := index[item.Name]; exists {
			if out[current].Value != item.Value {
				return nil, fmt.Errorf("runtime.workload.env 与基础环境变量 %s 冲突", item.Name)
			}
			continue
		}
		index[item.Name] = len(out)
		out = append(out, item)
	}
	return out, nil
}

// normalizeRuntimeInitContainers 只接受 manifest 显式声明、使用已证明 digest 的初始化容器。
func normalizeRuntimeInitContainers(items []workload.ComponentSpec, runtimeImageURL string) ([]workload.ComponentSpec, error) {
	out := make([]workload.ComponentSpec, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		item.Name = strings.TrimSpace(item.Name)
		if item.Name == "" || !workload.ValidNonShellCommand(item.Command) || item.PrepullHold {
			return nil, fmt.Errorf("runtime.workload.init_containers 声明无效")
		}
		if _, exists := seen[item.Name]; exists {
			return nil, fmt.Errorf("runtime.workload.init_containers 名称重复: %s", item.Name)
		}
		switch strings.TrimSpace(item.ImageURL) {
		case "@self":
			item.ImageURL = runtimeImageURL
		case "":
			return nil, fmt.Errorf("runtime.workload.init_containers %s 缺少 image_url", item.Name)
		default:
			if !strings.Contains(item.ImageURL, "@sha256:") {
				return nil, fmt.Errorf("runtime.workload.init_containers %s 必须使用不可变镜像 digest", item.Name)
			}
		}
		if item.MountWorkspace == nil || *item.MountWorkspace {
			return nil, fmt.Errorf("runtime.workload.init_containers %s 不得挂载学生工作区", item.Name)
		}
		seen[item.Name] = struct{}{}
		out = append(out, item)
	}
	return out, nil
}

// capabilityCommandSet 仅为声明了 native helper 的 runtime 生成平台原生动作；L1 runtime 保留基础工作负载而不伪造动作。
func capabilityCommandSet(helper, target, resetStrategy string, actions map[string][]string) map[string]any {
	if strings.TrimSpace(helper) == "" {
		return map[string]any{}
	}
	out := map[string]any{}
	if resetStrategy != "" {
		out["reset_strategy"] = resetStrategy
	}
	for _, action := range []string{"deploy", "tx", "query", "reset"} {
		if len(actions[action]) == 0 {
			continue
		}
		timeout := 120
		if action == "query" {
			timeout = 60
		}
		out[action] = map[string]any{"exec_target": target, "command": append([]string(nil), actions[action]...), "timeout_seconds": timeout}
	}
	return out
}

// runtimeCapabilityImpl 只为声明真实 native helper 的 L2 runtime 选择内置执行器。
func runtimeCapabilityImpl(manifest platformRuntimeManifest) string {
	if manifest.Runtime.AdapterLevel != sandbox.RuntimeAdapterLevelStandard {
		return ""
	}
	if strings.TrimSpace(manifest.Runtime.Native.Helper) == "" {
		return ""
	}
	return sandbox.BuiltinExecCapability
}

// runtimeManifestCapabilityReason 返回标准链能力清单缺失的明确原因。
// 迁移层不替运行时补写动作或样例数据;缺失时必须保持 onboarding。
func runtimeManifestCapabilityReason(manifest platformRuntimeManifest) string {
	if manifest.Runtime.AdapterLevel < sandbox.RuntimeAdapterLevelStandard {
		return ""
	}
	actions := manifest.Runtime.Native.Actions
	if len(actions) == 0 {
		return "运行时必须声明 native.actions"
	}
	for name, argv := range actions {
		switch name {
		case "deploy", "tx", "query", "reset":
		default:
			return fmt.Sprintf("未知原生动作 %q", name)
		}
		if !workload.ValidNonShellCommand(argv) || argv[0] != manifest.Runtime.Native.Helper {
			return fmt.Sprintf("native.actions.%s 必须调用声明的 helper", name)
		}
	}
	reset := manifest.Runtime.Native.ResetStrategy
	if reset != "" && (reset != "recreate_runtime" || actions["reset"] != nil) {
		return "重置策略无效或与原生重置命令冲突"
	}
	if (reset != "" || actions["reset"] != nil) && actions["query"] == nil {
		return "重置必须提供查询以验证恢复"
	}
	for _, name := range []string{"deploy", "tx"} {
		payload, _ := manifest.CapabilitySelftest[name+"_payload"].(map[string]any)
		if actions[name] != nil && len(payload) == 0 {
			return "运行时未声明 capability_selftest." + name + "_payload"
		}
	}
	target, _ := manifest.CapabilitySelftest["query_target"].(string)
	if actions["query"] != nil && strings.TrimSpace(target) == "" {
		return "运行时未声明 capability_selftest.query_target"
	}
	return ""
}

// runtimeSelftestSpec 只复制 manifest 明确声明的能力自检输入,不再生成生态固定 fixture。
func runtimeSelftestSpec(manifest platformRuntimeManifest) map[string]any {
	out := map[string]any{"native_profile": strings.TrimSpace(manifest.Runtime.Native.Profile)}
	for key, value := range manifest.CapabilitySelftest {
		out[key] = value
	}
	return out
}
