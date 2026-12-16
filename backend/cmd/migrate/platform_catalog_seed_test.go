// platform_catalog_seed_test 验证声明式运行时适配器和组件目录契约。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/sandbox"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/jsonvalue"
	"sigs.k8s.io/yaml"
)

type experimentManifestCatalog struct {
	sandbox.TxStore
	runtimes map[string]sandbox.Runtime
	images   map[int64]sandbox.RuntimeImage
	tool     sandbox.Tool
	digest   string
}

func (c *experimentManifestCatalog) PlatformTx(ctx context.Context, fn func(context.Context, sandbox.TxStore) error) error {
	return fn(ctx, c)
}

func (c *experimentManifestCatalog) GetRuntimeByCode(_ context.Context, code string) (sandbox.Runtime, error) {
	return c.runtimes[code], nil
}

func (c *experimentManifestCatalog) GetRuntimeImageByVersionForShare(_ context.Context, id int64, version string) (sandbox.RuntimeImage, error) {
	image := c.images[id]
	if image.Version != version {
		return sandbox.RuntimeImage{}, fmt.Errorf("unexpected version %s", version)
	}
	return image, nil
}

func (c *experimentManifestCatalog) ListTools(context.Context) ([]sandbox.Tool, error) {
	return []sandbox.Tool{c.tool}, nil
}

func (c *experimentManifestCatalog) RegisterCompositionSnapshot(_ context.Context, digest string, _ []byte) error {
	c.digest = digest
	return nil
}

