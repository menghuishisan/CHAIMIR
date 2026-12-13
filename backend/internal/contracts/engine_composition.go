package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"chaimir/pkg/jsonvalue"
)

// SandboxAccessProfile 表示组合运行期的访问边界。
type SandboxAccessProfile string

const (
	SandboxAccessExperiment               SandboxAccessProfile = "experiment"
	SandboxAccessContestSolve             SandboxAccessProfile = "contest-solve"
	SandboxAccessContestBattle            SandboxAccessProfile = "contest-battle"
	SandboxAccessVulnerabilityPrevalidate SandboxAccessProfile = "vulnerability-prevalidate"
	SandboxAccessJudgePrivate             SandboxAccessProfile = "judge-private"
)

// Valid 校验访问配置是否属于平台支持的闭集。
func (p SandboxAccessProfile) Valid() bool {
	switch p {
	case SandboxAccessExperiment, SandboxAccessContestSolve, SandboxAccessContestBattle, SandboxAccessVulnerabilityPrevalidate, SandboxAccessJudgePrivate:
		return true
	default:
		return false
	}
}

// CompositionComponentRef 是教师显式选择或编译器自动展开的组件引用。
type CompositionComponentRef struct {
	Code      string         `json:"code"`
	Selection string         `json:"selection"`
	Params    map[string]any `json:"params,omitempty"`
}

// CompositionRuntimeRef 是组合中的一个命名 runtime 实例及其明确镜像版本。
type CompositionRuntimeRef struct {
	InstanceCode string         `json:"instance_code"`
	Code         string         `json:"runtime_code"`
	ImageVersion string         `json:"image_version"`
	Params       map[string]any `json:"params,omitempty"`
}

// CompositionLink 是组件之间唯一允许的内网连接声明。
type CompositionLink struct {
	SourceComponent string `json:"source_component"`
	SourceEndpoint  string `json:"source_endpoint"`
	TargetComponent string `json:"target_component"`
	TargetEndpoint  string `json:"target_endpoint"`
	Protocol        string `json:"protocol"`
	RequiredAtStart bool   `json:"required_at_start"`
	AccessScope     string `json:"access_scope"`
	ConfigBinding   string `json:"config_binding"`
}

// CompositionInitAsset 将追加归档绑定到运行时实例；租户编译只接受本租户引用。
// 平台共享素材由已自检运行时清单带入，启动时校验实际内容摘要并安全解包。
type CompositionInitAsset struct {
	Name                  string `json:"name"`
	SourceRef             string `json:"source_ref"`
	TargetRuntimeInstance string `json:"target_runtime_instance,omitempty"`
	TargetDomain          string `json:"target_domain"`
	ExpectedSHA256        string `json:"expected_sha256"`
}

// SandboxCompositionSpec 是单个环境的唯一声明来源。
type SandboxCompositionSpec struct {
	ID       string                  `json:"id"`
	Runtimes []CompositionRuntimeRef `json:"runtimes"`

	Infra           []CompositionComponentRef `json:"infra,omitempty"`
	Tools           []CompositionComponentRef `json:"tools,omitempty"`
	Links           []CompositionLink         `json:"links,omitempty"`
	AccessProfile   SandboxAccessProfile      `json:"access_profile"`
	ResourceProfile map[string]string         `json:"resource_profile,omitempty"`
	NetworkProfile  map[string]any            `json:"network_profile,omitempty"`
	InitAssets      []CompositionInitAsset    `json:"init_assets,omitempty"`
	InitChainSteps  []CompositionChainStep    `json:"init_chain_steps,omitempty"`
	InitCodeRef     string                    `json:"init_code_ref,omitempty"`
	InitScriptRef   string                    `json:"init_script_ref,omitempty"`
}

// CompositionChainStep 是环境开放前执行的链初始化，随组合摘要冻结。
type CompositionChainStep struct {
	RuntimeInstance string         `json:"runtime_instance"`
	Op              string         `json:"op"`
	Payload         map[string]any `json:"payload,omitempty"`
	Target          string         `json:"target,omitempty"`
}

