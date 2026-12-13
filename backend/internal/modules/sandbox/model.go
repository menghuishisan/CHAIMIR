package sandbox

import (
	"encoding/json"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/prepull"
	"chaimir/internal/platform/workload"
)

// Runtime 描述可调度链运行时及其声明式适配器清单。
type Runtime struct {
	ID              int64
	Code            string
	Name            string
	Eco             string
	AdapterLevel    int16
	AdapterSpec     AdapterSpec
	CapabilityImpl  string
	PluginRef       string
	ExecutionDigest string
	SelftestStatus  int16
	Status          int16
}

// RuntimeImage 描述一个已登记的不可变运行时镜像版本。
type RuntimeImage struct {
	ID              int64
	RuntimeID       int64
	ImageURL        string
	Version         string
	Status          int16
	ExecutionDigest string
	SelftestStatus  int16
}

type RuntimeVerification struct {
	RuntimeID       int64
	ImageID         int64
	ExecutionDigest string
	SelftestStatus  int16
	SelftestDetail  json.RawMessage
}

// CompositionPrepull 描述冻结组合在指定集群和节点集合上的预拉取证明。
// 预拉取状态属于组合闭包,不能挂在镜像版本本身,否则不同组合会互相覆盖。
type CompositionPrepull struct {
	TargetKey         string
	CompositionDigest string
	Status            int16
	AttemptID         string
	ImageClosure      json.RawMessage
	DesiredNodes      int32
	ReadyNodes        int32
	Detail            json.RawMessage
	StartedAt         time.Time
}

// CapabilityConstraints 是 manifest 能力约束的唯一结构化表达。
type CapabilityConstraints struct {
	Provides      []CapabilityRef `json:"provides"`
	Requires      []CapabilityRef `json:"requires"`
	Conflicts     []CapabilityRef `json:"conflicts"`
	Cardinality   string          `json:"cardinality"`
	Placement     string          `json:"placement"`
	ConfigSchema  map[string]any  `json:"config_schema"`
	StudentAccess string          `json:"student_access"`
}

// CapabilityRef identifies a versioned interface and its declared operation set.
// Versions are interface major versions, independent of image and software versions.
type CapabilityRef struct {
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	Operations []string `json:"operations,omitempty"`
}

// Tool 描述可挂载到沙箱的工具定义。
type Tool struct {
	ID   int64
	Code string
	Name string
	// Category 区分教师可见工具与仅参与编排的基础设施组件。
	Category     string
	Kind         int16
	EcoTags      []string
	ResourceSpec ToolResourceSpec
	Status       int16
}

// CatalogRuntime 是编排目录里的运行时投影,只保留业务模块选运行时所需的字段。
// 它不是 RuntimeResponse 的子集别名:适配器清单、镜像地址、自检详情属平台运维资产,
// 这里刻意不携带,避免编排面拿到只有平台面该看的内容。
type CatalogRuntime struct {
	Runtime
	Images []CatalogRuntimeImage
}

// CatalogRuntimeImage 是编排目录中的可用镜像版本。
type CatalogRuntimeImage struct {
	Version string
}

// CatalogTool 是编排目录的内部工具投影;生态标签和资源声明只用于服务端兼容计算,不会下发。
type CatalogTool struct {
	Category     string
	Code         string
	Name         string
	Kind         int16
	EcoTags      []string
	ResourceSpec ToolResourceSpec
	Capabilities CapabilityConstraints
}

// Sandbox 描述单个沙箱实例的内部运行态快照。
type Sandbox struct {
	ID                    int64
	TenantID              int64
	Namespace             string
	SourceRef             string
	ScopeRef              string
	CompositionDigest     string
	CompositionSnapshot   json.RawMessage
	AccessProfile         string
	OwnerAccountID        int64
	SharedAccountIDs      []int64
	Phase                 int16
	Status                int16
	PreparationOutcome    int16
	PreparationFinishedAt time.Time
	SnapshotEnabled       bool
	CodeStorageKey        string
	CodeHash              string
	recycleSaved          bool
	imageSecurityRevoked  bool
	WorkspaceRevision     int64
	InitCodeRef           string
	InitScriptRef         string
	SnapshotRef           string
	SnapshotDomains       []string
	SnapshotCreatedAt     time.Time
	SnapshotExpireAt      time.Time
	KeepAliveUntil        time.Time
	LastActiveAt          time.Time
	ExpireAt              time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
	resourceLeaseToken    string
	resourceLeaseUntil    time.Time
}

// SandboxTool 是冻结组件在本次读取中的访问投影，不持久化。
type SandboxTool struct {
	ToolCode       string
	Kind           int16
	ResourceSpec   ToolResourceSpec
	AccessEndpoint string
	Status         int16
}