func TestExperimentFreezesEVMManifestPairAndGasTool(t *testing.T) {
	cfg := config.SandboxConfig{ImageRegistry: "registry.example"}
	images := map[string]string{}
	for i, repo := range []string{"tool/workspace", "runtime/evm-foundry", "runtime/evm-hardhat", "tool/gas-profiler"} {
		digest := "sha256:" + strings.Repeat(fmt.Sprintf("%x", i+1), 64)
		images[repo] = cfg.ImageRegistry + "/" + repo + "@" + digest
		cfg.PlatformImageAttestations = append(cfg.PlatformImageAttestations, config.PlatformImageAttestation{ImageURL: images[repo], Digest: digest, CosignVerified: true, TrivyStatus: "passed"})
	}
	decode := func(data any, target any) {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := jsonvalue.DecodeKnownFields(raw, target); err != nil {
			t.Fatal(err)
		}
	}
	catalog := &experimentManifestCatalog{runtimes: map[string]sandbox.Runtime{}, images: map[int64]sandbox.RuntimeImage{}}
	spec := contracts.SandboxCompositionSpec{ID: "evm-gas", AccessProfile: contracts.SandboxAccessExperiment}
	for i, code := range []string{"evm-foundry", "evm-hardhat"} {
		var m platformRuntimeManifest
		if err := readPlatformManifest("../../../images/runtime/"+code+"/manifest.yaml", &m); err != nil {
			t.Fatal(err)
		}
		url := images[m.Image]
		generated, err := genericRuntimeAdapterSpec(m, images["tool/workspace"], cfg)
		if err != nil {
			t.Fatal(err)
		}
		r := sandbox.Runtime{ID: platformCatalogRuntimeID(code), Code: code, Eco: m.Runtime.Eco, AdapterLevel: m.Runtime.AdapterLevel, CapabilityImpl: runtimeCapabilityImpl(m), Status: sandbox.RuntimeStatusAvailable, SelftestStatus: sandbox.RuntimeSelftestPassed}
		if _, exists := generated["runtime_container"].(map[string]any)["image_url"]; exists {
			t.Fatal("runtime declaration overrides the selected image")
		}
		decode(generated, &r.AdapterSpec)
		r.ExecutionDigest, err = sandbox.RuntimeExecutionDigest(r.Eco, r.AdapterLevel, r.AdapterSpec, r.CapabilityImpl, "")
		if err != nil {
			t.Fatal(err)
		}
		catalog.runtimes[code] = r
		version := workload.ImageDisplayVersion(url)
		catalog.images[r.ID] = sandbox.RuntimeImage{ID: platformCatalogRuntimeImageID(code, url), RuntimeID: r.ID, ImageURL: url, Version: version, ExecutionDigest: r.ExecutionDigest, SelftestStatus: sandbox.RuntimeSelftestPassed, Status: sandbox.RuntimeImageStatusAvailable}
		spec.Runtimes = append(spec.Runtimes, contracts.CompositionRuntimeRef{InstanceCode: []string{"first", "second"}[i], Code: code, ImageVersion: version})
	}
	m, err := readToolManifest("../../../images/tool/gas-profiler/manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	kind, err := toolKindFromManifest(m.Tool.Kind)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := toolResourceSpecFromManifest(cfg, m, images[m.Image], kind)
	if err != nil {
		t.Fatal(err)
	}
	catalog.tool = sandbox.Tool{ID: platformCatalogToolID(m.Name), Code: m.Name, Category: "tool", Kind: kind, Status: sandbox.ToolStatusAvailable}
	decode(tool, &catalog.tool.ResourceSpec)
	spec.Tools = []contracts.CompositionComponentRef{{Code: m.Name, Selection: "explicit"}}
	snapshot, err := sandbox.CompilePlatformSandboxComposition(t.Context(), catalog, cfg, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Runtimes) != 2 || len(snapshot.Components) != 1 || snapshot.Digest == "" || catalog.digest != snapshot.Digest {
		t.Fatal("missing dual-chain registration")
	}
	var gas sandbox.ToolResourceSpec
	if err := jsonvalue.DecodeKnownFields(snapshot.Components[0].ResourceSpec, &gas); err != nil {
		t.Fatal(err)
	}
	if gas.VolumeSource != "workspace" || len(gas.Components) != 1 || gas.Components[0].MountWorkspace == nil || !*gas.Components[0].MountWorkspace {
		t.Fatal("Gas did not bind the shared workspace")
	}
	for repo, url := range images {
		if !slices.ContainsFunc(snapshot.ImageClosure, func(item contracts.ImageClosureItem) bool { return item.ImageURL == url }) {
			t.Errorf("missing %s", repo)
		}
	}
	for _, chain := range spec.Runtimes {
		t.Run(chain.Code, func(t *testing.T) {
			pair := spec
			pair.Runtimes = []contracts.CompositionRuntimeRef{chain, chain}
			pair.Runtimes[0].InstanceCode, pair.Runtimes[1].InstanceCode = "ledger", "peer"
			frozen, err := sandbox.CompilePlatformSandboxComposition(t.Context(), catalog, cfg, pair, nil)
			if err != nil {
				t.Fatal(err)
			}
			if frozen.Digest == snapshot.Digest || len(frozen.Runtimes) != 2 {
				t.Fatalf("same-image chain pair lost its identity: %s", frozen.Digest)
			}
			targets := map[string]bool{}
			for _, runtime := range frozen.Runtimes {
				var adapter sandbox.AdapterSpec
				decode(runtime.AdapterSpec, &adapter)
				probe := adapter.RuntimeContainer.ReadinessProbe
				if probe.Type != "exec" || !slices.Contains(probe.Command, "block-number") {
					t.Fatalf("%s has no frozen block height readiness check", runtime.InstanceCode)
				}
				target := adapter.CapabilityCommands.Query.ExecTarget
				if target == "" || targets[target] || target != adapter.CapabilityCommands.Deploy.ExecTarget || target != adapter.CapabilityCommands.Tx.ExecTarget {
					t.Fatalf("ambiguous chain execution target for %s: %q", runtime.InstanceCode, target)
				}
				targets[target] = true
				for name, image := range map[string]string{chain.Code: images["runtime/"+chain.Code], "init-assets": images["tool/workspace"]} {
					code := runtime.InstanceCode + "/" + name
					if !slices.ContainsFunc(frozen.ImageClosure, func(item contracts.ImageClosureItem) bool {
						return item.Category == "runtime" && item.Code == code && item.ImageURL == image
					}) {
						t.Errorf("missing dependency %s", code)
					}
				}
			}
		})
	}
}

func TestSandboxToolManifestProjection(t *testing.T) {
	paths, err := filepath.Glob("../../../images/tool/*/manifest.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("tool catalog: %v", err)
	}
	cfg := config.SandboxConfig{ImageRegistry: "registry.example"}
	for _, path := range paths {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			manifest, err := readToolManifest(path)
			if err != nil {
				t.Fatal(err)
			}
			if manifest.Labels["chaimir.io/exposure"] == "platform-private" {
				return
			}
			kind, err := toolKindFromManifest(manifest.Tool.Kind)
			if err != nil {
				t.Fatal(err)
			}
			image := cfg.ImageRegistry + "/" + manifest.Image + "@sha256:" + strings.Repeat("a", 64)
			if _, err := toolResourceSpecFromManifest(cfg, manifest, image, kind); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestImageManifestCapabilityContract(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "images", "*", "*", "manifest.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("image catalog: paths=%d err=%v", len(paths), err)
	}
	for _, path := range paths {
		t.Run(filepath.ToSlash(filepath.Dir(path)), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var manifest map[string]any
			if err := yaml.UnmarshalStrict(raw, &manifest); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(manifest["capabilities"])
			if err != nil {
				t.Fatal(err)
			}
			var capabilities sandbox.CapabilityConstraints
			if err := jsonvalue.DecodeKnownFields(encoded, &capabilities); err != nil {
				t.Fatal(err)
			}
			if len(capabilities.Provides) == 0 {
				t.Fatal("image must declare a versioned interface")
			}
			if err := capabilities.Normalize(); err != nil {
				t.Fatal(err)
			}
			for _, section := range []string{"tool", "infra"} {
				block, _ := manifest[section].(map[string]any)
				bindings, _ := block["bindings"].([]any)
				for _, binding := range bindings {
					item, ok := binding.(map[string]any)
					if !ok {
						t.Fatal("binding must be an object")
					}
					encoded, err := json.Marshal(item["capability"])
					if err != nil {
						t.Fatal(err)
					}
					var ref sandbox.CapabilityRef
					if err := jsonvalue.DecodeKnownFields(encoded, &ref); err != nil {
						t.Fatal(err)
					}
					constraint := sandbox.CapabilityConstraints{Requires: []sandbox.CapabilityRef{ref}}
					if err := constraint.Normalize(); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
	for _, raw := range []string{
		`["rpc"]`, `{"provides":["rpc"]}`, `{"provides":[{"name":"rpc"}]}`,
		`{"provides":[{"name":"rpc","version":"0"}]}`,
		`{"provides":[{"name":"rpc","version":"1","operations":["query","query"]}]}`,
		`{"provides":[{"name":"rpc","version":"1"},{"name":"rpc","version":"1"}]}`,
		`{"provides":[{"name":"rpc","version":"1","unexpected":true}]}`,
	} {
		var constraints sandbox.CapabilityConstraints
		if err := jsonvalue.DecodeKnownFields([]byte(raw), &constraints); err == nil {
			if err := constraints.Normalize(); err == nil {
				t.Errorf("invalid capability contract accepted: %s", raw)
			}
		}
	}
}

func TestSandboxInfraScopeControlsStrictParsing(t *testing.T) {
	root := filepath.Join("..", "..", "..", "images", "infra")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		manifest, err := readSandboxInfraManifest(filepath.Join(root, entry.Name(), "manifest.yaml"))
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if manifest != nil && manifest.Labels["chaimir.io/scope"] != "sandbox" {
			t.Fatalf("system image entered sandbox catalog: %s", entry.Name())
		}
	}
	path := filepath.Join(t.TempDir(), "manifest.yaml")
	if err := os.WriteFile(path, []byte("labels:\n  chaimir.io/scope: sandbox\nsecurity:\n  add_capabilities: [NET_ADMIN]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSandboxInfraManifest(path); err == nil {
		t.Fatal("sandbox manifest accepted unsupported system capability")
	}
}

// TestSandboxInfraManifestsDeclareExplicitWorkloadSpec 防止 sandbox infra 在迁移时丢失启动契约。
func TestSandboxInfraManifestsDeclareExplicitWorkloadSpec(t *testing.T) {
	root := filepath.Join("..", "..", "..", "images", "infra")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("读取 infra manifest 目录失败: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name(), "manifest.yaml")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", path, err)
		}
		var manifest platformInfraManifest
		if err := yaml.Unmarshal(raw, &manifest); err != nil {
			t.Fatalf("解析 %s 失败: %v", path, err)
		}
		if manifest.Labels["chaimir.io/scope"] != "sandbox" {
			continue
		}
		if len(manifest.Infra.ResourceSpec) == 0 {
			t.Errorf("sandbox infra %s 缺少 infra.resource_spec", manifest.Name)
			continue
		}
		imageURL := fmt.Sprintf("registry.example/infra/%s@sha256:test", manifest.Name)
		if _, err := infraResourceSpecFromManifest(config.SandboxConfig{}, manifest, imageURL); err != nil {
			t.Errorf("sandbox infra %s WorkloadSpec 无法生成: %v", manifest.Name, err)
		}
	}
}

// TestSandboxInfraBindingsHaveReachableManifestTargets verifies every sandbox infra
// binding against the complete manifest catalog instead of relying on a sampled pair.
func TestSandboxInfraBindingsHaveReachableManifestTargets(t *testing.T) {
	root := filepath.Join("..", "..", "..", "images")
	type endpoint struct {
		capabilities []sandbox.CapabilityRef
		ports        map[string]struct{}
	}
	var targets []endpoint
	for _, category := range []string{"runtime", "tool", "infra"} {
		entries, err := os.ReadDir(filepath.Join(root, category))
		if err != nil {
			t.Fatalf("读取 %s manifest 目录失败: %v", category, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(root, category, entry.Name(), "manifest.yaml")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("读取 %s 失败: %v", path, err)
			}
			var manifest map[string]any
			if err := yaml.Unmarshal(raw, &manifest); err != nil {
				t.Fatalf("解析 %s 失败: %v", path, err)
			}
			labels, _ := manifest["labels"].(map[string]any)
			if scope, _ := labels["chaimir.io/scope"].(string); scope != "sandbox" {
				continue
			}
			var typed struct{ Capabilities sandbox.CapabilityConstraints }
			if err := yaml.Unmarshal(raw, &typed); err != nil {
				t.Fatal(err)
			}
			if err := typed.Capabilities.Normalize(); err != nil {
				t.Fatal(err)
			}
			caps := typed.Capabilities.Provides
			ports := map[string]struct{}{}
			if values, ok := manifest["ports"].([]any); ok {
				for _, value := range values {
					if port, ok := value.(map[string]any); ok {
						if name, ok := port["name"].(string); ok && strings.TrimSpace(name) != "" {
							ports[strings.TrimSpace(name)] = struct{}{}
						}
					}
				}
			}
			targets = append(targets, endpoint{capabilities: caps, ports: ports})
		}
	}

	infraEntries, err := os.ReadDir(filepath.Join(root, "infra"))
	if err != nil {
		t.Fatalf("读取 infra manifest 目录失败: %v", err)
	}
	for _, entry := range infraEntries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, "infra", entry.Name(), "manifest.yaml")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", path, err)
		}
		var manifest platformInfraManifest
		if err := yaml.Unmarshal(raw, &manifest); err != nil {
			t.Fatalf("解析 %s 失败: %v", path, err)
		}
		if manifest.Labels["chaimir.io/scope"] != "sandbox" {
			continue
		}
		componentEnv := map[string]struct{}{}
		if components, ok := manifest.Infra.ResourceSpec["components"].([]any); ok {
			for _, value := range components {
				component, ok := value.(map[string]any)
				if !ok {
					continue
				}
				if envs, ok := component["env"].([]any); ok {
					for _, envValue := range envs {
						if env, ok := envValue.(map[string]any); ok {
							if name, ok := env["name"].(string); ok {
								componentEnv[strings.TrimSpace(name)] = struct{}{}
							}
						}
					}
				}
			}
		}
		for _, binding := range manifest.Infra.Bindings {
			parts := strings.SplitN(strings.TrimSpace(binding.ConfigBinding), ":", 2)
			if len(parts) != 2 || parts[0] != "env" || strings.TrimSpace(parts[1]) == "" {
				t.Errorf("infra %s binding %s 的 config_binding 无效: %q", manifest.Name, binding.Name, binding.ConfigBinding)
				continue
			}
			if _, declared := componentEnv[strings.TrimSpace(parts[1])]; declared {
				t.Errorf("infra %s binding %s 把动态连接环境变量硬编码进组件 env", manifest.Name, binding.Name)
			}
			if binding.Protocol != "TCP" && binding.Protocol != "HTTP" && binding.Protocol != "HTTPS" && binding.Protocol != "WS" && binding.Protocol != "WSS" && binding.Protocol != "GRPC" {
				t.Errorf("infra %s binding %s 协议无效: %s", manifest.Name, binding.Name, binding.Protocol)
			}
			found := false
			for _, target := range targets {
				if !slices.ContainsFunc(target.capabilities, func(provided sandbox.CapabilityRef) bool { return provided.Supports(binding.Capability) }) {
					continue
				}
				if _, exposes := target.ports[strings.TrimSpace(binding.Endpoint)]; exposes {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("infra %s binding %s 无提供能力 %s 且暴露端点 %s 的 manifest 目标", manifest.Name, binding.Name, binding.Capability, binding.Endpoint)
			}
		}
	}
}

// TestInfraResourceSpecPreservesCapabilityAndBindingContract 验证 infra seed 不会丢弃语义依赖、绑定和 Secret 引用。
func TestInfraResourceSpecPreservesCapabilityAndBindingContract(t *testing.T) {
	manifest := platformInfraManifest{Category: "infra", Name: "event-listener", Image: "infra/event-listener"}
	manifest.Capabilities = sandbox.CapabilityConstraints{
		Provides: []sandbox.CapabilityRef{{Name: "event-listener", Version: "1"}}, Requires: []sandbox.CapabilityRef{{Name: "evm-json-rpc", Version: "1"}}, Conflicts: []sandbox.CapabilityRef{{Name: "fabric-peer-orderer", Version: "1"}},
		Cardinality: "one", Placement: "sandbox", ConfigSchema: map[string]any{"type": "object"}, StudentAccess: "private",
	}
	manifest.Infra.Bindings = []manifestBinding{{Name: "event_rpc", Capability: sandbox.CapabilityRef{Name: "evm-json-rpc", Version: "1"}, SourceComponent: "infra", Endpoint: "rpc", Protocol: "HTTP", RequiredAtStart: true, ConfigBinding: "env:CHAIMIR_EVENT_RPC_URL"}}
	manifest.Infra.ResourceSpec = map[string]any{
		"components": []any{map[string]any{
			"name": "infra", "image_url": "@self", "command": []any{"sleep", "2147483647"},
			"mount_workspace": false,
		}},
	}
	manifest.Ports = []toolManifestPort{{Name: "http", ContainerPort: 8080, Expose: "internal"}}
	manifest.Security.ReadOnlyRootFilesystem = true
	manifest.Resources = toolManifestResources{CPURequest: "50m", CPULimit: "250m", MemoryRequest: "64Mi", MemoryLimit: "256Mi"}
	manifest.Selftest = map[string]any{"commands": []any{map[string]any{"name": "syntax", "command": []string{"node", "--check", "/app/listener.mjs"}}}}
	manifest.SecretsRequired = []manifestSecretRequirement{{Component: "infra", Env: "CHAIMIR_EVENT_LISTENER_SERVICE_AUTH_SECRET", SecretKey: "CHAIMIR_EVENT_LISTENER_SERVICE_AUTH_SECRET", RuntimeValue: "secret-or-kms"}}

	raw, err := infraResourceSpecFromManifest(config.SandboxConfig{}, manifest, "registry.example/infra/event-listener@sha256:test")
	if err != nil {
		t.Fatalf("infra manifest 不应被拒绝: %v", err)
	}
	if got := raw["bindings"].([]manifestBinding); len(got) != 1 || got[0].ConfigBinding != "env:CHAIMIR_EVENT_RPC_URL" {
		t.Fatalf("bindings 未保留: %#v", raw["bindings"])
	}
	caps := raw["capabilities"].(sandbox.CapabilityConstraints)
	if got := caps.Requires; len(got) != 1 || got[0].Name != "evm-json-rpc" || got[0].Version != "1" {
		t.Fatalf("capabilities.requires 未保留: %#v", caps)
	}
	component := raw["components"].([]workload.ComponentSpec)[0]
	if len(component.SecretEnv) != 1 || component.SecretEnv[0].SecretName != "chaimir-secret" {
		t.Fatalf("Secret 引用未转换: %#v", component.SecretEnv)
	}
}

// TestManifestSecretEnvTargetsDeclaredComponent prevents multi-component workloads
// from inheriting secrets through an implicit first-component convention.
func TestManifestSecretEnvTargetsDeclaredComponent(t *testing.T) {
	spec := map[string]any{"components": []any{
		map[string]any{"name": "bootstrap", "image_url": "registry.example/bootstrap@sha256:test"},
		map[string]any{"name": "worker", "image_url": "registry.example/worker@sha256:test"},
	}}
	requirements := []manifestSecretRequirement{{Component: "worker", Env: "WORKER_KEY", SecretKey: "WORKER_KEY"}}
	if err := appendManifestSecretEnv(spec, requirements); err != nil {
		t.Fatalf("声明组件的 Secret 注入失败: %v", err)
	}
	components := spec["components"].([]any)
	bootstrap := components[0].(map[string]any)
	worker := components[1].(map[string]any)
	if _, exists := bootstrap["secret_env"]; exists {
		t.Fatalf("bootstrap 不得继承 worker Secret: %#v", bootstrap)
	}
	secretEnv, ok := worker["secret_env"].([]any)
	if !ok || len(secretEnv) != 1 || secretEnv[0].(map[string]any)["name"] != "WORKER_KEY" {
		t.Fatalf("worker Secret 未按组件注入: %#v", worker)
	}
	for _, requirement := range []manifestSecretRequirement{
		{Env: "MISSING_COMPONENT", SecretKey: "MISSING_COMPONENT"},
		{Component: "unknown", Env: "UNKNOWN_COMPONENT", SecretKey: "UNKNOWN_COMPONENT"},
	} {
		invalid := map[string]any{"components": []any{map[string]any{"name": "worker"}}}
		if err := appendManifestSecretEnv(invalid, []manifestSecretRequirement{requirement}); err == nil {
			t.Fatalf("非法 Secret component 不应被接受: %#v", requirement)
		}
	}
}

// TestGenericRuntimeAdapterSpecRequiresDeclaredSelftest 验证运行时必须声明真实自检命令,不能由迁移层注入固定成功命令。
func TestGenericRuntimeAdapterSpecRequiresDeclaredSelftest(t *testing.T) {
	manifest := platformRuntimeManifest{}
	manifest.Runtime.Eco = "evm"
	manifest.Runtime.Native.Helper = "/usr/local/bin/chaimir-geth-adapter"
	manifest.Runtime.Native.Profile = "evm-json-rpc"
	manifest.Runtime.Native.ExecTarget = "sandbox/runtime"
	manifest.Runtime.Native.ResetStrategy = "recreate_runtime"
	manifest.Ports = []toolManifestPort{{Name: "rpc", ContainerPort: 8545}}
	if _, err := genericRuntimeAdapterSpec(manifest, "registry.example/judge-min@sha256:test", config.SandboxConfig{}); err == nil {
		t.Fatal("缺少 selftest.commands 的运行时不应生成可执行适配器")
	}
}

// TestFoundryCapabilitySelftestUsesInjectedSigner 防止运行时目录把 Foundry 默认账户固化进平台自检载荷。
// signer 必须由正式运行时依据 Secret/KMS 注入的助记词派生,平台目录只声明业务无关的部署字节码。
func TestFoundryCapabilitySelftestUsesInjectedSigner(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "..", "images", "runtime", "evm-foundry", "manifest.yaml")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("读取 Foundry manifest 失败: %v", err)
	}
	var manifest platformRuntimeManifest
	if err := yaml.UnmarshalStrict(raw, &manifest); err != nil {
		t.Fatalf("解析 Foundry manifest 失败: %v", err)
	}
	deployPayload, ok := manifest.CapabilitySelftest["deploy_payload"].(map[string]any)
	if !ok || len(deployPayload) == 0 {
		t.Fatal("Foundry manifest 缺少 capability_selftest.deploy_payload")
	}
	if _, exists := deployPayload["from"]; exists {
		t.Fatalf("Foundry 自检不得固化 from,必须由运行时 Secret/KMS 动态派生: %#v", deployPayload)
	}

	spec, err := genericRuntimeAdapterSpec(
		manifest,
		"registry.example/judge-min@sha256:test",
		config.SandboxConfig{},
	)
	if err != nil {
		t.Fatalf("Foundry 运行时适配器生成失败: %v", err)
	}
	runtimeContainer, ok := spec["runtime_container"].(map[string]any)
	if !ok || runtimeContainer["mount_workspace"] != true {
		t.Fatalf("需要从工作区编译的 Foundry runtime 必须声明工作区挂载: %#v", runtimeContainer)
	}
	selftest, ok := spec["selftest"].(map[string]any)
	if !ok {
		t.Fatalf("运行时适配器缺少 selftest: %#v", spec)
	}
	materializedPayload, ok := selftest["deploy_payload"].(map[string]any)
	if !ok {
		t.Fatalf("运行时适配器缺少 deploy_payload: %#v", selftest)
	}
	if _, exists := materializedPayload["from"]; exists {
		t.Fatalf("运行时适配器不得重新注入固定 from: %#v", materializedPayload)
	}
}

