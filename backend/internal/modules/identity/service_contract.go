// identity service_contract 文件实现 internal/contracts 中 identity 对外只读契约。
package identity

import (
	"context"
	"slices"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/tenant"
	"chaimir/pkg/apperr"
)

// GetAccount 读取账号摘要,供审计、鉴权和聚合只读调用。
func (s *Service) GetAccount(ctx context.Context, tenantID, accountID int64) (contracts.AccountInfo, error) {
	account, err := s.readAccount(ctx, tenantID, accountID)
	if err != nil {
		return contracts.AccountInfo{}, err
	}
	phone, err := s.decryptPhone(account.PhoneEnc)
	if err != nil {
		return contracts.AccountInfo{}, apperr.ErrInternal.WithCause(err)
	}
	return ToContractAccount(account, phone), nil
}

func (s *Service) readAccount(ctx context.Context, tenantID, accountID int64) (Account, error) {
	var account Account
	if err := s.tenantReadTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		account, err = tx.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		return ensureAccountVisibleInContext(ctx, account.TenantID)
	}); err != nil {
		return Account{}, mapIdentityLookupError(err)
	}
	return account, nil
}

// BatchGetAccounts 批量读取账号摘要,避免高层模块形成 N+1 查询。
func (s *Service) BatchGetAccounts(ctx context.Context, tenantID int64, accountIDs []int64) ([]contracts.AccountInfo, error) {
	var accounts []Account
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
	out := make([]contracts.AccountInfo, 0, len(accounts))
	for _, account := range accounts {
		phone, err := s.decryptPhone(account.PhoneEnc)
		if err != nil {
			return nil, apperr.ErrInternal.WithCause(err)
		}
		out = append(out, ToContractAccount(account, phone))
	}
	return out, nil
}

// PlatformAccountNames 为已认证的平台管理员解析跨校审核提交者姓名。
func (s *Service) PlatformAccountNames(ctx context.Context, accountIDs []int64) (map[int64]string, error) {
	id, ok := tenant.FromContext(ctx)
	if !ok || id.AccountID <= 0 {
		return nil, apperr.ErrUnauthorized
	}
	if !id.IsPlatform || id.IsSystem {
		return nil, apperr.ErrForbidden
	}
	if len(accountIDs) == 0 {
		return map[int64]string{}, nil
	}
	var names map[int64]string
	err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		names, err = tx.PlatformAccountNames(ctx, accountIDs)
		return err
	})
	if err != nil {
		return nil, apperr.AsAppError(err)
	}
	return names, nil
}

// ListClassStudents 读取指定班级的在校学生摘要,实现 M6 按班级批量选课所需的契约。
// 走租户事务(RLS 生效)并显式传 tenant_id:调用方是同租户业务模块,不需要跨租户视角。
func (s *Service) ListClassStudents(ctx context.Context, tenantID, classID int64, page, size int) ([]contracts.AccountInfo, error) {
	if tenantID <= 0 || classID <= 0 {
		return nil, apperr.ErrIdentityOrgInvalidInput
	}
	var students []Account
	if err := s.tenantReadTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		// 先确认班级确属本租户,再取学生 —— 否则拿到空列表分不清「班级不存在」和「班里没人」。
		// 班级归档本身不需要在这里判:归档班级是整届毕业动作,同事务已把该学年学生账号一并
		// 归档(ArchiveClassesByAdmin),而查询只回 status=在用 的学生,已覆盖这一情形。
		exists, err := tx.ClassExists(ctx, tenantID, classID)
		if err != nil {
			return err
		}
		if !exists {
			return apperr.ErrIdentityOrgInvalidInput
		}
		students, _, err = tx.ListClassStudents(ctx, tenantID, classID, page, size)
		return err
	}); err != nil {
		return nil, apperr.AsAppError(err)
	}
	out := make([]contracts.AccountInfo, 0, len(students))
	for _, student := range students {
		// 本契约不下发手机号:选课只需要姓名与学号,查询也没有取回手机号密文。
		out = append(out, ToContractAccount(student, ""))
	}
	return out, nil
}

// HasRole 判断账号是否具备指定角色。
func (s *Service) HasRole(ctx context.Context, accountID int64, role string) (bool, error) {
	want, ok := contracts.RoleNumber(role)
	if !ok {
		return false, nil
	}
	id, ok := tenant.FromContext(ctx)
	if !ok {
		return false, apperr.ErrUnauthorized
	}
	account, err := s.readAccount(ctx, id.TenantID, accountID)
	if err != nil {
		return false, err
	}
	return slices.Contains(account.Roles, want), nil
}

// ListTenants 读取租户列表供聚合层只读使用。
func (s *Service) ListTenants(ctx context.Context) ([]contracts.TenantSummary, error) {
	var tenants []Tenant
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		rows, err := tx.ListAllTenants(ctx)
		if err != nil {
			return err
		}
		tenants = rows
		return nil
	}); err != nil {
		return nil, apperr.ErrInternal.WithCause(err)
	}
	out := make([]contracts.TenantSummary, 0, len(tenants))
	for _, t := range tenants {
		out = append(out, contracts.TenantSummary{TenantID: t.ID, Code: t.Code, Name: t.Name, Type: t.Type, Status: t.Status, DeployMode: t.DeployMode, ExpireAt: t.ExpireAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt})
	}
	return out, nil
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

// GetTenant 读取单个租户摘要供聚合层只读使用。
func (s *Service) GetTenant(ctx context.Context, tenantID int64) (contracts.TenantSummary, error) {
	var t Tenant
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		row, err := tx.GetTenantByID(ctx, tenantID)
		if err != nil {
			return err
		}
		t = row
		return nil
	}); err != nil {
		return contracts.TenantSummary{}, mapIdentityLookupError(err)
	}
	return contracts.TenantSummary{TenantID: t.ID, Code: t.Code, Name: t.Name, Type: t.Type, Status: t.Status, DeployMode: t.DeployMode, ExpireAt: t.ExpireAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}, nil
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
	id, ok := tenant.FromContext(ctx)
	if !ok || id.AccountID <= 0 {
		return contracts.AuditQueryResult{}, apperr.ErrUnauthorized
	}
	if query.TenantID < 0 || (!id.IsPlatform && (query.TenantID <= 0 || query.TenantID != id.TenantID)) {
		return contracts.AuditQueryResult{}, apperr.ErrCrossTenant
	}
	allTenants := id.IsPlatform && query.TenantID == 0
	page, size := pagex.Normalize(int(query.Page), int(query.Size))
	query.Page, query.Size = pagex.Int32(page, size)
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
	var err error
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
	return contracts.AuditQueryResult{List: out, Total: byAction.Total(query.Action), Page: query.Page, Size: query.Size, Facets: pagex.Facets{"action": byAction}.Map()}, nil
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

func mapIdentityLookupError(err error) error {
	if _, ok := apperr.As(err); ok {
		return apperr.AsAppError(err)
	}
	if db.IsNoRows(err) {
		return apperr.ErrNotFound.WithCause(err)
	}
	return apperr.ErrInternal.WithCause(err)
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
