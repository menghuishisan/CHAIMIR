// platform_catalog_seed 负责同步平台级镜像目录；验收业务夹具不参与该流程。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/judge"
	"chaimir/internal/modules/sandbox"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/jsonvalue"
	"github.com/jackc/pgx/v5"
	"sigs.k8s.io/yaml"
)

type platformRuntimeManifest struct {
	SchemaVersion                      int `json:"schema_version"`
	Category, Name, Image, Description string
	Labels                             map[string]string `json:"labels"`
	Source                             map[string]any    `json:"source"`
	Upstream                           map[string]any    `json:"upstream"`
	DataDriven                         bool              `json:"data_driven"`
	EnvKeys                            map[string]any    `json:"env_keys"`
	RpcExposure                        map[string]any    `json:"rpc_exposure"`
	SecurityExceptions                 []map[string]any  `json:"security_exceptions"`
	StudentAccess                      map[string]any    `json:"student_access"`
	Build                              map[string]any    `json:"build"`
	Toolchain                          manifestToolchain `json:"toolchain"`
	GenesisBaked                       bool              `json:"genesis_baked"`
	Infra                              map[string]any    `json:"infra"`
	Runtime                            struct {
		Eco                   string         `json:"eco"`
		AdapterLevel          int16          `json:"adapter_level"`
		RuntimeConfigRequired bool           `json:"runtime_config_required"`
		CommandSchema         map[string]any `json:"command_schema"`
		Workload              struct {
			Env            []workload.EnvVarSpec    `json:"env"`
			InitContainers []workload.ComponentSpec `json:"init_containers"`
			ReadinessProbe *workload.ProbeSpec      `json:"readiness_probe"`
		} `json:"workload"`
		ProtocolSelftest struct {
			Command []string `json:"command"`
		} `json:"protocol_selftest"`
		InitAssets []sandbox.InitAssetSpec `json:"init_assets"`
		Native     struct {
			Helper         string              `json:"helper"`
			Profile        string              `json:"profile"`
			ExecTarget     string              `json:"exec_target"`
			ResetStrategy  string              `json:"reset_strategy"`
			MountWorkspace bool                `json:"mount_workspace"`
			Actions        map[string][]string `json:"actions"`
		} `json:"native"`
	} `json:"runtime"`
	SupplyChain        map[string]any                `json:"supply_chain"`
	SecretsRequired    []manifestSecretRequirement   `json:"secrets_required"`
	Capabilities       sandbox.CapabilityConstraints `json:"capabilities"`
	Ports              []toolManifestPort            `json:"ports"`
	Security           toolManifestSecurity          `json:"security"`
	Resources          toolManifestResources         `json:"resources"`
	Selftest           map[string]any                `json:"selftest"`
	CapabilitySelftest map[string]any                `json:"capability_selftest"`
}
type platformJudgerManifest struct {
	SchemaVersion                      int `json:"schema_version"`
	Category, Name, Image, Description string
	Labels                             map[string]string             `json:"labels"`
	Source                             map[string]any                `json:"source"`
	Upstream                           map[string]any                `json:"upstream"`
	DataDriven                         bool                          `json:"data_driven"`
	Toolchain                          manifestToolchain             `json:"toolchain"`
	Capabilities                       sandbox.CapabilityConstraints `json:"capabilities"`
	Ports                              []toolManifestPort            `json:"ports"`
	SecurityExceptions                 []map[string]any              `json:"security_exceptions"`
	StudentAccess                      map[string]any                `json:"student_access"`
	Build                              map[string]any                `json:"build"`
	SupplyChain                        map[string]any                `json:"supply_chain"`
	Judger                             struct {
		Type                string                           `json:"type"`
		RuntimeSelftest     *toolManifestSelftestCommand     `json:"runtime_selftest"`
		RuntimeBinding      *contracts.SandboxRuntimeBinding `json:"runtime_binding"`
		RuntimeCode         string                           `json:"runtime_code"`
		GenesisRef          string                           `json:"genesis_ref"`
		Command             []string                         `json:"command"`
		SidecarCommand      []string                         `json:"sidecar_command"`
		ExecTarget          string                           `json:"exec_target"`
		Env                 []workload.EnvVarSpec            `json:"env"`
		SuiteArchiveName    string                           `json:"suite_archive_name"`
		Modes               []string                         `json:"modes"`
		OutputContract      map[string]any                   `json:"output_contract"`
		LeaksExpectedValues bool                             `json:"leaks_expected_values"`
	} `json:"judger"`
	Security  toolManifestSecurity  `json:"security"`
	Selftest  map[string]any        `json:"selftest"`
	Resources toolManifestResources `json:"resources"`
}