func TestHistoryManifestCompilesOnlyQuery(t *testing.T) {
	raw, err := os.ReadFile("../../../images/runtime/evm-history/manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var manifest platformRuntimeManifest
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if reason := runtimeManifestCapabilityReason(manifest); reason != "" || runtimeCapabilityImpl(manifest) != "sandbox-exec" {
		t.Fatalf("history admission: %s", reason)
	}
	spec, err := genericRuntimeAdapterSpec(manifest, "registry.example/archive@sha256:test", config.SandboxConfig{})
	if err != nil {
		t.Fatal(err)
	}
	commands := spec["capability_commands"].(map[string]any)
	query, ok := commands["query"].(map[string]any)
	if !ok || len(commands) != 1 || query["exec_target"] != "sandbox/runtime" || !slices.Equal(query["command"].([]string), []string{"/usr/local/bin/chaimir-geth-adapter", "query"}) || spec["selftest"].(map[string]any)["query_target"] != "chainId" {
		t.Fatalf("invalid history contract: commands=%v selftest=%v", commands, spec["selftest"])
	}
	if _, exists := spec["protocol_selftest"]; exists {
		t.Fatal("L2 runtime must use its native action contract, not the L1 protocol selftest path")
	}
}

func TestRuntimeCatalogPreservesDeclaredLocalRPC(t *testing.T) {
	paths, err := filepath.Glob("../../../images/runtime/*/manifest.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatal("runtime manifests not found", err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var manifest platformRuntimeManifest
		if err := yaml.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(err)
		}
		spec, err := genericRuntimeAdapterSpec(manifest, "registry.example/archive@sha256:test", config.SandboxConfig{})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if manifest.Runtime.AdapterLevel == sandbox.RuntimeAdapterLevelHosted {
			protocolCommand := strings.ToLower(strings.Join(manifest.Runtime.ProtocolSelftest.Command, " "))
			if strings.Contains(protocolCommand, "version") {
				t.Errorf("%s: protocol selftest must validate a node response, not a version command: %v", path, manifest.Runtime.ProtocolSelftest.Command)
			}
			imageCheck, err := platformManifestSelftestCommand(manifest.Selftest)
			if err != nil {
				t.Fatalf("%s: invalid image selftest: %v", path, err)
			}
			if slices.Equal(imageCheck, manifest.Runtime.ProtocolSelftest.Command) {
				t.Errorf("%s: L1 protocol selftest must not reuse the image-only command", path)
			}
			if got := spec["protocol_selftest"].([]string); !slices.Equal(got, manifest.Runtime.ProtocolSelftest.Command) {
				t.Errorf("%s: runtime protocol selftest changed during catalog import: got=%v want=%v", path, got, manifest.Runtime.ProtocolSelftest.Command)
			}
		} else if _, exists := spec["protocol_selftest"]; exists {
			t.Errorf("%s: L2/L3 runtime must not receive the L1 protocol selftest path", path)
		}
		var want, got string
		for _, v := range manifest.Runtime.Workload.Env {
			if v.Name == "CHAIMIR_CHAIN_RPC_URL" {
				want = v.Value
			}
		}
		for _, v := range spec["runtime_container"].(map[string]any)["env"].([]workload.EnvVarSpec) {
			if v.Name == "CHAIMIR_CHAIN_RPC_URL" {
				got = v.Value
			}
		}
		if got != want {
			t.Errorf("%s: materialized RPC URL %q, declared %q", path, got, want)
		}
	}
}