// RuntimeInstances 返回声明中的链实例，工作区归属不参与链选择。
func (s SandboxCompositionSpec) RuntimeInstances() []string {
	instances := make([]string, 0, len(s.Runtimes))
	for _, runtime := range s.Runtimes {
		instances = append(instances, runtime.InstanceCode)
	}
	return instances
}

// ChainRuntimeInstance 只在唯一链时自动选择，其余情况须明确引用环境内实例。
func ChainRuntimeInstance(raw map[string]any, instances []string) (string, error) {
	value, exists := raw["runtime_instance"]
	if !exists {
		if len(instances) != 1 {
			return "", fmt.Errorf("runtime_instance 必须明确选择环境中的链实例")
		}
		value = instances[0]
	}
	instance, ok := value.(string)
	if !ok || strings.TrimSpace(instance) == "" {
		return "", fmt.Errorf("runtime_instance 必须是非空字符串")
	}
	instance = strings.TrimSpace(instance)
	if !slices.Contains(instances, instance) {
		return "", fmt.Errorf("runtime_instance 未在环境中声明: %s", instance)
	}
	return instance, nil
}

// ValidateChainStep 校验平台链步骤的结构；链专用载荷语义由目标适配器校验。
func ValidateChainStep(raw map[string]any) error {
	op, ok := raw["op"].(string)
	if !ok {
		return fmt.Errorf("链步骤 op 必须是字符串")
	}
	switch strings.TrimSpace(op) {
	case "deploy", "tx", "reset":
	case "query":
		target, ok := raw["target"].(string)
		if !ok || strings.TrimSpace(target) == "" {
			return fmt.Errorf("链查询 target 必须是非空字符串")
		}
	default:
		return fmt.Errorf("链步骤 op 不受支持: %s", op)
	}
	if payload, exists := raw["payload"]; exists {
		if _, ok := payload.(map[string]any); !ok {
			return fmt.Errorf("链步骤 payload 必须是对象")
		}
	}
	return nil
}

// ImageClosureItem 是已编译快照锁定的镜像地址和版本。
type ImageClosureItem struct {
	Category        string              `json:"category"`
	Code            string              `json:"code"`
	ImageURL        string              `json:"image_url"`
	Version         string              `json:"version"`
	PrepullCommand  []string            `json:"prepull_command"`
	PrepullHold     bool                `json:"prepull_hold"`
	EphemeralMounts []ImageClosureMount `json:"ephemeral_mounts,omitempty"`
}

// ImageClosureMount 是镜像预拉取时所需的临时挂载声明,与运行期工作负载解耦以保持契约层无循环依赖。
type ImageClosureMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
}

// CompiledRuntimeSnapshot 冻结一次发布实际使用的 runtime 实例目录行、镜像和适配器规格。
type CompiledRuntimeSnapshot struct {
	InstanceCode    string          `json:"instance_code"`
	RuntimeID       int64           `json:"runtime_id"`
	ImageID         int64           `json:"image_id"`
	ExecutionDigest string          `json:"execution_digest"`
	Code            string          `json:"code"`
	Eco             string          `json:"eco"`
	AdapterLevel    int16           `json:"adapter_level"`
	CapabilityImpl  string          `json:"capability_impl"`
	PluginRef       string          `json:"plugin_ref,omitempty"`
	AdapterSpec     json.RawMessage `json:"adapter_spec"`
	ImageURL        string          `json:"image_url"`
	ImageVersion    string          `json:"image_version"`
}

// CompiledComponentSnapshot 冻结一次发布实际使用的工具或基础设施工作负载规格。
type CompiledComponentSnapshot struct {
	ComponentID  int64           `json:"component_id"`
	Category     string          `json:"category"`
	Code         string          `json:"code"`
	Kind         int16           `json:"kind"`
	ResourceSpec json.RawMessage `json:"resource_spec"`
}