type platformInfraManifest struct {
	SchemaVersion                      int `json:"schema_version"`
	Category, Name, Image, Description string
	Labels                             map[string]string             `json:"labels"`
	Source                             map[string]any                `json:"source"`
	Upstream                           map[string]any                `json:"upstream"`
	DataDriven                         bool                          `json:"data_driven"`
	EnvKeys                            map[string]any                `json:"env_keys"`
	SecurityExceptions                 []map[string]any              `json:"security_exceptions"`
	StudentAccess                      map[string]any                `json:"student_access"`
	Build                              map[string]any                `json:"build"`
	PrivateDelivery                    map[string]any                `json:"private_delivery"`
	DataVolumes                        []map[string]any              `json:"data_volumes"`
	Backup                             map[string]any                `json:"backup"`
	Network                            map[string]any                `json:"network"`
	Capabilities                       sandbox.CapabilityConstraints `json:"capabilities"`
	Infra                              struct {
		EcoTags               []string          `json:"eco_tags"`
		Bindings              []manifestBinding `json:"bindings"`
		Roles                 []string          `json:"roles"`
		RuntimeConfigRequired bool              `json:"runtime_config_required"`
		CommandSchema         map[string]any    `json:"command_schema"`
		ResourceSpec          map[string]any    `json:"resource_spec"`
	} `json:"infra"`
	Ports           []toolManifestPort          `json:"ports"`
	Security        toolManifestSecurity        `json:"security"`
	Resources       toolManifestResources       `json:"resources"`
	Selftest        map[string]any              `json:"selftest"`
	SupplyChain     map[string]any              `json:"supply_chain"`
	SecretsRequired []manifestSecretRequirement `json:"secrets_required"`
}

// manifestSecretRequirement 描述 manifest 对平台 Secret 键的最小运行期引用。
type manifestSecretRequirement struct {
	Component    string `json:"component"`
	Env          string `json:"env"`
	SecretKey    string `json:"secret_key"`
	Source       string `json:"source"`
	RuntimeValue string `json:"runtime_value"`
}

// seedPlatformCatalog 是正式迁移初始化的一部分,与验收业务夹具完全分离。
func seedPlatformCatalog(ctx context.Context, database *db.DB, sandboxConfig config.SandboxConfig) error {
	root, err := platformImagesRoot()
	if err != nil {
		return err
	}
	if err := database.WithPrivilegedModuleTx(ctx, "sandbox", func(ctx context.Context, tx pgx.Tx) error {
		if err := syncPlatformRuntime(ctx, tx, root, sandboxConfig); err != nil {
			return err
		}
		if err := syncPlatformTools(ctx, tx, root, sandboxConfig); err != nil {
			return err
		}
		if err := syncPlatformInfra(ctx, tx, root, sandboxConfig); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	return syncPlatformJudgers(ctx, database, root, sandboxConfig)
}

// platformImagesRoot 从当前工作目录向上定位仓库 images 根目录。
func platformImagesRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("读取当前工作目录失败: %w", err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, "images")
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	return "", fmt.Errorf("未找到 images 目录")
}

// readPlatformManifest 读取并解析平台镜像 manifest。
func readPlatformManifest(path string, out any) error {
	raw, err := readSeedFile(path)
	if err != nil {
		return fmt.Errorf("读取 manifest 失败 %s: %w", path, err)
	}
	if err := yaml.UnmarshalStrict(raw, out); err != nil {
		return fmt.Errorf("解析 manifest 失败 %s: %w", path, err)
	}
	var capabilities *sandbox.CapabilityConstraints
	switch manifest := out.(type) {
	case *platformRuntimeManifest:
		capabilities = &manifest.Capabilities
	case *platformJudgerManifest:
		capabilities = &manifest.Capabilities
	}
	if capabilities != nil {
		if err := capabilities.Normalize(); err != nil {
			return fmt.Errorf("manifest 能力无效 %s: %w", path, err)
		}
	}
	return nil
}

// readSandboxInfraManifest 先按用途分流，非沙箱清单不套用沙箱组件契约。
func readSandboxInfraManifest(path string) (*platformInfraManifest, error) {
	raw, err := readSeedFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 manifest 失败 %s: %w", path, err)
	}
	var header struct {
		Labels map[string]string `json:"labels"`
	}
	if err := yaml.Unmarshal(raw, &header); err != nil {
		return nil, fmt.Errorf("解析 manifest 用途失败 %s: %w", path, err)
	}
	if strings.TrimSpace(header.Labels["chaimir.io/scope"]) != "sandbox" {
		return nil, nil
	}
	var manifest platformInfraManifest
	if err := yaml.UnmarshalStrict(raw, &manifest); err != nil {
		return nil, fmt.Errorf("解析沙箱基础设施 manifest 失败 %s: %w", path, err)
	}
	if err := manifest.Capabilities.Normalize(); err != nil {
		return nil, fmt.Errorf("沙箱基础设施能力无效 %s: %w", path, err)
	}
	return &manifest, nil
}