// TestGenericRuntimeAdapterSpecAllowsHostedRuntime 验证 L1 runtime 仍生成完整基础工作负载,但不伪造原生链动作。
func TestGenericRuntimeAdapterSpecAllowsHostedRuntime(t *testing.T) {
	manifest := platformRuntimeManifest{}
	manifest.Runtime.Eco = "cosmos"
	manifest.Runtime.AdapterLevel = 1
	manifest.Runtime.ProtocolSelftest.Command = []string{"gaiad", "status", "--node", "tcp://127.0.0.1:26657"}
	mountWorkspace := false
	manifest.Runtime.Workload.Env = []workload.EnvVarSpec{{Name: "CHAIN_HOME", Value: "/runtime-state/chain"}}
	manifest.Runtime.Workload.InitContainers = []workload.ComponentSpec{{
		Name:           "chain-material",
		ImageURL:       "@self",
		Command:        []string{"/usr/local/bin/chain-init"},
		MountWorkspace: &mountWorkspace,
	}}
	manifest.Ports = []toolManifestPort{{Name: "rpc", ContainerPort: 26657, Protocol: "TCP"}}
	manifest.Resources.CPURequest = "100m"
	manifest.Resources.CPULimit = "1"
	manifest.Resources.MemoryRequest = "64Mi"
	manifest.Resources.MemoryLimit = "256Mi"
	manifest.Security.ReadOnlyRootFilesystem = true
	manifest.Selftest = map[string]any{"commands": []any{map[string]any{"name": "version", "command": []string{"gaiad", "version"}}}}
	spec, err := genericRuntimeAdapterSpec(manifest, "registry.example/judge-min@sha256:test", config.SandboxConfig{})
	if err != nil {
		t.Fatalf("L1 runtime 基础工作负载不应被拒绝: %v", err)
	}
	commands, ok := spec["capability_commands"].(map[string]any)
	if !ok || len(commands) != 0 {
		t.Fatalf("L1 runtime 不应生成原生动作命令: %#v", spec["capability_commands"])
	}
	if got := spec["protocol_selftest"].([]string); !slices.Equal(got, manifest.Runtime.ProtocolSelftest.Command) {
		t.Fatalf("L1 runtime protocol selftest was not preserved: got=%v", got)
	}
	missingProtocolCheck := manifest
	missingProtocolCheck.Runtime.ProtocolSelftest.Command = nil
	if _, err := genericRuntimeAdapterSpec(missingProtocolCheck, "registry.example/judge-min@sha256:test", config.SandboxConfig{}); err == nil {
		t.Fatal("L1 runtime without a protocol check must not enter the catalog")
	}
	if _, ok := spec["runtime_container"].(map[string]any); !ok {
		t.Fatalf("L1 runtime 缺少基础 runtime_container")
	}
	runtimeContainer := spec["runtime_container"].(map[string]any)
	env := runtimeContainer["env"].([]workload.EnvVarSpec)
	var chainHome workload.EnvVarSpec
	for _, item := range env {
		if item.Name == "CHAIMIR_CHAIN_RPC_URL" {
			t.Fatal("unexpected implicit chain RPC endpoint")
		}
		if item.Name == "CHAIN_HOME" {
			chainHome = item
		}
	}
	if chainHome.Name != "CHAIN_HOME" || chainHome.Value != "/runtime-state/chain" {
		t.Fatalf("runtime.workload.env 未写入运行时容器: %#v", env)
	}
	pods := spec["pods"].([]workload.PodSpec)
	initContainers := pods[0].InitContainers
	if len(initContainers) != 1 || initContainers[0].ImageURL != "@self" || initContainers[0].MountWorkspace == nil || *initContainers[0].MountWorkspace {
		t.Fatalf("runtime.workload.init_containers 必须保留所选运行时版本引用: %#v", initContainers)
	}
}