// TenantQuota 描述租户级沙箱资源配额。
type TenantQuota struct {
	TenantID                int64
	MaxConcurrentSandbox    int32
	MaxCPU                  int32
	MaxMemoryMB             int32
	IdleTimeoutMin          int32
	MaxLifetimeMin          int32
	MaxKeepaliveMin         int32
	MaxSnapshotRetentionMin int32
}

// SandboxLifecycleOutbox 保存安全撤销和回收终态事件的发布状态。
type SandboxLifecycleOutbox struct {
	ID         int64
	TenantID   int64
	SandboxID  int64
	SourceRef  string
	ScopeRef   string
	Reason     string
	TraceID    string
	EventType  string
	OccurredAt time.Time
	Status     int16
	RetryCount int32
	LastError  string
	LeaseToken string
	LeaseUntil time.Time
}

// AdapterSpec 是 runtime.adapter_spec 的控制面可执行结构。
type AdapterSpec struct {
	// DisabledReason 记录运行时尚未完成适配时的明确原因。
	DisabledReason     string                     `json:"disabled_reason,omitempty"`
	WorkspaceDir       string                     `json:"workspace_dir"`
	VolumeDomains      []VolumeDomainSpec         `json:"volume_domains"`
	RuntimeContainer   workload.ComponentSpec     `json:"runtime_container"`
	InfraSidecars      []workload.ComponentSpec   `json:"infra_sidecars"`
	Pods               []workload.PodSpec         `json:"pods"`
	Services           []workload.ServiceSpec     `json:"services"`
	Routes             []workload.RouteSpec       `json:"routes"`
	NetworkRules       []workload.NetworkRuleSpec `json:"network_rules"`
	InitAssets         []InitAssetSpec            `json:"init_assets"`
	Capabilities       CapabilityConstraints      `json:"capabilities"`
	ProtocolSelftest   []string                   `json:"protocol_selftest,omitempty"`
	Selftest           map[string]any             `json:"selftest"`
	WorkspaceOps       WorkspaceOps               `json:"workspace_ops"`
	PrivateArchiveOps  PrivateArchiveOps          `json:"private_archive_ops"`
	InitAssetOps       PrivateArchiveOps          `json:"init_asset_ops"`
	CapabilityCommands CapabilityCommandSet       `json:"capability_commands"`
}

// VolumeDomainSpec 描述沙箱卷安全域,用于区分学生工作区、运行态和私有判题数据。
type VolumeDomainSpec struct {
	Name          string `json:"name"`
	MountPath     string `json:"mount_path"`
	StudentAccess string `json:"student_access"`
	Persistence   string `json:"persistence"`
	SnapshotScope string `json:"snapshot_scope"`
}

// InitAssetSpec 描述消费者启动前注入的已审核资产。
type InitAssetSpec struct {
	Name           string `json:"name"`
	SourceRef      string `json:"source_ref"`
	TargetDomain   string `json:"target_domain"`
	ExpectedSHA256 string `json:"expected_sha256"`
}

// WorkspaceOps 声明受控工作区命令,学生文件/终端与私有脚本/清理分别使用独立执行目标。
type WorkspaceOps struct {
	ExecTarget       string   `json:"exec_target"`
	ScriptExecTarget string   `json:"script_exec_target"`
	CleanWorkspace   []string `json:"clean_workspace"`
	ReadFile         []string `json:"read_file"`
	WriteFile        []string `json:"write_file"`
	ListFiles        []string `json:"list_files"`
	PackTar          []string `json:"pack_tar"`
	UnpackTar        []string `json:"unpack_tar"`
	RunScript        []string `json:"run_script"`
	Terminal         []string `json:"terminal"`
	Selftest         []string `json:"selftest"`
}

// PrivateArchiveOps 描述隐藏评测归档只能使用的非学生执行目标和解包命令。
type PrivateArchiveOps struct {
	ExecTarget string   `json:"exec_target"`
	UnpackTar  []string `json:"unpack_tar"`
}

// CapabilityCommandSet 是 L2 标准链能力的受控命令清单,由运行时镜像内 helper 执行。
type CapabilityCommandSet struct {
	Deploy        CapabilityCommandSpec `json:"deploy,omitzero"`
	Tx            CapabilityCommandSpec `json:"tx,omitzero"`
	Query         CapabilityCommandSpec `json:"query,omitzero"`
	Reset         CapabilityCommandSpec `json:"reset,omitzero"`
	ResetStrategy string                `json:"reset_strategy,omitzero"`
}