// manifestDeployable 读取供应链 manifest 的发布门禁。
func manifestDeployable(supply map[string]any) bool {
	value, ok := supply["deployable"]
	if !ok {
		return true
	}
	flag, ok := value.(bool)
	return !ok || flag
}

// manifestBlockReason 读取 manifest 声明的不可部署原因。
func manifestBlockReason(supply map[string]any) string {
	value, ok := supply["block_reason"]
	if !ok {
		return ""
	}
	reason, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(reason)
}

// syncPlatformRuntime 同步全部运行时目录。基础镜像/工作负载门禁与原生链动作门禁分离；只有 manifest 明确声明不可部署时才停用。
func syncPlatformRuntime(ctx context.Context, tx pgx.Tx, root string, sandboxConfig config.SandboxConfig) error {
	entries, err := os.ReadDir(filepath.Join(root, "runtime"))
	if err != nil {
		return fmt.Errorf("读取运行时目录失败: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, "runtime", entry.Name(), "manifest.yaml")
		var m platformRuntimeManifest
		if err := readPlatformManifest(path, &m); err != nil {
			return err
		}
		if m.Category != "runtime" || m.Name != entry.Name() || m.Image != "runtime/"+entry.Name() || m.Runtime.Eco == "" {
			return fmt.Errorf("运行时 manifest 标识不一致: %s", path)
		}
		imageURL, proven := sandboxConfig.AttestedImage(m.Image)
		status := sandbox.RuntimeStatusAvailable
		reason := "运行时镜像尚未完成平台自检"
		var adapterSpec map[string]any
		if !manifestDeployable(m.SupplyChain) {
			status = 3
			reason = manifestBlockReason(m.SupplyChain)
			if reason == "" {
				reason = "镜像 manifest 已声明不可部署"
			}
		} else if !proven {
			reason = "运行时镜像缺少当前环境不可变证明"
		} else {
			archiveImage, archiveProven := sandboxConfig.AttestedImage("tool/workspace")
			if !archiveProven {
				reason = "平台私有归档能力镜像缺少不可变证明"
			} else {
				adapterSpec, err = genericRuntimeAdapterSpec(m, archiveImage, sandboxConfig)
				if err != nil {
					return fmt.Errorf("生成运行时 %s 适配器失败: %w", m.Name, err)
				}
				if m.Runtime.AdapterLevel >= sandbox.RuntimeAdapterLevelStandard {
					if capabilityReason := runtimeManifestCapabilityReason(m); capabilityReason != "" {
						reason = capabilityReason
						adapterSpec = nil
					}
				}
			}
		}
		queueSelftest := adapterSpec != nil && status == sandbox.RuntimeStatusAvailable
		if adapterSpec == nil {
			status = sandbox.RuntimeStatusDisabled
			adapterSpec = map[string]any{"disabled_reason": reason}
		}
		spec, err := json.Marshal(adapterSpec)
		if err != nil {
			return fmt.Errorf("编码运行时适配器状态失败: %w", err)
		}
		runtimeID := platformCatalogRuntimeID(m.Name)
		capabilityImpl := runtimeCapabilityImpl(m)
		var typedSpec sandbox.AdapterSpec
		if err := jsonvalue.DecodeKnownFields(spec, &typedSpec); err != nil {
			return err
		}
		executionDigest, err := sandbox.RuntimeExecutionDigest(m.Runtime.Eco, m.Runtime.AdapterLevel, typedSpec, capabilityImpl, "")
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO runtime (id,code,name,eco,adapter_level,adapter_spec,capability_impl,execution_digest,status)
VALUES ($1,$2,$3,$4,$5,$6,$7,decode($8::text,'hex'),$9)
ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name,eco=EXCLUDED.eco,adapter_level=EXCLUDED.adapter_level,adapter_spec=EXCLUDED.adapter_spec,capability_impl=EXCLUDED.capability_impl,execution_digest=EXCLUDED.execution_digest,
status=CASE WHEN runtime.execution_digest IS DISTINCT FROM EXCLUDED.execution_digest THEN EXCLUDED.status ELSE runtime.status END RETURNING id`,
			runtimeID, m.Name, m.Description, m.Runtime.Eco, m.Runtime.AdapterLevel, spec, capabilityImpl, executionDigest, status).Scan(&runtimeID); err != nil {
			return fmt.Errorf("同步运行时 %s 失败: %w", m.Name, err)
		}
		if !proven {
			continue
		}
		if err := execJSON(ctx, tx, `INSERT INTO runtime_image (id,runtime_id,image_url,version,status)
VALUES ($1,$2,$3,$4,1) ON CONFLICT (runtime_id,image_url) DO NOTHING`,
			platformCatalogRuntimeImageID(m.Name, imageURL), runtimeID, imageURL, workload.ImageDisplayVersion(imageURL)); err != nil {
			return fmt.Errorf("同步运行时镜像 %s 失败: %w", m.Name, err)
		}
		if queueSelftest {
			if err := execJSON(ctx, tx, `INSERT INTO runtime_verification (runtime_id,image_id,execution_digest,selftest_status,selftest_detail)
SELECT r.id,i.id,r.execution_digest,1,'{"result":"queued"}' FROM runtime r JOIN runtime_image i ON i.runtime_id=r.id
WHERE r.id=$1 AND i.image_url=$2 AND r.status=1 AND i.status=1 ON CONFLICT DO NOTHING`, runtimeID, imageURL); err != nil {
				return fmt.Errorf("登记运行时镜像自检 %s 失败: %w", m.Name, err)
			}
		}
	}
	return nil
}

// syncPlatformTools 缺少镜像证明时停用对应工具，配置错误须在同步时暴露。
func syncPlatformTools(ctx context.Context, tx pgx.Tx, root string, sandboxConfig config.SandboxConfig) error {
	entries, err := os.ReadDir(filepath.Join(root, "tool"))
	if err != nil {
		return fmt.Errorf("读取工具目录失败: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		m, err := readToolManifest(filepath.Join(root, "tool", entry.Name(), "manifest.yaml"))
		if err != nil {
			return err
		}
		if strings.EqualFold(strings.TrimSpace(m.Labels["chaimir.io/exposure"]), "platform-private") {
			continue
		}
		kind, err := toolKindFromManifest(m.Tool.Kind)
		if err != nil {
			return fmt.Errorf("工具 %s 类型无效: %w", m.Name, err)
		}
		status := sandbox.ToolStatusDisabled
		reason := manifestBlockReason(m.SupplyChain)
		if reason == "" {
			reason = "镜像证明尚未通过平台门禁"
		}
		resource := map[string]any{"disabled_reason": reason}
		if imageURL, proven := sandboxConfig.AttestedImage(m.Image); proven && manifestDeployable(m.SupplyChain) {
			generated, err := toolResourceSpecFromManifest(sandboxConfig, m, imageURL, kind)
			switch {
			case errors.Is(err, errComponentImageUnavailable):
				resource["disabled_reason"] = err.Error()
			case err != nil:
				return fmt.Errorf("生成工具 %s 工作负载失败: %w", m.Name, err)
			default:
				resource, status = generated, sandbox.ToolStatusAvailable
			}
		}
		resourceJSON, err := json.Marshal(resource)
		if err != nil {
			return err
		}
		if err := execJSON(ctx, tx, `INSERT INTO tool (id,code,name,kind,eco_tags,resource_spec,status) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name,kind=EXCLUDED.kind,eco_tags=EXCLUDED.eco_tags,resource_spec=EXCLUDED.resource_spec,status=EXCLUDED.status`, platformCatalogToolID(m.Name), m.Name, manifestDisplayName(m), kind, m.Tool.EcoTags, resourceJSON, status); err != nil {
			return fmt.Errorf("同步工具 %s 失败: %w", m.Name, err)
		}
	}
	return nil
}

// syncPlatformInfra 只将 sandbox 范围的基础设施转换为教师可选的 infra 组件。
// 其余 scope 属于部署、构建或平台控制面，不进入教师沙箱编排目录。
func syncPlatformInfra(ctx context.Context, tx pgx.Tx, root string, sandboxConfig config.SandboxConfig) error {
	entries, err := os.ReadDir(filepath.Join(root, "infra"))
	if err != nil {
		return fmt.Errorf("读取基础设施目录失败: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, "infra", entry.Name(), "manifest.yaml")
		manifest, err := readSandboxInfraManifest(path)
		if err != nil {
			return err
		}
		if manifest == nil {
			continue
		}
		if manifest.Category != "infra" || manifest.Name != entry.Name() || manifest.Image != "infra/"+entry.Name() {
			return fmt.Errorf("基础设施 manifest 标识不一致: %s", path)
		}
		imageURL, proven := sandboxConfig.AttestedImage(manifest.Image)
		status := int16(2)
		reason := manifestBlockReason(manifest.SupplyChain)
		if reason == "" {
			reason = "基础设施镜像尚未通过平台门禁"
		}
		resource := map[string]any{"disabled_reason": reason}
		if proven && manifestDeployable(manifest.SupplyChain) {
			generated, generateErr := infraResourceSpecFromManifest(sandboxConfig, *manifest, imageURL)
			if generateErr != nil {
				return fmt.Errorf("基础设施 %s 工作负载声明无效: %w", manifest.Name, generateErr)
			}
			resource = generated
			status = 1
		}
		resourceJSON, err := json.Marshal(resource)
		if err != nil {
			return fmt.Errorf("编码基础设施 %s 工作负载失败: %w", manifest.Name, err)
		}
		if err := execJSON(ctx, tx, `INSERT INTO tool (id,code,name,kind,eco_tags,resource_spec,status) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name,kind=EXCLUDED.kind,eco_tags=EXCLUDED.eco_tags,resource_spec=EXCLUDED.resource_spec,status=EXCLUDED.status`, platformCatalogInfraID(manifest.Name), manifest.Name, manifest.Description, contracts.SandboxToolKindInfra, manifest.Infra.EcoTags, resourceJSON, status); err != nil {
			return fmt.Errorf("同步基础设施 %s 失败: %w", manifest.Name, err)
		}
	}
	return nil
}

// infraResourceSpecFromManifest 规范化 manifest 明确声明的基础设施 WorkloadSpec。
// 基础设施启动命令、环境、挂载和探针都属于镜像契约，不能由 seed 隐式合成。
func infraResourceSpecFromManifest(sandboxConfig config.SandboxConfig, manifest platformInfraManifest, imageURL string) (map[string]any, error) {
	if len(manifest.Infra.ResourceSpec) == 0 {
		return nil, fmt.Errorf("基础设施必须声明 infra.resource_spec")
	}
	spec, err := normalizeExplicitToolResourceSpec(sandboxConfig, manifest.Infra.ResourceSpec, imageURL, manifest.Selftest, manifest.SecretsRequired)
	if err != nil {
		return nil, err
	}
	spec["bindings"] = manifest.Infra.Bindings
	spec["capabilities"] = manifest.Capabilities
	if err := validateGeneratedToolResourceSpec(spec, contracts.SandboxToolKindInfra); err != nil {
		return nil, err
	}
	return spec, nil
}

func platformManifestSelftestCommand(raw map[string]any) ([]string, error) {
	checks, err := manifestChecks(raw)
	if err != nil || len(checks) == 0 {
		return nil, err
	}
	return slices.Clone(checks[0].Command), nil
}

// behavioral 脚本只供 CI 使用，不进入平台执行命令。
func manifestChecks(raw map[string]any) ([]toolManifestSelftestCommand, error) {
	if raw["commands"] == nil {
		return nil, nil
	}
	data, err := json.Marshal(raw["commands"])
	if err != nil {
		return nil, err
	}
	var checks []toolManifestSelftestCommand
	if err := jsonvalue.DecodeKnownFields(data, &checks); err != nil {
		return nil, fmt.Errorf("selftest.commands 结构非法: %w", err)
	}
	for _, check := range checks {
		if strings.TrimSpace(check.Name) == "" || !workload.ValidCommand(check.Command) {
			return nil, fmt.Errorf("selftest.commands 命令无效")
		}
	}
	return checks, nil
}

// secretEnvFromManifest 将 manifest 的密钥需求转换为受控 SecretKeyRef 声明。
func secretEnvFromManifest(requirements []manifestSecretRequirement, component string) ([]workload.SecretEnvVarSpec, error) {
	component = strings.TrimSpace(component)
	if component == "" {
		return nil, fmt.Errorf("secret 注入目标组件不能为空")
	}
	out := make([]workload.SecretEnvVarSpec, 0, len(requirements))
	seen := map[string]struct{}{}
	for _, requirement := range requirements {
		if declared := strings.TrimSpace(requirement.Component); declared == "" || declared != component {
			return nil, fmt.Errorf("secret %s 必须显式归属组件 %s", strings.TrimSpace(requirement.Env), component)
		}
		name := strings.TrimSpace(requirement.Env)
		secretKey := strings.TrimSpace(requirement.SecretKey)
		if name == "" || secretKey == "" {
			return nil, fmt.Errorf("secret 引用必须同时声明 env 和 secret_key")
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("secret 环境变量重复声明: %s", name)
		}
		seen[name] = struct{}{}
		out = append(out, workload.SecretEnvVarSpec{Name: name, SecretName: "chaimir-secret", SecretKey: secretKey})
	}
	return out, nil
}

// syncPlatformJudgers 通过 M2 唯一编译器冻结平台判题器环境，绝不在迁移中手写快照。
func syncPlatformJudgers(ctx context.Context, database *db.DB, root string, sandboxConfig config.SandboxConfig) error {
	entries, err := os.ReadDir(filepath.Join(root, "judger"))
	if err != nil {
		return fmt.Errorf("读取判题器目录失败: %w", err)
	}
	type catalogJudger struct {
		id            int64
		code          string
		name          string
		typ           int16
		runtimeNeeded bool
		timeout       int32
		resource      judge.JudgerResourceSpec
	}
	store := sandbox.NewStore(database)
	runtimes, err := platformRuntimeVersions(ctx, database, sandboxConfig)
	if err != nil {
		return err
	}
	var items []catalogJudger
	genesisRefs := map[string]string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		var m platformJudgerManifest
		path := filepath.Join(root, "judger", entry.Name(), "manifest.yaml")
		if err := readPlatformManifest(path, &m); err != nil {
			return err
		}
		if m.Category != "judger" || m.Name != entry.Name() || m.Image != "judger/"+entry.Name() {
			return fmt.Errorf("判题器 manifest 标识不一致: %s", path)
		}
		genesisRefs[m.Name] = strings.TrimSpace(m.Judger.GenesisRef)
		imageURL, proven := sandboxConfig.AttestedImage(m.Image)
		if !manifestDeployable(m.SupplyChain) {
			return fmt.Errorf("判题器 %s 已声明不可部署,必须先完成安全替代实现", m.Name)
		}
		resource := judge.JudgerResourceSpec{}
		composition, execution, resourceErr := platformJudgerResourceSpec(runtimes, m, imageURL)
		if resourceErr != nil {
			return fmt.Errorf("生成判题器 %s 执行契约失败: %w", m.Name, resourceErr)
		}
		// 未就绪记录仅在唯一快照的 Spec 保留声明,无摘要时不得执行。
		resource = execution
		if proven {
			pending := runtimes.pending(composition.Runtimes)
			if pending == "" {
				snapshot, compileErr := sandbox.CompilePlatformSandboxComposition(ctx, store, sandboxConfig, composition, execution.CompositionSnapshot.PrivateSidecars)
				if compileErr != nil {
					return fmt.Errorf("编译判题器 %s 组合快照失败: %w", m.Name, compileErr)
				}
				execution.CompositionSnapshot = snapshot
				execution.DisabledReason = "判题器等待平台自检"
				resource = execution
			} else {
				resource.DisabledReason = fmt.Sprintf("运行时 %s 尚未完成平台自检", pending)
			}
		} else {
			resource.DisabledReason = "判题器镜像缺少当前环境不可变证明"
		}
		items = append(items, catalogJudger{id: platformJudgerID(m.Name), code: m.Name, name: m.Description, typ: platformJudgerType(m.Judger.Type), runtimeNeeded: strings.TrimSpace(m.Judger.RuntimeCode) != "", timeout: m.Resources.TimeoutSeconds, resource: resource})
	}
	items = append(items, catalogJudger{
		id: platformJudgerID(contracts.JudgerCodeTheoryQuestion), code: contracts.JudgerCodeTheoryQuestion, name: "理论题判分",
		typ: 7, timeout: 30,
		resource: judge.JudgerResourceSpec{},
	})
	onchainResource := judge.JudgerResourceSpec{}
	onchainComposition := contracts.SandboxCompositionSpec{ID: "judge:onchain-assert", Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "source-chain", Code: "evm-foundry", ImageVersion: runtimes["evm-foundry"].version}}, AccessProfile: contracts.SandboxAccessJudgePrivate}
	genesisRef := strings.TrimSpace(genesisRefs["testcase-evm"])
	if genesisRef == "" {
		return fmt.Errorf("onchain-assert 缺少 testcase-evm manifest 的 genesis_ref")
	}
	onchainResource = judge.JudgerResourceSpec{
		CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: onchainComposition},
		GenesisRef:          genesisRef, MaxRetries: 1,
		DisabledReason: "判题环境尚未准备完成",
	}
	if runtimes.pending(onchainComposition.Runtimes) == "" {
		snapshot, compileErr := sandbox.CompilePlatformSandboxComposition(ctx, store, sandboxConfig, onchainComposition, nil)
		if compileErr != nil {
			return fmt.Errorf("编译链上断言组合快照失败: %w", compileErr)
		}
		onchainResource.CompositionSnapshot = snapshot
		onchainResource.DisabledReason = "判题器等待平台自检"
	}
	items = append(items, catalogJudger{id: platformJudgerID("onchain-assert"), code: "onchain-assert", name: "链上状态断言判题器", typ: 2, runtimeNeeded: true, timeout: 60, resource: onchainResource})
	return database.WithPrivilegedModuleTx(ctx, "judge", func(ctx context.Context, tx pgx.Tx) error {
		for _, item := range items {
			resourceJSON, marshalErr := item.resource.StorageJSON()
			if marshalErr != nil {
				return fmt.Errorf("编码判题器 %s 执行事实失败: %w", item.code, marshalErr)
			}
			if err := execJSON(ctx, tx, `
INSERT INTO judger (id,code,name,type,runtime_required,timeout_sec,resource_spec,composition_digest,selftest_status,status)
VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),1,2)
ON CONFLICT (code) DO UPDATE SET
  name=EXCLUDED.name, type=EXCLUDED.type,
  runtime_required=EXCLUDED.runtime_required, timeout_sec=EXCLUDED.timeout_sec,
  (resource_spec, composition_digest, selftest_status, status) = (
    SELECT CASE WHEN changed THEN EXCLUDED.resource_spec ELSE judger.resource_spec END,
           CASE WHEN changed THEN EXCLUDED.composition_digest ELSE judger.composition_digest END,
           CASE WHEN changed THEN EXCLUDED.selftest_status ELSE judger.selftest_status END,
           CASE WHEN changed THEN EXCLUDED.status ELSE judger.status END
    FROM (SELECT (judger.type, judger.runtime_required, judger.timeout_sec, judger.resource_spec - 'disabled_reason', judger.composition_digest)
      IS DISTINCT FROM (EXCLUDED.type, EXCLUDED.runtime_required, EXCLUDED.timeout_sec, EXCLUDED.resource_spec - 'disabled_reason', EXCLUDED.composition_digest) AS changed) AS execution
  ), updated_at=now()`, item.id, item.code, item.name, item.typ, item.runtimeNeeded, item.timeout, resourceJSON, item.resource.CompositionSnapshot.Digest); err != nil {
				return fmt.Errorf("同步判题器 %s 失败: %w", item.code, err)
			}
		}
		return nil
	})
}

type runtimeVersions map[string]runtimeVersion

type runtimeVersion struct {
	version string
	ready   bool
}

// 同一地址可能已由管理员登记。版本必须取自已保存的记录，不能重新推算。
func platformRuntimeVersions(ctx context.Context, database *db.DB, cfg config.SandboxConfig) (runtimeVersions, error) {
	versions := make(runtimeVersions)
	err := database.WithPrivilegedModuleTx(ctx, "sandbox", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT r.code, i.image_url, i.version, r.status=1 AND i.status=1 AND i.selftest_status=2
FROM runtime r JOIN runtime_image_readiness i ON i.runtime_id=r.id WHERE i.image_url=ANY($1::text[])`, cfg.AdmittedImageURLs())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var code, url string
			var item runtimeVersion
			if err := rows.Scan(&code, &url, &item.version, &item.ready); err != nil {
				return err
			}
			if selected, ok := cfg.AttestedImage("runtime/" + code); ok && selected == url {
				versions[code] = item
			}
		}
		return rows.Err()
	})
	return versions, err
}

