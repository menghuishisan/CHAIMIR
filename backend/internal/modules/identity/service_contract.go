// identity service_contract 文件实现 internal/contracts 中 identity 对外只读契约。
package identity

import (
	"context"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/tenant"
)

// GetAccount 读取账号摘要,供审计、鉴权和聚合只读调用。
func (s *Service) GetAccount(ctx context.Context, tenantID, accountID int64) (contracts.AccountInfo, error) {
	accounts, err := s.BatchGetAccounts(ctx, tenantID, []int64{accountID})
	if err != nil {
		return contracts.AccountInfo{}, err
	}
	if len(accounts) == 0 {
		return contracts.AccountInfo{}, apperr.ErrNotFound
	}
	return accounts[0], nil
}

// BatchGetAccounts 批量读取账号摘要,避免高层模块形成 N+1 查询。
func (s *Service) BatchGetAccounts(ctx context.Context, tenantID int64, accountIDs []int64) ([]contracts.AccountInfo, error) {
	var accounts []contracts.AccountInfo
	if err := s.tenantReadTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		rows, err := tx.BatchGetAccounts(ctx, accountIDs)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := ensureAccountVisibleInContext(ctx, row.TenantID); err != nil {
				return err
			}
		}
		accounts = rows
		return nil
	}); err != nil {
		return nil, apperr.AsAppError(err)
	}
	return accounts, nil
}

// PlatformAccountNames 为已认证的平台管理员解析跨校审核提交者姓名。
func (s *Service) PlatformAccountNames(ctx context.Context, accountIDs []int64) (map[int64]string, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil {
		return nil, err
	}
	if !id.IsPlatform || id.IsSystem {
		return nil, apperr.ErrForbidden
	}
	if len(accountIDs) == 0 {
		return map[int64]string{}, nil
	}
	var names map[int64]string
	err = s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		names, err = tx.PlatformAccountNames(ctx, accountIDs)
		return err
	})
	if err != nil {
		return nil, apperr.AsAppError(err)
	}
	return names, nil
}

// ListClassStudents 一次读取整个班的在校学生，复用课程操作所在的租户事务。
func (s *Service) ListClassStudents(ctx context.Context, tenantID, classID int64) ([]contracts.ClassStudent, error) {
	students, _, err := s.classStudents(ctx, tenantID, classID, nil, 0)
	return students, err
}

// AccountRoles 返回当前租户内账号由基础身份和学校管理授权投影出的角色集合。
func (s *Service) AccountRoles(ctx context.Context, accountID int64) ([]string, error) {
	id, ok := tenant.FromContext(ctx)
	if !ok {
		return nil, apperr.ErrUnauthorized
	}
	account, err := s.GetAccount(ctx, id.TenantID, accountID)
	if err != nil {
		return nil, err
	}
	return account.Roles, nil
}

// ListTenants 读取租户列表供聚合层只读使用。
func (s *Service) ListTenants(ctx context.Context) ([]contracts.TenantSummary, error) {
	var tenants []contracts.TenantSummary
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		tenants, err = tx.ListAllTenants(ctx)
		return err
	}); err != nil {
		return nil, apperr.ErrInternal.WithCause(err)
	}
	return tenants, nil
}

// PlatformAdminNames 按编号批量解析平台管理员姓名;只在平台事务里读,空列表不读库。
func (s *Service) PlatformAdminNames(ctx context.Context, adminIDs []int64) (map[int64]string, error) {
	if len(adminIDs) == 0 {
		return map[int64]string{}, nil
	}
	var rows []PlatformAdmin
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		rows, err = tx.BatchGetPlatformAdminNames(ctx, adminIDs)
		return err
	}); err != nil {
		return nil, apperr.ErrInternal.WithCause(err)
	}
	return platformAdminNameMap(rows), nil
}

// platformAdminNameMap 把读到的管理员整理成编号到姓名的映射。
func platformAdminNameMap(rows []PlatformAdmin) map[int64]string {
	out := make(map[int64]string, len(rows))
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out
}

// PlatformStats 返回平台身份统计。
func (s *Service) PlatformStats(ctx context.Context) (contracts.IdentityStats, error) {
	var stats StatsRow
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		row, err := tx.PlatformStats(ctx)
		if err != nil {
			return err
		}
		stats = row
		return nil
	}); err != nil {
		return contracts.IdentityStats{}, apperr.ErrInternal.WithCause(err)
	}
	return contracts.IdentityStats{TenantCount: stats.TenantCount, AccountCount: stats.AccountCount, TeacherCount: stats.TeacherCount, StudentCount: stats.StudentCount, SchoolAdminCount: stats.SchoolAdminCount, PlatformAdminCount: stats.PlatformAdminCount, ActiveAccountCount: stats.ActiveAccountCount, ActiveTenantCount: stats.ActiveTenantCount, PendingApplyCount: stats.PendingApplyCount, DisabledAccountCount: stats.DisabledAccountCount}, nil
}