// TestRuntimeCapabilityImplOnlyEnablesDeclaredL2Helper 防止 L1 runtime 被误注册为 L2 执行器。
func TestRuntimeCapabilityImplOnlyEnablesDeclaredL2Helper(t *testing.T) {
	manifest := platformRuntimeManifest{}
	manifest.Runtime.AdapterLevel = 1
	manifest.Runtime.Native.Helper = "/usr/local/bin/chain-helper"
	if got := runtimeCapabilityImpl(manifest); got != "" {
		t.Fatalf("L1 runtime 不应启用 capability_impl: %q", got)
	}
	manifest.Runtime.AdapterLevel = 2
	if got := runtimeCapabilityImpl(manifest); got != "sandbox-exec" {
		t.Fatalf("声明 helper 的 L2 runtime 应使用内置执行器,得到 %q", got)
	}
	manifest.Runtime.AdapterLevel = 3
	if got := runtimeCapabilityImpl(manifest); got != "" {
		t.Fatalf("L3 runtime 不应被赋予 L2 内置实现: %q", got)
	}
	manifest.Runtime.AdapterLevel = 2
	manifest.Runtime.Native.Helper = ""
	if got := runtimeCapabilityImpl(manifest); got != "" {
		t.Fatalf("缺少 helper 的 L2 runtime 不应伪造 capability_impl: %q", got)
	}
}

