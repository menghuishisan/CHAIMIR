// contracts 定义第 1 层仿真引擎对外暴露的会话、回放与检查点契约。
package contracts

import (
	"context"
)

// SimCreateSessionRequest 是业务模块创建仿真会话时提交的稳定请求。
// SourceRef 必须使用全局四段规范,实验实例必须传 experiment:<year>:instance:<id>,不得使用 exp 等短前缀别名。
type SimCreateSessionRequest struct {
	TenantID             int64          `json:"tenant_id"`
	PackageCode          string         `json:"package_code"`
	Version              string         `json:"version"`
	Seed                 int64          `json:"seed"`
	InitParams           map[string]any `json:"init_params"`
	OwnerAccountID       int64          `json:"owner_account_id"`
	AuthorizedAccountIDs []int64        `json:"authorized_account_ids,omitempty"`
	SourceRef            string         `json:"source_ref"`
	ScopeRef             string         `json:"scope_ref"`
}

// SimSessionInfo 是跨模块传递的仿真会话摘要。
//
// 不含 bundle 引用:内置包由前端按 package_code 在 Worker 内装配,扩展包 bundle 只经
// 受控 k8s exec 投入隔离容器,从不下发浏览器(见 docs/04-仿真可视化引擎/03-接口设计.md §3.1)。
// Compute 取 "browser" 或 "isolated",调用方据此决定是起 Worker 还是连 stream。
type SimSessionInfo struct {
	SessionID   int64  `json:"session_id"`
	TenantID    int64  `json:"tenant_id"`
	PackageCode string `json:"package_code"`
	Version     string `json:"version"`
	Compute     string `json:"compute"`
	SourceRef   string `json:"source_ref"`
	ScopeRef    string `json:"scope_ref"`
}

// SimActionInfo 是回放剧本中的单条用户操作。
type SimActionInfo struct {
	Seq       int32          `json:"seq"`
	AtTick    int32          `json:"at_tick"`
	EventType string         `json:"event_type"`
	Payload   map[string]any `json:"payload"`
}

// SimReplayInfo 是仿真回放所需的完整数据。
type SimReplayInfo struct {
	PackageCode string          `json:"package_code"`
	Version     string          `json:"version"`
	Seed        int64           `json:"seed"`
	InitParams  map[string]any  `json:"init_params"`
	Actions     []SimActionInfo `json:"actions"`
}

// SimDestroySessionRequest 是业务模块按来源回收单个仿真会话的内部请求。
type SimDestroySessionRequest struct {
	TenantID  int64  `json:"tenant_id"`
	SessionID int64  `json:"session_id"`
	SourceRef string `json:"source_ref"`
}

// SimAuthorizedAccountsRequest 原子替换仿真会话的共享账号集合。
// 会话所有权由 SourceRef 绑定，只允许替换可用会话的授权。
type SimAuthorizedAccountsRequest struct {
	TenantID             int64   `json:"tenant_id"`
	SessionID            int64   `json:"session_id"`
	SourceRef            string  `json:"source_ref"`
	AuthorizedAccountIDs []int64 `json:"authorized_account_ids,omitempty"`
}

// SimRecycleRequest 是按生命周期作用域回收仿真会话的内部请求。
type SimRecycleRequest struct {
	TenantID  int64  `json:"tenant_id"`
	SourceRef string `json:"source_ref"`
	ScopeRef  string `json:"scope_ref"`
	Reason    string `json:"reason"`
}

// SimService 是 M4 仿真引擎对 M6/M7 暴露的会话能力契约。
type SimService interface {
	// ValidatePackage 只读检查租户授权和锁定版本的可运行性，不创建会话或占用执行配额。
	ValidatePackage(ctx context.Context, tenantID int64, packageCode, version string) error
	// CreateBoundSession 在调用方的同租户应用事务内登记会话；调用方在同一事务写入引用。
	CreateBoundSession(ctx context.Context, req SimCreateSessionRequest) (SimSessionInfo, error)
	// GetReplay 返回可复现的 seed、参数与操作序列。
	GetReplay(ctx context.Context, tenantID, sessionID int64) (SimReplayInfo, error)
	// DestroySession 回收单个仿真会话,供来源模块显式关闭实例时释放资源。
	DestroySession(ctx context.Context, req SimDestroySessionRequest) error
	// UpdateSessionAuthorizedAccounts 与同租户调用方事务原子替换共享账号，提交后再广播撤权。
	UpdateSessionAuthorizedAccounts(ctx context.Context, req SimAuthorizedAccountsRequest) error
	// RevokeSessionSharedAccount 仅撤销给定来源所有代次中该账号的共享授权。
	RevokeSessionSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) error
	// RecycleByScopeRef 按生命周期作用域归档仿真会话并释放后端计算资源。
	RecycleByScopeRef(ctx context.Context, req SimRecycleRequest) error
}