// TenantStats 返回单租户身份统计。
func (s *Service) TenantStats(ctx context.Context, tenantID int64) (contracts.IdentityStats, error) {
	var stats StatsRow
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		row, err := tx.TenantStats(ctx, tenantID)
		if err != nil {
			return err
		}
		stats = row
		return nil
	}); err != nil {
		return contracts.IdentityStats{}, apperr.ErrInternal.WithCause(err)
	}
	return contracts.IdentityStats{TenantID: tenantID, AccountCount: stats.AccountCount, TeacherCount: stats.TeacherCount, StudentCount: stats.StudentCount, ActiveAccountCount: stats.ActiveAccountCount, DisabledAccountCount: stats.DisabledAccountCount}, nil
}

// QueryAuditLogs 按权限范围查询共享审计日志。
func (s *Service) QueryAuditLogs(ctx context.Context, query contracts.AuditQuery) (contracts.AuditQueryResult, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil {
		return contracts.AuditQueryResult{}, err
	}
	if query.TenantID < 0 || (!id.IsPlatform && (query.TenantID <= 0 || query.TenantID != id.TenantID)) {
		return contracts.AuditQueryResult{}, apperr.ErrCrossTenant
	}
	allTenants := id.IsPlatform && query.TenantID == 0
	query.Page, query.Size = pagex.Int32(int(query.Page), int(query.Size))
	filter := AuditQueryInput{TenantID: query.TenantID, AllTenants: allTenants, ActorID: query.ActorID, Action: query.Action, TargetType: query.TargetType, From: query.From, To: query.To, Page: query.Page, Size: query.Size}
	var rows []AuditLogRow
	var facetRows []AuditFacetRow
	read := func(ctx context.Context, tx TxStore) error {
		list, err := tx.QueryAuditLogs(ctx, filter)
		if err != nil {
			return err
		}
		rows = list
		facetRows, err = tx.QueryAuditActionFacets(ctx, filter)
		return err
	}
	if allTenants {
		err = s.store.PlatformTx(ctx, read)
	} else {
		err = s.store.TenantTx(ctx, query.TenantID, read)
	}
	if err != nil {
		return contracts.AuditQueryResult{}, apperr.AsAppError(err)
	}
	out := make([]contracts.AuditLogEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, contracts.AuditLogEntry{ID: row.ID, TenantID: row.TenantID, ActorID: row.ActorID, ActorRole: row.ActorRole, Action: row.Action, TargetType: row.TargetType, TargetID: row.TargetID, Detail: row.Detail, IP: row.IP, TraceID: row.TraceID, CreatedAt: row.CreatedAt})
	}
	byAction := pagex.FacetGroup{}
	for _, row := range facetRows {
		byAction.Add(row.Action, row.Count)
	}
	return contracts.AuditQueryResult{List: out, Total: byAction.Total(query.Action), Page: query.Page, Size: query.Size, ActionCounts: byAction}, nil
}

func (s *Service) tenantReadTx(ctx context.Context, tenantID int64, read func(context.Context, TxStore) error) error {
	if id, ok := tenant.FromContext(ctx); tenantID <= 0 || (ok && !id.IsPlatform && id.TenantID != tenantID) {
		return apperr.ErrCrossTenant
	}
	joined, err := s.store.TenantTxIfPresent(ctx, tenantID, read)
	if joined || err != nil {
		return err
	}
	return s.store.TenantTx(ctx, tenantID, read)
}

// ensureAccountVisibleInContext 用调用方上下文收敛账号摘要读取范围,避免跨租户 ID 枚举。
func ensureAccountVisibleInContext(ctx context.Context, accountTenantID int64) error {
	id, ok := tenant.FromContext(ctx)
	if !ok || id.IsPlatform {
		return nil
	}
	if id.TenantID <= 0 || id.TenantID != accountTenantID {
		return apperr.ErrCrossTenant
	}
	return nil
}

// AlertMetrics 供 M9 只读聚合，不暴露业务明细。
func (s *Service) AlertMetrics(ctx context.Context, q contracts.AlertMetricQuery) (map[string]float64, error) {
	var out map[string]float64
	err := s.store.TenantTx(ctx, q.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.ReadAlertMetrics(ctx, q)
		return err
	})
	return out, err
}

// AlertRecipients 为本校告警解析当前有效管理员。
func (s *Service) AlertRecipients(ctx context.Context, tenantID int64) ([]int64, error) {
	var out []int64
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.AlertRecipients(ctx, tenantID)
		return err
	})
	return out, err
}