// CapabilityCommandSpec 描述单个链能力动作的命令和超时,输入输出均为 JSON。
type CapabilityCommandSpec struct {
	ExecTarget     string   `json:"exec_target"`
	Command        []string `json:"command"`
	TimeoutSeconds int32    `json:"timeout_seconds"`
}

// ToolResourceSpec 是 tool.resource_spec 的控制面可执行结构。
type ToolResourceSpec struct {
	// DisabledReason 记录目录能力暂不可用的原因;它是展示元数据,不是可执行工作负载声明。
	DisabledReason  string                     `json:"disabled_reason,omitempty"`
	BuiltinEndpoint string                     `json:"builtin_endpoint"`
	VolumeSource    string                     `json:"volume_source,omitempty"`
	Components      []workload.ComponentSpec   `json:"components"`
	Services        []workload.ServiceSpec     `json:"services"`
	Routes          []workload.RouteSpec       `json:"routes"`
	NetworkRules    []workload.NetworkRuleSpec `json:"network_rules"`
	CommandPolicy   CommandToolPolicy          `json:"command_policy"`
	Bindings        []ComponentBinding         `json:"bindings"`
	Capabilities    CapabilityConstraints      `json:"capabilities"`
}

// PrepullImageSpec 描述预拉取闭环中单个镜像的真实拉取与最小自检命令。
type PrepullImageSpec = prepull.ImageSpec

// CommandToolPolicy 描述命令工具允许执行的完整 argv 白名单和超时边界。
type CommandToolPolicy struct {
	AllowedArgv           [][]string `json:"allowed_argv"`
	DefaultTimeoutSeconds int32      `json:"default_timeout_seconds"`
	MaxTimeoutSeconds     int32      `json:"max_timeout_seconds"`
}

// ComponentBinding 描述组件需要从组合连接图获得的一个能力端点。
// 绑定以稳定角色和目标能力表达,不记录具体 runtime/tool code。
type ComponentBinding struct {
	Name            string        `json:"name"`
	Title           string        `json:"title,omitempty"`
	Optional        bool          `json:"optional,omitempty"`
	Capability      CapabilityRef `json:"capability"`
	SourceComponent string        `json:"source_component"`
	SourceEndpoint  string        `json:"source_endpoint,omitempty"`
	Endpoint        string        `json:"endpoint"`
	Protocol        string        `json:"protocol"`
	RequiredAtStart bool          `json:"required_at_start"`
	ConfigBinding   string        `json:"config_binding"`
	// Multiple 将一个或多个目标编码为 JSON 地址数组，不能用作卷来源。
	Multiple bool `json:"multiple,omitempty"`
}

// RuntimePlan 汇总一个组合 runtime 实例的冻结目录行和镜像。
type RuntimePlan struct {
	InstanceCode string
	Runtime      Runtime
	Image        RuntimeImage
}

// RuntimeInitArchive 是已校验并重打的初始化归档，仅在本次资源操作中传递。
// Tarball 可由不同注入目标共享，编排器不得修改其内容。
type RuntimeInitArchive struct {
	RuntimeInstance string
	TargetDomain    string
	Tarball         []byte
}

// CreateSandboxPlan 汇总创建沙箱时 service 交给编排器的完整上下文。
type CreateSandboxPlan struct {
	StartupOrder []string
	Workspace    WorkspaceSpec
	Sandbox      Sandbox

	InitChainSteps  []contracts.CompositionChainStep
	Runtimes        []RuntimePlan
	Tools           []Tool
	PrivateSidecars []workload.ComponentSpec
	// DeferTools 延后非运行时前置的工具,直到工作区初始化完成。
	DeferTools bool
}

// RuntimeInstance 按实例标识选择运行时，不默认使用工作区或数组首项。
func (p CreateSandboxPlan) RuntimeInstance(instanceCode string) (RuntimePlan, bool) {
	instanceCode = strings.TrimSpace(instanceCode)
	if instanceCode == "" {
		return RuntimePlan{}, false
	}
	for _, runtime := range p.Runtimes {
		if runtime.InstanceCode == instanceCode {
			return runtime, true
		}
	}
	return RuntimePlan{}, false
}

// SnapshotResult 描述一次 CSI 快照成功创建后的可恢复引用和覆盖卷域。
type SnapshotResult struct {
	Ref       string
	Domains   []string
	Retention time.Duration
	Created   []CreatedSnapshot
}

// CreatedSnapshot 只记录当前快照操作新建的对象身份,用于数据库登记失败后的精确补偿。
type CreatedSnapshot struct {
	Domain          string
	Name            string
	UID             string
	ResourceVersion string
}