// SandboxCompositionSnapshot 是发布后不可变的组合事实来源。
type SandboxCompositionSnapshot struct {
	// Workspace 由环境独立持有并计入快照摘要，不属于任一链实例。
	Workspace       json.RawMessage             `json:"workspace"`
	Digest          string                      `json:"composition_digest"`
	Spec            SandboxCompositionSpec      `json:"spec"`
	Runtimes        []CompiledRuntimeSnapshot   `json:"runtimes"`
	Components      []CompiledComponentSnapshot `json:"components,omitempty"`
	PrivateSidecars []SandboxPrivateSidecarSpec `json:"private_sidecars,omitempty"`
	ImageClosure    []ImageClosureItem          `json:"image_closure"`
}

// IsZero 用于可选快照的 JSON 投影。待编译声明只有编号，冻结快照还有摘要。
func (s SandboxCompositionSnapshot) IsZero() bool {
	return strings.TrimSpace(s.Digest) == "" && strings.TrimSpace(s.Spec.ID) == ""
}

// AppendPrivateSidecarImageClosure 将服务端私有执行 sidecar 投影进不可变镜像闭包。
// 判题 sidecar 不属于教师 CompositionSpec 的公开组件,但它仍必须与快照摘要、预拉取和运行期使用同一份镜像事实。
func AppendPrivateSidecarImageClosure(snapshot *SandboxCompositionSnapshot) error {
	if snapshot == nil {
		return fmt.Errorf("组合快照不能为空")
	}
	for _, sidecar := range snapshot.PrivateSidecars {
		name := strings.TrimSpace(sidecar.Name)
		imageURL := strings.TrimSpace(sidecar.ImageURL)
		if name == "" || imageURL == "" {
			return fmt.Errorf("判题私有 sidecar 必须声明名称和镜像地址")
		}
		if sidecar.PrepullHold {
			return fmt.Errorf("判题私有 sidecar %s 不能作为组合常驻容器", name)
		}
		if len(sidecar.PrepullCommand) == 0 {
			return fmt.Errorf("判题私有 sidecar %s 缺少预拉取命令", name)
		}
		item := ImageClosureItem{
			Category:       "judger",
			Code:           name,
			ImageURL:       imageURL,
			Version:        imageVersionFromURL(imageURL),
			PrepullCommand: append([]string(nil), sidecar.PrepullCommand...),
			PrepullHold:    sidecar.PrepullHold,
		}
		for _, mount := range sidecar.EphemeralMounts {
			item.EphemeralMounts = append(item.EphemeralMounts, ImageClosureMount(mount))
		}
		if containsImageClosureItem(snapshot.ImageClosure, item) {
			continue
		}
		snapshot.ImageClosure = append(snapshot.ImageClosure, item)
	}
	return nil
}

// imageVersionFromURL 提取不可变镜像引用中的摘要版本,供私有 sidecar 闭包使用。
func imageVersionFromURL(imageURL string) string {
	if index := strings.LastIndex(imageURL, "@"); index >= 0 && index+1 < len(imageURL) {
		return imageURL[index+1:]
	}
	return ""
}

// containsImageClosureItem 只复用相同镜像、命令、常驻用途和挂载集合的自检。
func containsImageClosureItem(items []ImageClosureItem, incoming ImageClosureItem) bool {
	for _, current := range items {
		if current.ImageURL != incoming.ImageURL || current.PrepullHold != incoming.PrepullHold || !slices.Equal(current.PrepullCommand, incoming.PrepullCommand) {
			continue
		}
		if len(current.EphemeralMounts) != len(incoming.EphemeralMounts) {
			continue
		}
		if slices.ContainsFunc(incoming.EphemeralMounts, func(mount ImageClosureMount) bool {
			return !slices.Contains(current.EphemeralMounts, mount)
		}) {
			continue
		}
		return true
	}
	return false
}

// CanonicalDigest 对规范化组合生成稳定摘要，保证相同声明在不同调用方得到同一 digest。
func CanonicalDigest(spec SandboxCompositionSpec) (string, error) {
	if strings.TrimSpace(spec.ID) == "" || !spec.AccessProfile.Valid() {
		return "", fmt.Errorf("组合标识或访问配置无效")
	}
	if err := ValidateCompositionRuntimeSelection(spec.Runtimes); err != nil {
		return "", err
	}
	canonical := normalizeComposition(spec)
	b, err := jsonvalue.Canonical(canonical)
	if err != nil {
		return "", fmt.Errorf("组合规范化失败: %w", err)
	}
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:]), nil
}