// TestRuntimeManifestCapabilityReasonRejectsEmptyStandardContract 保证标准运行时没有空壳链能力。
func TestRuntimeManifestCapabilityReasonRejectsEmptyStandardContract(t *testing.T) {
	manifest := platformRuntimeManifest{}
	manifest.Runtime.AdapterLevel = 2
	if reason := runtimeManifestCapabilityReason(manifest); reason == "" {
		t.Fatal("缺少 native 动作和 capability_selftest 的标准运行时必须被阻断")
	}
	manifest.Runtime.Native.Helper = "/usr/local/bin/runtime-adapter"
	manifest.Runtime.Native.Actions = map[string][]string{
		"deploy": {"/usr/local/bin/runtime-adapter", "deploy"},
		"tx":     {"/usr/local/bin/runtime-adapter", "tx"},
		"query":  {"/usr/local/bin/runtime-adapter", "query"},
	}
	manifest.CapabilitySelftest = map[string]any{
		"deploy_payload": map[string]any{"object": "sample"},
		"tx_payload":     map[string]any{"data": "sample"},
		"query_target":   "sample",
	}
	if reason := runtimeManifestCapabilityReason(manifest); reason != "" {
		t.Fatalf("完整标准运行时契约被错误阻断: %s", reason)
	}
}

