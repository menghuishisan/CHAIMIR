// contracts 定义第 0 层身份与租户模块对外暴露的稳定只读契约与共享身份 DTO。
package contracts

import (
	"context"
	"time"
)

// AccountInfo 是跨模块传递的账号摘要,仅保留鉴权、审计和聚合需要的最小字段。
type AccountInfo struct {
	AccountID    int64    `json:"account_id"`
	TenantID     int64    `json:"tenant_id"`
	Name         string   `json:"name"`
	No           string   `json:"no"`
	BaseIdentity int16    `json:"base_identity"`
	Roles        []string `json:"roles"`
	Status       int16    `json:"status"`
}

// ClassStudent 是班内名录和整班选课需要的在校学生资料。
type ClassStudent struct {
	AccountID int64
	Name      string
	No        string
}

// TenantSummary 标识参与统计的租户及其告警启用状态。
type TenantSummary struct {
	TenantID int64 `json:"tenant_id"`
	Status   int16 `json:"status"`
}

// AuditLogEntry 是统一审计查询中心读取的共享审计记录视图。
type AuditLogEntry struct {
	ID         int64     `json:"id"`
	TenantID   int64     `json:"tenant_id"`
	ActorID    int64     `json:"actor_id"`
	ActorRole  int16     `json:"actor_role"`
	Action     string    `json:"action"`
	TargetType string    `json:"target_type"`
	TargetID   int64     `json:"target_id"`
	Detail     string    `json:"detail"`
	IP         string    `json:"ip"`
	TraceID    string    `json:"trace_id"`
	CreatedAt  time.Time `json:"created_at"`
}

type AccountRoleReader interface {
	// AccountRoles 从当前租户上下文读取账号的服务端权威角色集合。
	AccountRoles(ctx context.Context, accountID int64) ([]string, error)
}

// AccountReader 在当前学校作用域读取账号，未命中与存储失败分别返回。
type AccountReader interface {
	GetAccount(ctx context.Context, tenantID, accountID int64) (AccountInfo, error)
}

type AccountBatchReader interface {
	BatchGetAccounts(ctx context.Context, tenantID int64, accountIDs []int64) ([]AccountInfo, error)
}

type AccountDirectory interface {
	AccountRoleReader
	AccountBatchReader
}

// ClassRosterReader 供教学在同一租户事务内解析成员和整班名录。
type ClassRosterReader interface {
	AccountReader
	AccountBatchReader
	ListClassStudents(ctx context.Context, tenantID, classID int64) ([]ClassStudent, error)
}

type TenantModuleChecker interface {
	RequireTenantModules(ctx context.Context, tenantID int64, modules ...string) error
}

// JudgeIdentity 只提供判题引擎需要的租户模块授权与来源过滤。
type JudgeIdentity interface {
	TenantModuleChecker
	// EnabledTenantModules 在任务分页前按来源过滤租户。
	EnabledTenantModules(ctx context.Context, tenantID int64) ([]string, error)
}

// SimulationIdentity 只提供仿真引擎需要的租户模块授权与平台审核人姓名。
type SimulationIdentity interface {
	TenantModuleChecker
	// PlatformAccountNames 仅供已认证的平台管理员查看跨校审核提交者姓名。
	PlatformAccountNames(ctx context.Context, accountIDs []int64) (map[int64]string, error)
}

type ContestIdentity interface {
	AccountRoleReader
	TenantModuleChecker
}

// RealtimeLoginReader is M1's authority for the lifetime of an admitted M10 connection.
type RealtimeLoginReader interface {
	ResolveRealtimeLogin(ctx context.Context, tenantID, accountID, sessionID int64) (int64, error)
	ValidateRealtimeLogin(ctx context.Context, tenantID, accountID, loginID int64) error
}

// IdentityTenantReadService 是 M1 对 M9 等聚合层开放的租户只读契约。
type IdentityTenantReadService interface {
	// ListTenants 读取租户列表,供平台看板聚合使用。
	ListTenants(ctx context.Context) ([]TenantSummary, error)
	// PlatformAdminNames 按编号批量解析平台管理员姓名,供平台页面显示操作人;读不到的编号不在结果里。
	PlatformAdminNames(ctx context.Context, adminIDs []int64) (map[int64]string, error)
}

// IdentityStats 是 M1 提供给 M9 看板的只读统计摘要。
type IdentityStats struct {
	TenantID             int64 `json:"tenant_id"`
	TenantCount          int64 `json:"tenant_count"`
	AccountCount         int64 `json:"account_count"`
	TeacherCount         int64 `json:"teacher_count"`
	StudentCount         int64 `json:"student_count"`
	SchoolAdminCount     int64 `json:"school_admin_count"`
	PlatformAdminCount   int64 `json:"platform_admin_count"`
	ActiveAccountCount   int64 `json:"active_account_count"`
	ActiveTenantCount    int64 `json:"active_tenant_count"`
	PendingApplyCount    int64 `json:"pending_apply_count"`
	DisabledAccountCount int64 `json:"disabled_account_count"`
}

// IdentityStatsService 是 M1 对 M9 看板开放的统计只读契约。
type IdentityStatsService interface {
	// PlatformStats 返回全平台身份与租户统计,仅供平台级聚合看板读取。
	PlatformStats(ctx context.Context) (IdentityStats, error)
	// TenantStats 返回单租户身份统计,供学校级运营看板读取。
	TenantStats(ctx context.Context, tenantID int64) (IdentityStats, error)
}

// AuditQuery 是统一审计查询中心使用的只读过滤条件。
type AuditQuery struct {
	TenantID   int64     `json:"tenant_id"`
	ActorID    int64     `json:"actor_id"`
	Action     string    `json:"action"`
	TargetType string    `json:"target_type"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	Page       int32     `json:"page"`
	Size       int32     `json:"size"`
}

// AuditQueryResult 是审计查询中心统一返回的分页结果。
type AuditQueryResult struct {
	List         []AuditLogEntry  `json:"list"`
	Total        int64            `json:"total"`
	Page         int32            `json:"page"`
	Size         int32            `json:"size"`
	ActionCounts map[string]int64 `json:"action_counts,omitempty"`
}

// IdentityAuditReadService 是 M1 对 M9 审计中心开放的审计只读契约。
type IdentityAuditReadService interface {
	// QueryAuditLogs 按已认证的上下文身份限定范围。平台身份可指定学校或省略学校查询全平台。
	QueryAuditLogs(ctx context.Context, query AuditQuery) (AuditQueryResult, error)
}