// ValidateCompositionRuntimeSelection 让连接预览与最终摘要共用实例别名和镜像版本校验。
func ValidateCompositionRuntimeSelection(runtimes []CompositionRuntimeRef) error {
	return validateRuntimeRefs(runtimes)
}

// CanonicalSnapshotDigest 对完整编译结果生成摘要，确保目录变化不能静默改变已发布工作负载。
func CanonicalSnapshotDigest(snapshot SandboxCompositionSnapshot) (string, error) {
	if strings.TrimSpace(snapshot.Spec.ID) == "" || !snapshot.Spec.AccessProfile.Valid() {
		return "", fmt.Errorf("组合标识或访问配置无效")
	}
	if !bytes.HasPrefix(bytes.TrimSpace(snapshot.Workspace), []byte("{")) || !jsontext.Value(snapshot.Workspace).IsValid() {
		return "", fmt.Errorf("组合快照缺少独立工作区")
	}
	if err := validateRuntimeRefs(snapshot.Spec.Runtimes); err != nil {
		return "", fmt.Errorf("组合快照运行时声明无效: %w", err)
	}
	refs := make(map[string]CompositionRuntimeRef, len(snapshot.Spec.Runtimes))
	for _, ref := range snapshot.Spec.Runtimes {
		if _, exists := refs[ref.InstanceCode]; exists {
			return "", fmt.Errorf("组合快照运行时声明重复: %s", ref.InstanceCode)
		}
		refs[ref.InstanceCode] = ref
	}
	seenSnapshots := make(map[string]struct{}, len(snapshot.Runtimes))
	for _, runtime := range snapshot.Runtimes {
		if runtime.RuntimeID <= 0 || runtime.ImageID <= 0 || strings.TrimSpace(runtime.InstanceCode) == "" || strings.TrimSpace(runtime.Code) == "" || len(runtime.AdapterSpec) == 0 {
			return "", fmt.Errorf("组合快照缺少完整运行时执行规格")
		}
		if decoded, err := hex.DecodeString(runtime.ExecutionDigest); err != nil || len(decoded) != sha256.Size || runtime.ExecutionDigest != strings.ToLower(runtime.ExecutionDigest) {
			return "", fmt.Errorf("组合快照缺少有效的运行时执行契约摘要")
		}
		if _, exists := seenSnapshots[runtime.InstanceCode]; exists {
			return "", fmt.Errorf("组合快照运行时重复: %s", runtime.InstanceCode)
		}
		seenSnapshots[runtime.InstanceCode] = struct{}{}
		ref, ok := refs[runtime.InstanceCode]
		if !ok || ref.Code != runtime.Code || ref.ImageVersion != runtime.ImageVersion {
			return "", fmt.Errorf("组合快照运行时 %s 与声明不一致", runtime.InstanceCode)
		}
	}
	if len(seenSnapshots) != len(refs) {
		return "", fmt.Errorf("组合快照运行时数量与声明不一致")
	}

	canonical := snapshot
	canonical.Digest = ""
	canonical.Spec = normalizeComposition(snapshot.Spec)
	canonical.Components = append([]CompiledComponentSnapshot(nil), snapshot.Components...)
	canonical.PrivateSidecars = append([]SandboxPrivateSidecarSpec(nil), snapshot.PrivateSidecars...)
	canonical.Runtimes = append([]CompiledRuntimeSnapshot(nil), snapshot.Runtimes...)
	canonical.ImageClosure = append([]ImageClosureItem(nil), snapshot.ImageClosure...)
	for index := range canonical.Runtimes {
		if len(bytes.TrimSpace(canonical.Runtimes[index].AdapterSpec)) == 0 {
			canonical.Runtimes[index].AdapterSpec = nil
		}
	}
	for index := range canonical.Components {
		if len(bytes.TrimSpace(canonical.Components[index].ResourceSpec)) == 0 {
			canonical.Components[index].ResourceSpec = nil
		}
	}
	sort.Slice(canonical.Runtimes, func(i, j int) bool { return canonical.Runtimes[i].InstanceCode < canonical.Runtimes[j].InstanceCode })
	sort.Slice(canonical.Components, func(i, j int) bool {
		left := canonical.Components[i].Category + "\x00" + canonical.Components[i].Code
		right := canonical.Components[j].Category + "\x00" + canonical.Components[j].Code
		return left < right
	})
	sort.Slice(canonical.PrivateSidecars, func(i, j int) bool {
		return canonical.PrivateSidecars[i].Name < canonical.PrivateSidecars[j].Name
	})
	sort.Slice(canonical.ImageClosure, func(i, j int) bool {
		left := imageClosureSortKey(canonical.ImageClosure[i])
		right := imageClosureSortKey(canonical.ImageClosure[j])
		return left < right
	})
	b, err := jsonvalue.Canonical(canonical)
	if err != nil {
		return "", fmt.Errorf("组合快照规范化失败: %w", err)
	}
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:]), nil
}