// TestPlatformJudgerResourceSpecUsesManifestDeclarations 验证判题器组合只读取 manifest,不按名称推断链或命令。
func TestPlatformJudgerResourceSpecUsesManifestDeclarations(t *testing.T) {
	manifest := platformJudgerManifest{Category: "judger", Name: "custom-judge", Image: "judger/custom-judge"}
	manifest.Judger.Type = "testcase"
	manifest.Judger.RuntimeCode = "custom-runtime"
	manifest.Judger.GenesisRef = "genesis/custom-runtime/platform-selftest.json"
	manifest.Judger.Command = []string{"run-custom-tests", "--json"}
	manifest.Judger.SidecarCommand = []string{"custom-hold", "--foreground"}
	manifest.Judger.ExecTarget = "workspace/custom-judge"
	manifest.Judger.Env = []workload.EnvVarSpec{{Name: "CUSTOM_SUBMISSION_DIR", Value: "/judge-private"}}
	manifest.Judger.SuiteArchiveName = "custom-suite.tar"
	manifest.Security.ReadOnlyRootFilesystem = true
	manifest.Resources.CPURequest = "100m"
	manifest.Resources.CPULimit = "1"
	manifest.Resources.MemoryRequest = "128Mi"
	manifest.Resources.MemoryLimit = "512Mi"
	manifest.Resources.TimeoutSeconds = 45
	selftestCommand := []string{"run-custom-tests", "--selftest"}
	manifest.Selftest = map[string]any{"commands": []any{map[string]any{
		"name": "custom-selftest", "command": selftestCommand,
	}}}

	composition, resource, err := platformJudgerResourceSpec(runtimeVersions{"custom-runtime": {version: "manual-v2"}}, manifest, "registry.example/judger/custom@sha256:test")
	if err != nil {
		t.Fatalf("manifest 判题器声明不应被拒绝: %v", err)
	}
	if len(composition.Runtimes) != 1 || composition.Runtimes[0].Code != "custom-runtime" || composition.Runtimes[0].ImageVersion != "manual-v2" {
		t.Fatalf("组合未使用 manifest runtime 声明: %+v", composition.Runtimes)
	}
	if resource.SuiteArchiveName != "custom-suite.tar" || resource.ExecTarget != "workspace/custom-judge" {
		t.Fatalf("资源策略未使用 manifest 声明: %+v", resource)
	}
	if len(resource.Command) != 2 || resource.Command[0] != "run-custom-tests" {
		t.Fatalf("判题命令未使用 manifest 声明: %+v", resource.Command)
	}
	if len(resource.CompositionSnapshot.PrivateSidecars) != 1 || resource.CompositionSnapshot.PrivateSidecars[0].ReadOnlyRootFilesystem == nil || !*resource.CompositionSnapshot.PrivateSidecars[0].ReadOnlyRootFilesystem {
		t.Fatalf("判题安全策略未使用 manifest 声明: %+v", resource.CompositionSnapshot.PrivateSidecars)
	}
	if !slices.Equal(resource.CompositionSnapshot.PrivateSidecars[0].PrepullCommand, selftestCommand) {
		t.Fatalf("预拉取未使用 manifest 自检: got=%v want=%v", resource.CompositionSnapshot.PrivateSidecars[0].PrepullCommand, selftestCommand)
	}
	if !slices.Equal(resource.CompositionSnapshot.PrivateSidecars[0].Command, manifest.Judger.SidecarCommand) {
		t.Fatalf("私有容器未使用 manifest 驻留命令: got=%v want=%v", resource.CompositionSnapshot.PrivateSidecars[0].Command, manifest.Judger.SidecarCommand)
	}
	resource.CompositionSnapshot.PrivateSidecars[0].Command[0] = "changed-copy"
	if manifest.Judger.SidecarCommand[0] != "custom-hold" {
		t.Fatal("私有容器驻留命令与 manifest 共享切片")
	}
	manifest.Judger.SidecarCommand = nil
	if _, _, err := platformJudgerResourceSpec(nil, manifest, "registry.example/judger/custom@sha256:test"); err == nil {
		t.Fatal("缺少驻留命令不应被隐式 sleep 替代")
	}
	manifest.Judger.SidecarCommand = []string{"custom-hold", "--foreground"}
	manifest.Selftest = nil
	if _, _, err := platformJudgerResourceSpec(nil, manifest, "registry.example/judger/custom@sha256:test"); err == nil {
		t.Fatal("缺少自检命令不应被隐式预拉取命令替代")
	}
}