func (versions runtimeVersions) pending(refs []contracts.CompositionRuntimeRef) string {
	for _, ref := range refs {
		if !versions[ref.Code].ready {
			return ref.Code
		}
	}
	return ""
}

// platformJudgerResourceSpec 把判题器 manifest 转成待编译的组合声明和受控执行策略。
func platformJudgerResourceSpec(runtimes runtimeVersions, manifest platformJudgerManifest, imageURL string) (contracts.SandboxCompositionSpec, judge.JudgerResourceSpec, error) {
	if strings.TrimSpace(manifest.Judger.Type) == "" {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("manifest 未声明 judger.type")
	}
	runtimeCode := strings.TrimSpace(manifest.Judger.RuntimeCode)
	if !workload.ValidNonShellCommand(manifest.Judger.Command) {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("manifest 未声明有效 judger.command")
	}
	if !workload.ValidNonShellCommand(manifest.Judger.SidecarCommand) {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("manifest 未声明有效 judger.sidecar_command")
	}
	checks, err := manifestChecks(manifest.Selftest)
	if err != nil {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, err
	}
	if len(checks) == 0 {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("判题器必须声明 selftest.commands")
	}
	prepullCommand := slices.Clone(checks[0].Command)
	binding, probe := manifest.Judger.RuntimeBinding, manifest.Judger.RuntimeSelftest
	if (binding == nil) != (probe == nil) || binding != nil && (runtimeCode == "" || binding.RuntimeInstance != "source-chain" || strings.TrimSpace(probe.Name) == "" || !workload.ValidCommand(probe.Command)) {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("judger.runtime_binding 必须与具名运行时和 runtime_selftest 一起声明")
	}
	if probe != nil {
		checks = append(checks, *probe)
	}
	genesisRef := strings.TrimSpace(manifest.Judger.GenesisRef)
	if (genesisRef == "") != (runtimeCode == "") {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("judger.genesis_ref 和 judger.runtime_code 必须同时声明或同时省略")
	}
	execTarget := strings.TrimSpace(manifest.Judger.ExecTarget)
	if execTarget != "workspace/"+manifest.Name {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("judger.exec_target 必须指向工作区中的判题容器")
	}
	if manifest.Resources.TimeoutSeconds <= 0 {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("manifest 未声明有效 resources.timeout_seconds")
	}
	suiteName := strings.TrimSpace(manifest.Judger.SuiteArchiveName)
	if suiteName == "" {
		return contracts.SandboxCompositionSpec{}, judge.JudgerResourceSpec{}, fmt.Errorf("manifest 未声明 judger.suite_archive_name")
	}
	env := make([]contracts.SandboxEnvVarSpec, len(manifest.Judger.Env))
	for i, value := range manifest.Judger.Env {
		env[i] = contracts.SandboxEnvVarSpec{Name: value.Name, Value: value.Value}
	}
	readOnly := manifest.Security.ReadOnlyRootFilesystem
	component := contracts.SandboxPrivateSidecarSpec{
		RuntimeBinding:         manifest.Judger.RuntimeBinding,
		Name:                   manifest.Name,
		ImageURL:               imageURL,
		Command:                append([]string(nil), manifest.Judger.SidecarCommand...),
		Env:                    env,
		Workdir:                "/judge",
		Resources:              contracts.SandboxResourceSpec{Requests: map[string]string{"cpu": manifest.Resources.CPURequest, "memory": manifest.Resources.MemoryRequest}, Limits: map[string]string{"cpu": manifest.Resources.CPULimit, "memory": manifest.Resources.MemoryLimit}},
		ReadOnlyRootFilesystem: &readOnly,
		Labels:                 map[string]string{"chaimir.io/student-access": "false", "chaimir.io/sensitivity": "judge-private"},
		MountWorkspace:         func() *bool { value := true; return &value }(),
		MountDomains:           []string{sandbox.VolumeDomainJudgePrivate},
		EphemeralMounts:        []contracts.SandboxEphemeralMountSpec{{Name: "judge-workdir", MountPath: "/judge"}, {Name: "judge-tmp", MountPath: "/tmp"}},
		PrepullCommand:         prepullCommand,
	}
	composition := contracts.SandboxCompositionSpec{ID: "judge:" + manifest.Name, AccessProfile: contracts.SandboxAccessJudgePrivate}
	if runtimeCode != "" {
		composition.Runtimes = []contracts.CompositionRuntimeRef{{InstanceCode: "source-chain", Code: runtimeCode, ImageVersion: runtimes[runtimeCode].version}}
	}
	return composition, judge.JudgerResourceSpec{
		CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: composition, PrivateSidecars: []contracts.SandboxPrivateSidecarSpec{component}},
		GenesisRef:          genesisRef,
		Command:             append([]string(nil), manifest.Judger.Command...),
		ExecTarget:          execTarget,
		MaxRetries:          1,
		SuiteArchiveName:    suiteName,
		Selftest:            map[string]any{"commands": checks},
	}, nil
}

// platformJudgerType 把清单里的判题器类型换成库里的编号:static-scan 为静态扫描(4),其余为测试用例判题(1)。
func platformJudgerType(raw string) int16 {
	if strings.EqualFold(strings.TrimSpace(raw), "static-scan") {
		return 4
	}
	return 1
}

// platformJudgerID 按判题器编码派生稳定编号,重复执行种子时同一判题器落到同一行。
func platformJudgerID(code string) int64 {
	return platformStableID("judger", code)
}