// EqualImageClosure 按冻结字段及出现次数核对镜像清单，忽略列表顺序。
func EqualImageClosure(left, right []ImageClosureItem) bool {
	if len(left) != len(right) {
		return false
	}
	counts := make(map[string]int, len(left))
	for _, item := range left {
		counts[imageClosureSortKey(item)]++
	}
	for _, item := range right {
		key := imageClosureSortKey(item)
		if counts[key] == 0 {
			return false
		}
		counts[key]--
	}
	return true
}

// imageClosureSortKey 为可能共享同一镜像但使用不同自检命令的组件提供稳定排序。
func imageClosureSortKey(item ImageClosureItem) string {
	encoded, err := json.Marshal(item)
	if err != nil {
		return item.Category + "\x00" + item.Code + "\x00" + item.ImageURL + "\x00" + item.Version
	}
	return string(encoded)
}

// normalizeComposition 只排序无序集合，保留参数和连接的字段含义。
func normalizeComposition(spec SandboxCompositionSpec) SandboxCompositionSpec {
	out := spec
	out.Infra = append([]CompositionComponentRef(nil), spec.Infra...)
	out.Tools = append([]CompositionComponentRef(nil), spec.Tools...)
	out.Links = append([]CompositionLink(nil), spec.Links...)
	out.Runtimes = append([]CompositionRuntimeRef(nil), spec.Runtimes...)
	sort.Slice(out.Runtimes, func(i, j int) bool { return out.Runtimes[i].InstanceCode < out.Runtimes[j].InstanceCode })
	sort.Slice(out.Infra, func(i, j int) bool { return out.Infra[i].Code < out.Infra[j].Code })
	sort.Slice(out.Tools, func(i, j int) bool { return out.Tools[i].Code < out.Tools[j].Code })
	sort.Slice(out.Links, func(i, j int) bool {
		key := func(link CompositionLink) string {
			return strings.Join([]string{link.SourceComponent, link.SourceEndpoint, link.TargetComponent, link.TargetEndpoint,
				link.ConfigBinding, link.Protocol, link.AccessScope, strconv.FormatBool(link.RequiredAtStart)}, "\x00")
		}
		left := key(out.Links[i])
		right := key(out.Links[j])
		return left < right
	})
	return out
}

// validateRuntimeRefs 校验 runtime 实例别名唯一且每个实例都锁定不可变镜像版本。
func validateRuntimeRefs(runtimes []CompositionRuntimeRef) error {

	seen := make(map[string]struct{}, len(runtimes))
	for _, runtime := range runtimes {
		for _, value := range []string{runtime.InstanceCode, runtime.Code, runtime.ImageVersion} {
			if value == "" || value != strings.TrimSpace(value) {
				return fmt.Errorf("runtime 实例的 instance_code、runtime_code 和 image_version 必须非空且不含首尾空白")
			}
		}
		instance := runtime.InstanceCode
		if _, exists := seen[instance]; exists {
			return fmt.Errorf("runtime 实例 %s 重复", instance)
		}
		seen[instance] = struct{}{}
	}
	return nil
}