// TestPlatformJudgerResourceSpecRejectsIncompleteManifest 验证未声明执行契约的镜像不会以隐式默认值进入目录。
func TestPlatformJudgerResourceSpecRejectsIncompleteManifest(t *testing.T) {
	manifest := platformJudgerManifest{Name: "incomplete"}
	manifest.Judger.Type = "testcase"
	manifest.Resources.TimeoutSeconds = 60
	if _, _, err := platformJudgerResourceSpec(nil, manifest, "registry.example/judger/incomplete@sha256:test"); err == nil {
		t.Fatal("缺少 runtime_code/command 等声明的判题器不应被接受")
	}
}

// TestPlatformJudgerManifestsDeclareProcessCommands 验证真实目录的驻留与预拉取命令均来自镜像声明。
func TestPlatformJudgerManifestsDeclareProcessCommands(t *testing.T) {
	root := filepath.Join("..", "..", "..", "images")
	entries, err := os.ReadDir(filepath.Join(root, "judger"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		t.Run(entry.Name(), func(t *testing.T) {
			var manifest platformJudgerManifest
			if err := readPlatformManifest(filepath.Join(root, "judger", entry.Name(), "manifest.yaml"), &manifest); err != nil {
				t.Fatal(err)
			}
			composition, resource, err := platformJudgerResourceSpec(nil, manifest, "registry.example/judger/"+entry.Name()+"@sha256:test")
			if err != nil {
				t.Fatal(err)
			}
			if entry.Name() == "static-scan" && (len(composition.Runtimes) != 0 || resource.GenesisRef != "" || resource.ExecTarget != "workspace/static-scan" || composition.AccessProfile != contracts.SandboxAccessJudgePrivate) {
				t.Fatal("static-scan must run in a private workspace without a chain")
			}
			if _, ok := resource.Selftest["behavioral"]; ok {
				t.Fatal("CI scripts reached the platform selftest")
			}
			if entry.Name() == "testcase-evm" {
				checks := resource.Selftest["commands"].([]toolManifestSelftestCommand)
				if len(checks) != 2 || checks[1].Name != "private-chain-rpc" || resource.CompositionSnapshot.PrivateSidecars[0].RuntimeBinding == nil {
					t.Fatal("missing EVM runtime verification")
				}
			}
			command, err := platformManifestSelftestCommand(manifest.Selftest)
			if err != nil {
				t.Fatal(err)
			}
			if len(resource.CompositionSnapshot.PrivateSidecars) != 1 || !slices.Equal(resource.CompositionSnapshot.PrivateSidecars[0].Command, manifest.Judger.SidecarCommand) || !slices.Equal(resource.CompositionSnapshot.PrivateSidecars[0].PrepullCommand, command) {
				t.Fatalf("真实目录命令与声明不一致: %+v", resource.CompositionSnapshot.PrivateSidecars)
			}
		})
	}
}
