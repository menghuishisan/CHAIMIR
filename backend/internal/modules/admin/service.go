// 装配 M9 依赖，提供共同鉴权、事务和审计入口。
package admin

import (
	"context"
	"fmt"
	"slices"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/transfer"
	"chaimir/pkg/snowflake"
)

// Service 承载 M9 管理后台业务编排。
type Service struct {
	metrics    []contracts.AlertMetricReader
	recipients contracts.AlertRecipientReader
	store      Store
	ids        snowflake.Generator
	audit      audit.Writer
	identity   contracts.IdentityTenantReadService
	accounts   contracts.AccountDirectory
	stats      contracts.IdentityStatsService
	auditRead  contracts.IdentityAuditReadService
	teaching   contracts.TeachingStatsReader
	sandbox    contracts.SandboxReadService
	experiment contracts.ExperimentReadService
	contest    contracts.ContestStatsReader
	bus        eventbus.Bus
	monitoring config.MonitoringConfig
	transfers  transfer.Exporter
	cfg        config.AdminConfig
}

// ServiceDeps 是 M9 服务装配依赖。
type ServiceDeps struct {
	Metrics    []contracts.AlertMetricReader
	Recipients contracts.AlertRecipientReader
	Store      Store
	IDs        snowflake.Generator
	Audit      audit.Writer
	Identity   contracts.IdentityTenantReadService
	// Accounts 提供学校角色和审计操作人姓名。
	Accounts   contracts.AccountDirectory
	Stats      contracts.IdentityStatsService
	AuditRead  contracts.IdentityAuditReadService
	Teaching   contracts.TeachingStatsReader
	Sandbox    contracts.SandboxReadService
	Experiment contracts.ExperimentReadService
	Contest    contracts.ContestStatsReader
	Bus        eventbus.Bus
	Monitoring config.MonitoringConfig
	Config     config.AdminConfig
	Transfers  transfer.Exporter
}

// NewService 构造 M9 服务。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Store == nil || deps.IDs == nil || deps.Audit == nil || deps.Identity == nil || deps.Accounts == nil || deps.Stats == nil || deps.AuditRead == nil || deps.Teaching == nil || deps.Sandbox == nil || deps.Experiment == nil || deps.Contest == nil || deps.Bus == nil {
		return nil, fmt.Errorf("admin service 依赖不完整")
	}
	if len(deps.Metrics) != 5 || deps.Recipients == nil {
		return nil, fmt.Errorf("admin alert dependencies incomplete")
	}
	for _, reader := range deps.Metrics {
		if reader == nil {
			return nil, fmt.Errorf("admin alert metric reader missing")
		}
	}
	if deps.Config.AlertPollSeconds <= 0 || deps.Config.AlertWindowSeconds <= 0 || deps.Config.AlertNotifyBatchSize <= 0 || deps.Config.AlertNotifyLeaseSeconds <= 0 || deps.Config.AlertNotifyMaxAttempts <= 0 {
		return nil, fmt.Errorf("admin alert configuration incomplete")
	}
	if deps.Transfers == nil {
		return nil, fmt.Errorf("admin service 缺少统一导入导出服务")
	}
	if deps.Config.AuditExportWorkerBatchSize <= 0 || deps.Config.AuditExportWorkerPollMs <= 0 {
		return nil, fmt.Errorf("admin audit export worker 配置不完整")
	}
	return &Service{metrics: deps.Metrics, recipients: deps.Recipients, store: deps.Store, ids: deps.IDs, audit: deps.Audit, identity: deps.Identity, accounts: deps.Accounts, stats: deps.Stats, auditRead: deps.AuditRead, teaching: deps.Teaching, sandbox: deps.Sandbox, experiment: deps.Experiment, contest: deps.Contest, bus: deps.Bus, monitoring: deps.Monitoring, transfers: deps.Transfers, cfg: deps.Config}, nil
}

// MonitoringPanels 返回外部监控面板入口。
func (s *Service) MonitoringPanels(ctx context.Context) ([]MonitoringPanel, error) {
	if _, err := requirePlatform(ctx); err != nil {
		return nil, err
	}
	return ParseMonitoringPanels(s.monitoring.PanelsJSON, s.monitoring.AllowedPanelOrigins)
}

// runWrite 按是否存在 tenant_id 选择平台事务或租户 RLS 事务。
func (s *Service) runWrite(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if tenantID > 0 {
		return s.store.TenantTx(ctx, tenantID, fn)
	}
	return s.store.PlatformTx(ctx, fn)
}

// runAdminRead 在平台或租户事务中执行只读聚合查询。
func runAdminRead[T any](ctx context.Context, store Store, tenantID int64, fn func(context.Context, TxStore) (T, error)) (T, error) {
	var out T
	var err error
	run := func(ctx context.Context, tx TxStore) error {
		out, err = fn(ctx, tx)
		return err
	}
	if tenantID > 0 {
		err = store.TenantTx(ctx, tenantID, run)
	} else {
		err = store.PlatformTx(ctx, run)
	}
	return out, err
}

// currentAdminIdentity 读取并校验管理后台允许使用的身份。
func (s *Service) currentAdminIdentity(ctx context.Context) (tenant.Identity, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil {
		return tenant.Identity{}, err
	}
	if id.IsPlatform {
		return id, nil
	}
	return s.requireTenantAdmin(ctx)
}

// requirePlatform 校验当前请求来自平台管理员身份。
func requirePlatform(ctx context.Context) (tenant.Identity, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil {
		return tenant.Identity{}, err
	}
	if !id.IsPlatform {
		return tenant.Identity{}, apperr.ErrForbidden
	}
	return id, nil
}

// requireTenantAdmin 校验当前请求来自学校管理员身份。
func (s *Service) requireTenantAdmin(ctx context.Context) (tenant.Identity, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil || id.TenantID <= 0 || id.IsPlatform {
		return tenant.Identity{}, apperr.ErrForbidden
	}
	roles, err := s.accounts.AccountRoles(ctx, id.AccountID)
	if err != nil {
		return tenant.Identity{}, apperr.ErrForbidden.WithCause(err)
	}
	if !slices.Contains(roles, contracts.RoleSchoolAdmin) {
		return tenant.Identity{}, apperr.ErrForbidden
	}
	return id, nil
}

// writeAudit 将 M9 管理操作写入 identity 共享审计表。
func (s *Service) writeAudit(ctx context.Context, id tenant.Identity, action, targetType string, targetID int64, detail map[string]any) error {
	role := contracts.RoleNumSchoolAdmin
	tenantID := id.TenantID
	if id.IsPlatform {
		role = contracts.RoleNumPlatformAdmin
		tenantID = 0
	}
	entry, err := audit.BuildEntry(ctx, tenantID, id.AccountID, role, action, targetType, targetID, detail)
	if err != nil {
		return apperr.ErrAdminAuditWriteFailed.WithCause(err)
	}
	if err := s.audit.Write(ctx, entry); err != nil {
		return apperr.ErrAdminAuditWriteFailed.WithCause(err)
	}
	return nil
}
