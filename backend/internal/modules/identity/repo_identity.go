// identity repo_identity 文件实现租户、账号、会话、短信、导入和审计的数据访问方法。
package identity

import (
	"context"
	"time"

	"chaimir/internal/modules/identity/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"
)

// GetPlatformAdminByUsername 按登录名读取平台管理员账号。
func (t *txStore) GetPlatformAdminByUsername(ctx context.Context, username string) (PlatformAdmin, error) {
	row, err := t.q.GetPlatformAdminByUsername(ctx, username)
	if err != nil {
		return PlatformAdmin{}, err
	}
	return platformAdminFromRow(row), nil
}

// CreateTenantProvisionOutbox 在租户创建事务内保存初始化事件。
func (t *txStore) CreateTenantProvisionOutbox(ctx context.Context, tenantID int64, traceID string) error {
	return t.q.CreateTenantProvisionOutbox(ctx, sqlcgen.CreateTenantProvisionOutboxParams{
		TenantID: tenantID, TraceID: traceID,
	})
}

// ClaimTenantProvisionOutbox 跨租户领取待发布或超时的初始化事件。
func (t *txStore) ClaimTenantProvisionOutbox(ctx context.Context, maxAttempts int32, lease time.Duration) (TenantProvisionOutbox, error) {
	leaseToken, err := pkgcrypto.RandomToken(48)
	if err != nil {
		return TenantProvisionOutbox{}, err
	}
	row, err := t.q.ClaimTenantProvisionOutbox(ctx, sqlcgen.ClaimTenantProvisionOutboxParams{LeaseToken: leaseToken, LeaseMs: lease.Milliseconds(), MaxAttempts: maxAttempts})
	if db.IsNoRows(err) {
		return TenantProvisionOutbox{}, nil
	}
	if err != nil {
		return TenantProvisionOutbox{}, err
	}
	return tenantProvisionOutboxFromRow(row), nil
}

// MarkTenantProvisionOutboxPublished 标记初始化事件已经发布。
func (t *txStore) MarkTenantProvisionOutboxPublished(ctx context.Context, tenantID int64, leaseToken string) error {
	_, err := t.q.MarkTenantProvisionOutboxPublished(ctx, sqlcgen.MarkTenantProvisionOutboxPublishedParams{TenantID: tenantID, LeaseToken: leaseToken})
	return err
}

// MarkTenantProvisionOutboxFailed 记录初始化事件发布失败原因供后续重试。
func (t *txStore) MarkTenantProvisionOutboxFailed(ctx context.Context, tenantID int64, lastError, leaseToken string, maxAttempts int32, retryDelay time.Duration) error {
	_, err := t.q.MarkTenantProvisionOutboxFailed(ctx, sqlcgen.MarkTenantProvisionOutboxFailedParams{
		TenantID: tenantID, LastError: pgtypex.Text(lastError), LeaseToken: leaseToken, MaxAttempts: maxAttempts, RetryMs: retryDelay.Milliseconds(),
	})
	return err
}

// LockPlatformAdmin 串行化同一平台账号的登录、刷新和凭据变更。
func (t *txStore) LockPlatformAdmin(ctx context.Context, id int64) error {
	_, err := t.q.LockPlatformAdmin(ctx, id)
	return err
}

// BatchGetPlatformAdminNames 按编号批量读取平台管理员的编号与姓名,不带口令与账号名。
func (t *txStore) BatchGetPlatformAdminNames(ctx context.Context, ids []int64) ([]PlatformAdmin, error) {
	rows, err := t.q.BatchGetPlatformAdminNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]PlatformAdmin, 0, len(rows))
	for _, row := range rows {
		out = append(out, PlatformAdmin{ID: row.ID, Name: row.Name})
	}
	return out, nil
}

// GetPlatformAdminByID 按 ID 读取平台管理员账号。
func (t *txStore) GetPlatformAdminByID(ctx context.Context, id int64) (PlatformAdmin, error) {
	row, err := t.q.GetPlatformAdminByID(ctx, id)
	if err != nil {
		return PlatformAdmin{}, err
	}
	return platformAdminFromRow(row), nil
}

// CreatePlatformAdminIfNotExists 幂等创建 SaaS 首个平台管理员,已存在时不覆盖密码。
func (t *txStore) CreatePlatformAdminIfNotExists(ctx context.Context, input CreatePlatformAdminInput) error {
	return t.q.CreatePlatformAdminIfNotExists(ctx, sqlcgen.CreatePlatformAdminIfNotExistsParams{
		ID:           input.ID,
		Username:     input.Username,
		PasswordHash: input.PasswordHash,
		Name:         input.Name,
		Status:       input.Status,
	})
}

// UpdatePlatformAdminPassword 更新平台管理员密码哈希。
func (t *txStore) UpdatePlatformAdminPassword(ctx context.Context, adminID int64, passwordHash string) error {
	return t.q.UpdatePlatformAdminPassword(ctx, sqlcgen.UpdatePlatformAdminPasswordParams{ID: adminID, PasswordHash: passwordHash})
}

// GetTenantByCode 按学校短码读取租户。
func (t *txStore) GetTenantByCode(ctx context.Context, code string) (Tenant, error) {
	row, err := t.q.GetTenantByCode(ctx, code)
	if err != nil {
		return Tenant{}, err
	}
	return tenantFromRow(row), nil
}

// GetTenantForUpdate 锁住配置快照，使学校配置与校徽更新串行。
func (t *txStore) GetTenantForUpdate(ctx context.Context, id int64) (Tenant, error) {
	row, err := t.q.GetTenantForUpdate(ctx, id)
	if err != nil {
		return Tenant{}, err
	}
	return tenantFromRow(row), nil
}

// GetTenantByID 按 ID 读取租户。
func (t *txStore) GetTenantByID(ctx context.Context, id int64) (Tenant, error) {
	row, err := t.q.GetTenantByID(ctx, id)
	if err != nil {
		return Tenant{}, err
	}
	return tenantFromRow(row), nil
}

// ListAllTenants 读取所有租户摘要,仅供聚合层只读汇总使用。
func (t *txStore) ListAllTenants(ctx context.Context) ([]Tenant, error) {
	rows, err := t.q.ListTenants(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Tenant, 0, len(rows))
	for _, row := range rows {
		out = append(out, tenantFromRow(row))
	}
	return out, nil
}

// CountTenantsByStatus 按状态聚合学校(套用关键词,不套用状态)。
func (t *txStore) CountTenantsByStatus(ctx context.Context, keyword string) (pagex.FacetGroup, error) {
	rows, err := t.q.CountTenantsByStatus(ctx, keyword)
	if err != nil {
		return nil, err
	}
	group := pagex.FacetGroup{}
	for _, row := range rows {
		group.Add(row.Status, row.Count)
	}
	return group, nil
}

// CountAccountsByStatus 按状态聚合本校账号(套用身份、班级与关键词,不套用状态)。
func (t *txStore) CountAccountsByStatus(ctx context.Context, query AccountQuery) (pagex.FacetGroup, error) {
	rows, err := t.q.CountAccountsByStatus(ctx, sqlcgen.CountAccountsByStatusParams{TenantID: t.tenantID, BaseIdentity: query.BaseIdentity, ClassID: query.ClassID, Keyword: query.Keyword, PhoneHash: query.PhoneHash})
	if err != nil {
		return nil, err
	}
	group := pagex.FacetGroup{}
	for _, row := range rows {
		group.Add(row.Status, row.Count)
	}
	return group, nil
}

// ListTenants 分页读取平台租户摘要。
// status 传 0、keyword 传空串表示该维度不过滤。
func (t *txStore) ListTenants(ctx context.Context, query TenantListQuery) ([]Tenant, error) {
	limit, offset := pagex.LimitOffset(query.Page, query.Size)
	rows, err := t.q.ListTenantsPaged(ctx, sqlcgen.ListTenantsPagedParams{
		Limit:   limit,
		Offset:  offset,
		Column3: query.Status,
		Column4: query.Keyword,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Tenant, 0, len(rows))
	for _, row := range rows {
		out = append(out, tenantFromRow(row))
	}
	return out, nil
}

// CreateTenant 创建学校租户及内联配置。
func (t *txStore) CreateTenant(ctx context.Context, input CreateTenantInput) (Tenant, error) {
	row, err := t.q.CreateTenant(ctx, sqlcgen.CreateTenantParams{
		ID:                   input.ID,
		Code:                 input.Code,
		Name:                 input.Name,
		Type:                 input.Type,
		Status:               input.Status,
		DeployMode:           input.DeployMode,
		ExpireAt:             pgtypex.TimestamptzPtr(input.ExpireAt),
		LogoRef:              pgtypex.Text(input.LogoRef),
		DisplayName:          pgtypex.Text(input.DisplayName),
		EnabledModules:       input.EnabledModules,
		AuthMode:             input.AuthMode,
		EnableActivationCode: input.EnableActivationCode,
	})
	if err != nil {
		return Tenant{}, err
	}
	return tenantFromRow(row), nil
}

// UpdateTenantConfig 更新租户配置字段。
func (t *txStore) UpdateTenantConfig(ctx context.Context, input UpdateTenantConfigInput) (Tenant, error) {
	row, err := t.q.UpdateTenantConfig(ctx, sqlcgen.UpdateTenantConfigParams{
		ID:                   input.TenantID,
		LogoRef:              pgtypex.Text(input.LogoRef),
		DisplayName:          pgtypex.Text(input.DisplayName),
		EnabledModules:       input.EnabledModules,
		AuthMode:             input.AuthMode,
		EnableActivationCode: input.EnableActivationCode,
	})
	if err != nil {
		return Tenant{}, err
	}
	return tenantFromRow(row), nil
}

// UpdateTenantStatus 更新租户启停和到期时间。
func (t *txStore) UpdateTenantStatus(ctx context.Context, input UpdateTenantStatusInput) (Tenant, error) {
	row, err := t.q.UpdateTenantStatus(ctx, sqlcgen.UpdateTenantStatusParams{
		ID:       input.TenantID,
		Status:   input.Status,
		ExpireAt: pgtypex.TimestamptzPtr(input.ExpireAt),
	})
	if err != nil {
		return Tenant{}, err
	}
	return tenantFromRow(row), nil
}

// CreateTenantApplication 创建学校入驻申请。
func (t *txStore) CreateTenantApplication(ctx context.Context, input TenantApplicationInput, id int64) (TenantApplication, error) {
	row, err := t.q.CreateTenantApplication(ctx, sqlcgen.CreateTenantApplicationParams{
		ID:               id,
		SchoolName:       input.SchoolName,
		SchoolType:       input.SchoolType,
		ContactName:      input.ContactName,
		ContactPhoneEnc:  input.ContactPhoneEnc,
		ContactPhoneHash: input.ContactPhoneHash,
		ContactEmailEnc:  input.ContactEmailEnc,
		ContactEmailHash: input.ContactEmailHash,
		Status:           ApplicationStatusPending,
	})
	if err != nil {
		return TenantApplication{}, err
	}
	return applicationFromRow(row), nil
}

// HasPendingTenantApplication 检查联系方式是否已有待审核申请，避免匿名重复写入。
func (t *txStore) HasPendingTenantApplication(ctx context.Context, phoneHash, emailHash []byte) (bool, error) {
	return t.q.HasPendingTenantApplication(ctx, sqlcgen.HasPendingTenantApplicationParams{ContactPhoneHash: phoneHash, ContactEmailHash: emailHash})
}

// GetTenantApplication 读取单个入驻申请。
func (t *txStore) GetTenantApplication(ctx context.Context, id int64) (TenantApplication, error) {
	row, err := t.q.GetTenantApplication(ctx, id)
	if err != nil {
		return TenantApplication{}, err
	}
	return applicationFromRow(row), nil
}

// ListTenantApplications 按状态读取入驻申请。
func (t *txStore) ListTenantApplications(ctx context.Context, status int16) ([]TenantApplication, error) {
	rows, err := t.q.ListTenantApplications(ctx, status)
	if err != nil {
		return nil, err
	}
	out := make([]TenantApplication, 0, len(rows))
	for _, row := range rows {
		out = append(out, applicationFromRow(row))
	}
	return out, nil
}

// ApproveTenantApplication 把待审核申请推进为已通过并绑定租户。
func (t *txStore) ApproveTenantApplication(ctx context.Context, id, reviewerID, tenantID int64) (TenantApplication, error) {
	row, err := t.q.ApproveTenantApplication(ctx, sqlcgen.ApproveTenantApplicationParams{
		ID:         id,
		Status:     ApplicationStatusApproved,
		ReviewedBy: pgtypex.Int8(reviewerID),
		TenantID:   pgtypex.Int8(tenantID),
	})
	if err != nil {
		return TenantApplication{}, err
	}
	return applicationFromRow(row), nil
}

// RejectTenantApplication 把待审核申请推进为已驳回。
func (t *txStore) RejectTenantApplication(ctx context.Context, id, reviewerID int64, reason string) (TenantApplication, error) {
	row, err := t.q.RejectTenantApplication(ctx, sqlcgen.RejectTenantApplicationParams{
		ID:           id,
		Status:       ApplicationStatusRejected,
		RejectReason: pgtypex.Text(reason),
		ReviewedBy:   pgtypex.Int8(reviewerID),
	})
	if err != nil {
		return TenantApplication{}, err
	}
	return applicationFromRow(row), nil
}

// CreateAccount 在同一行保存身份、学校管理权限与组织资料。
func (t *txStore) CreateAccount(ctx context.Context, input CreateAccountInput) (Account, error) {
	params := sqlcgen.CreateAccountParams{
		ID: input.ID, TenantID: input.TenantID, PhoneEnc: input.PhoneEnc, PhoneHash: input.PhoneHash,
		PasswordHash: pgtypex.Text(input.PasswordHash), Name: input.Name, BaseIdentity: input.BaseIdentity,
		Status: input.Status, MustChangePwd: input.MustChangePwd, ActivatedAt: pgtypex.TimestamptzPtr(input.ActivatedAt), IsSchoolAdmin: input.IsSchoolAdmin,
	}
	if input.Profile != nil {
		if err := t.lockOrganizationScope(ctx, input.TenantID); err != nil {
			return Account{}, err
		}
		if err := validateAccountOrganization(ctx, t, input.TenantID, input.BaseIdentity, input.Profile.OrgID); err != nil {
			return Account{}, err
		}
		params.No = pgtypex.Text(input.Profile.No)
		params.OrgID = pgtypex.Int8(input.Profile.OrgID)
		if input.BaseIdentity == BaseIdentityTeacher {
			params.Title = pgtypex.Text(input.Profile.Title)
		}
	}
	row, err := t.q.CreateAccount(ctx, params)
	if err != nil {
		return Account{}, err
	}
	return accountFromRow(sqlcgen.GetAccountByIDRow(row)), nil
}

// LockSchoolAdministrationScope 串行化同租户管理员角色及账号状态变更。
func (t *txStore) LockSchoolAdministrationScope(ctx context.Context, tenantID int64) error {
	return t.q.LockSchoolAdministrationScope(ctx, tenantID)
}

// LockAccount 在读取可变状态之前锁定租户账号,供单条和批量状态机共用。
func (t *txStore) LockAccount(ctx context.Context, tenantID, id int64) error {
	_, err := t.q.LockAccount(ctx, sqlcgen.LockAccountParams{TenantID: tenantID, ID: id})
	return err
}

// GetAccount 读取单个账号聚合快照。
func (t *txStore) GetAccount(ctx context.Context, id int64) (Account, error) {
	row, err := t.q.GetAccountByID(ctx, sqlcgen.GetAccountByIDParams{ID: id, TenantID: t.tenantID})
	if err != nil {
		return Account{}, err
	}
	return accountFromRow(row), nil
}

// BatchGetAccounts 批量读取账号聚合快照。
func (t *txStore) BatchGetAccounts(ctx context.Context, ids []int64) ([]Account, error) {
	rows, err := t.q.BatchGetAccounts(ctx, sqlcgen.BatchGetAccountsParams{AccountIds: ids, TenantID: t.tenantID})
	if err != nil {
		return nil, err
	}
	out := make([]Account, 0, len(rows))
	for _, row := range rows {
		out = append(out, accountFromBatchRow(row))
	}
	return out, nil
}

// ListAccountsByPhoneHash 特权读取手机号跨租户候选账号,仅用于预认证定位。
func (t *txStore) ListAccountsByPhoneHash(ctx context.Context, phoneHash []byte) ([]LoginCandidate, error) {
	rows, err := t.q.ListAccountsByPhoneHashPrivileged(ctx, phoneHash)
	if err != nil {
		return nil, err
	}
	out := make([]LoginCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, LoginCandidate{
			AccountID:      row.ID,
			TenantID:       row.TenantID,
			TenantCode:     row.TenantCode,
			TenantName:     row.TenantName,
			PasswordHash:   pgtypex.TextValue(row.PasswordHash),
			Name:           row.Name,
			BaseIdentity:   row.BaseIdentity,
			Status:         row.Status,
			MustChangePwd:  row.MustChangePwd,
			PwdFailedCount: row.PwdFailedCount,
			LockedUntil:    timex.PtrFromTimestamptz(row.LockedUntil),
		})
	}
	return out, nil
}

// GetAccountByPhoneHash 在已确定租户边界内按手机号哈希读取账号。
func (t *txStore) GetAccountByPhoneHash(ctx context.Context, tenantID int64, phoneHash []byte) (Account, error) {
	row, err := t.q.GetAccountByPhoneHash(ctx, sqlcgen.GetAccountByPhoneHashParams{TenantID: tenantID, PhoneHash: phoneHash})
	if err != nil {
		return Account{}, err
	}
	return Account{
		ID:             row.ID,
		TenantID:       row.TenantID,
		PhoneEnc:       row.PhoneEnc,
		PhoneHash:      row.PhoneHash,
		PasswordHash:   pgtypex.TextValue(row.PasswordHash),
		Name:           row.Name,
		BaseIdentity:   row.BaseIdentity,
		Status:         row.Status,
		MustChangePwd:  row.MustChangePwd,
		PwdFailedCount: row.PwdFailedCount,
		LockedUntil:    timex.PtrFromTimestamptz(row.LockedUntil),
		ActivatedAt:    timex.PtrFromTimestamptz(row.ActivatedAt),
		No:             pgtypex.TextValue(row.No),
		OrgID:          row.OrgID,
		EnrollmentYear: pgtypex.Int2Value(row.EnrollmentYear),
		Title:          pgtypex.TextValue(row.Title),
		Roles:          row.Roles,
		CreatedAt:      timex.FromTimestamptz(row.CreatedAt),
	}, nil
}

// GetAccountByNo 按学号或工号读取账号。
func (t *txStore) GetAccountByNo(ctx context.Context, no string) (Account, error) {
	row, err := t.q.GetAccountByNo(ctx, sqlcgen.GetAccountByNoParams{No: pgtypex.Text(no), TenantID: t.tenantID})
	if err != nil {
		return Account{}, err
	}
	return Account{
		ID:             row.ID,
		TenantID:       row.TenantID,
		PhoneEnc:       row.PhoneEnc,
		PhoneHash:      row.PhoneHash,
		PasswordHash:   pgtypex.TextValue(row.PasswordHash),
		Name:           row.Name,
		BaseIdentity:   row.BaseIdentity,
		Status:         row.Status,
		MustChangePwd:  row.MustChangePwd,
		PwdFailedCount: row.PwdFailedCount,
		LockedUntil:    timex.PtrFromTimestamptz(row.LockedUntil),
		ActivatedAt:    timex.PtrFromTimestamptz(row.ActivatedAt),
		No:             pgtypex.TextValue(row.No),
		OrgID:          row.OrgID,
		EnrollmentYear: pgtypex.Int2Value(row.EnrollmentYear),
		Title:          pgtypex.TextValue(row.Title),
		Roles:          row.Roles,
		CreatedAt:      timex.FromTimestamptz(row.CreatedAt),
	}, nil
}

// ListAccounts 分页读取学校管理员账号列表。
func (t *txStore) ListAccounts(ctx context.Context, query AccountQuery) ([]Account, error) {
	rows, err := t.q.ListAccounts(ctx, sqlcgen.ListAccountsParams{
		Column1:  query.Status,
		Column2:  query.BaseIdentity,
		Column3:  query.ClassID,
		Column4:  query.Keyword,
		Limit:    query.Size,
		Offset:   (query.Page - 1) * query.Size,
		Column7:  query.PhoneHash,
		TenantID: t.tenantID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Account, 0, len(rows))
	for _, row := range rows {
		out = append(out, Account{
			ID:             row.ID,
			TenantID:       row.TenantID,
			PhoneEnc:       row.PhoneEnc,
			PhoneHash:      row.PhoneHash,
			PasswordHash:   pgtypex.TextValue(row.PasswordHash),
			Name:           row.Name,
			BaseIdentity:   row.BaseIdentity,
			Status:         row.Status,
			MustChangePwd:  row.MustChangePwd,
			PwdFailedCount: row.PwdFailedCount,
			LockedUntil:    timex.PtrFromTimestamptz(row.LockedUntil),
			ActivatedAt:    timex.PtrFromTimestamptz(row.ActivatedAt),
			No:             pgtypex.TextValue(row.No),
			OrgID:          row.OrgID,
			EnrollmentYear: pgtypex.Int2Value(row.EnrollmentYear),
			Title:          pgtypex.TextValue(row.Title),
			Roles:          row.Roles,
			CreatedAt:      timex.FromTimestamptz(row.CreatedAt),
		})
	}
	return out, nil
}

func (t *txStore) PlatformAccountNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	rows, err := t.q.PlatformAccountNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(rows))
	for _, row := range rows {
		names[row.ID] = row.Name
	}
	return names, nil
}

// ListClassStudents 读取指定班级的在校学生摘要。
// 只返回跨模块契约需要的字段(编号、姓名、学号、身份、状态),
// 不带手机号密文与密码哈希 —— 契约调用方不需要,也不该经此拿到。
func (t *txStore) ListClassStudents(ctx context.Context, tenantID, classID int64, page, size int) ([]Account, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := t.q.ListClassStudents(ctx, sqlcgen.ListClassStudentsParams{TenantID: tenantID, OrgUnitID: pgtypex.Int8(classID), PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := t.q.CountClassStudents(ctx, sqlcgen.CountClassStudentsParams{TenantID: tenantID, OrgUnitID: pgtypex.Int8(classID)})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Account, 0, len(rows))
	for _, row := range rows {
		out = append(out, Account{
			ID:           row.ID,
			TenantID:     row.TenantID,
			Name:         row.Name,
			BaseIdentity: row.BaseIdentity,
			Status:       row.Status,
			No:           pgtypex.TextValue(row.No),
			OrgID:        classID,
		})
	}
	return out, total, nil
}

// UpdateAccountEditable 更新账号可编辑字段并返回最新账号快照。
func (t *txStore) UpdateAccountEditable(ctx context.Context, tenantID, accountID int64, req UpdateAccountRequest) (Account, error) {
	if err := t.lockOrganizationScope(ctx, tenantID); err != nil {
		return Account{}, err
	}
	current, err := t.GetAccount(ctx, accountID)
	if err != nil {
		return Account{}, err
	}
	if err := validateAccountOrganization(ctx, t, tenantID, current.BaseIdentity, req.OrgID.Int64()); err != nil {
		return Account{}, err
	}
	if err := t.q.UpdateAccountEditable(ctx, sqlcgen.UpdateAccountEditableParams{ID: accountID, TenantID: tenantID, Name: req.Name, OrgID: req.OrgID.Int64(), Title: pgtypex.Text(req.Title)}); err != nil {
		return Account{}, err
	}

	return t.GetAccount(ctx, accountID)
}

// UpdateAccountStatus 更新账号状态，注销由取消状态唯一表达。
func (t *txStore) UpdateAccountStatus(ctx context.Context, accountID, tenantID int64, status int16) (Account, error) {
	row, err := t.q.UpdateAccountStatus(ctx, sqlcgen.UpdateAccountStatusParams{
		ID:       accountID,
		TenantID: tenantID,
		Status:   status,
	})
	if err != nil {
		return Account{}, err
	}
	return Account{ID: row.ID, TenantID: row.TenantID, Name: row.Name, BaseIdentity: row.BaseIdentity, Status: row.Status}, nil
}

// UpdateAccountPassword 更新密码哈希和首登状态。
func (t *txStore) UpdateAccountPassword(ctx context.Context, accountID, tenantID int64, passwordHash string, mustChange bool, status int16) (Account, error) {
	now := timex.Now()
	row, err := t.q.UpdateAccountPassword(ctx, sqlcgen.UpdateAccountPasswordParams{
		ID:            accountID,
		TenantID:      tenantID,
		PasswordHash:  pgtypex.Text(passwordHash),
		MustChangePwd: mustChange,
		Status:        status,
		ActivatedAt:   timex.RequiredTimestamptz(now),
	})
	if err != nil {
		return Account{}, err
	}
	return Account{ID: row.ID, TenantID: row.TenantID, Name: row.Name, BaseIdentity: row.BaseIdentity, Status: row.Status}, nil
}

// ActivateSSOAccount 把 SSO 首登命中的待激活账号推进为正常状态。
func (t *txStore) ActivateSSOAccount(ctx context.Context, accountID, tenantID int64) (Account, error) {
	if _, err := t.q.ActivateSSOAccount(ctx, sqlcgen.ActivateSSOAccountParams{ID: accountID, TenantID: tenantID}); err != nil {
		return Account{}, err
	}
	return t.GetAccount(ctx, accountID)
}

// UpdateAccountPhone 更新账号手机号密文和查询哈希。
func (t *txStore) UpdateAccountPhone(ctx context.Context, tenantID, accountID int64, phoneEnc, phoneHash []byte) (Account, error) {
	if err := t.q.UpdateAccountPhone(ctx, sqlcgen.UpdateAccountPhoneParams{ID: accountID, TenantID: tenantID, PhoneEnc: phoneEnc, PhoneHash: phoneHash}); err != nil {
		return Account{}, err
	}
	return t.GetAccount(ctx, accountID)
}

// RecordPasswordFailure 原子累计失败次数，达到阈值后锁定账号。
func (t *txStore) RecordPasswordFailure(ctx context.Context, accountID, tenantID int64, maxFailures int16, lockedUntil *time.Time) error {
	_, err := t.q.RecordPasswordFailure(ctx, sqlcgen.RecordPasswordFailureParams{
		AccountID:   accountID,
		TenantID:    tenantID,
		MaxFailures: maxFailures,
		LockUntil:   pgtypex.TimestamptzPtr(lockedUntil),
	})
	return err
}

// ClearPasswordFailure 清除账号密码失败计数。
func (t *txStore) ClearPasswordFailure(ctx context.Context, accountID, tenantID int64) error {
	return t.q.ClearPasswordFailure(ctx, sqlcgen.ClearPasswordFailureParams{ID: accountID, TenantID: tenantID})
}

// SetSchoolAdmin 修改教师的学校管理授权。
func (t *txStore) SetSchoolAdmin(ctx context.Context, tenantID, accountID int64, enabled bool) error {
	return t.q.SetSchoolAdmin(ctx, sqlcgen.SetSchoolAdminParams{TenantID: tenantID, ID: accountID, IsSchoolAdmin: enabled})
}

// CountActiveSchoolAdmins 统计学校内正常且未注销的管理员。
func (t *txStore) CountActiveSchoolAdmins(ctx context.Context, tenantID int64) (int64, error) {
	return t.q.CountActiveSchoolAdmins(ctx, tenantID)
}

// RevokeAccountSessions 吊销租户账号的全部有效会话。
func (t *txStore) RevokeAccountSessions(ctx context.Context, tenantID, accountID int64) error {
	return t.q.RevokeAccountSessions(ctx, sqlcgen.RevokeAccountSessionsParams{TenantID: tenantID, AccountID: accountID})
}

// RevokeOtherAccountSessions 吊销租户账号除当前会话外的全部有效会话。
func (t *txStore) RevokeOtherAccountSessions(ctx context.Context, tenantID, accountID, keepSessionID int64) error {
	return t.q.RevokeOtherAccountSessions(ctx, sqlcgen.RevokeOtherAccountSessionsParams{TenantID: tenantID, AccountID: accountID, ID: keepSessionID})
}

// CreateAuthSession 创建租户 Refresh 会话。
func (t *txStore) CreateAuthSession(ctx context.Context, input CreateSessionInput) (AuthSession, error) {
	ip, err := pgtypex.IP(input.IP)
	if err != nil {
		return AuthSession{}, err
	}
	row, err := t.q.CreateAuthSession(ctx, sqlcgen.CreateAuthSessionParams{
		ID:               input.ID,
		TenantID:         input.TenantID,
		AccountID:        input.AccountID,
		LoginID:          input.LoginID,
		RefreshTokenHash: input.RefreshTokenHash,
		DeviceInfo:       pgtypex.Text(input.DeviceInfo),
		Ip:               ip,
		Status:           SessionStatusActive,
		ExpireAt:         timex.RequiredTimestamptz(input.ExpireAt),
	})
	if err != nil {
		return AuthSession{}, err
	}
	return authSessionFromRow(row), nil
}

// GetAuthSessionByRefreshHash 读取租户 Refresh 会话。
func (t *txStore) GetAuthSessionByRefreshHash(ctx context.Context, hash []byte) (AuthSession, error) {
	row, err := t.q.GetAuthSessionByRefreshHashPrivileged(ctx, hash)
	if err != nil {
		return AuthSession{}, err
	}
	return authSessionFromRow(row), nil
}

// GetAuthSessionByID 按服务端会话 ID 读取租户 Refresh 会话。
func (t *txStore) GetAuthSessionByID(ctx context.Context, tenantID, sessionID int64) (AuthSession, error) {
	row, err := t.q.GetAuthSessionByID(ctx, sqlcgen.GetAuthSessionByIDParams{TenantID: tenantID, ID: sessionID})
	if err != nil {
		return AuthSession{}, err
	}
	return authSessionFromRow(row), nil
}

func (t *txStore) GetActiveAuthSessionByLogin(ctx context.Context, tenantID, accountID, loginID int64) (AuthSession, error) {
	row, err := t.q.GetActiveAuthSessionByLogin(ctx, sqlcgen.GetActiveAuthSessionByLoginParams{TenantID: tenantID, AccountID: accountID, LoginID: loginID})
	if err != nil {
		return AuthSession{}, err
	}
	return authSessionFromRow(row), nil
}

// ListAuthSessionsByAccount 读取当前账号全部 Refresh 会话供个人中心展示。
func (t *txStore) ListAuthSessionsByAccount(ctx context.Context, tenantID, accountID int64) ([]AuthSession, error) {
	rows, err := t.q.ListAuthSessionsByAccount(ctx, sqlcgen.ListAuthSessionsByAccountParams{TenantID: tenantID, AccountID: accountID})
	if err != nil {
		return nil, err
	}
	out := make([]AuthSession, 0, len(rows))
	for _, row := range rows {
		out = append(out, authSessionFromRow(row))
	}
	return out, nil
}

// RevokeAuthSession 吊销单个租户 Refresh 会话。
func (t *txStore) RevokeAuthSession(ctx context.Context, tenantID, sessionID int64) error {
	affected, err := t.q.RevokeAuthSessionByID(ctx, sqlcgen.RevokeAuthSessionByIDParams{TenantID: tenantID, ID: sessionID})
	if err != nil {
		return err
	}
	if affected == 0 {
		return apperr.ErrIdentitySessionInvalid
	}
	return nil
}

// CreatePlatformAuthSession 创建平台管理员 Refresh 会话。
func (t *txStore) CreatePlatformAuthSession(ctx context.Context, input CreatePlatformSessionInput) (PlatformAuthSession, error) {
	ip, err := pgtypex.IP(input.IP)
	if err != nil {
		return PlatformAuthSession{}, err
	}
	row, err := t.q.CreatePlatformAuthSession(ctx, sqlcgen.CreatePlatformAuthSessionParams{
		ID:               input.ID,
		PlatformAdminID:  input.PlatformAdminID,
		RefreshTokenHash: input.RefreshTokenHash,
		DeviceInfo:       pgtypex.Text(input.DeviceInfo),
		Ip:               ip,
		Status:           SessionStatusActive,
		ExpireAt:         timex.RequiredTimestamptz(input.ExpireAt),
	})
	if err != nil {
		return PlatformAuthSession{}, err
	}
	return PlatformAuthSession{ID: row.ID, PlatformAdminID: row.PlatformAdminID, RefreshTokenHash: row.RefreshTokenHash, Status: row.Status, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}, nil
}

// GetPlatformAuthSessionByRefreshHash 读取平台管理员 Refresh 会话。
func (t *txStore) GetPlatformAuthSessionByRefreshHash(ctx context.Context, hash []byte) (PlatformAuthSession, error) {
	row, err := t.q.GetPlatformAuthSessionByRefreshHash(ctx, hash)
	if err != nil {
		return PlatformAuthSession{}, err
	}
	return PlatformAuthSession{ID: row.ID, PlatformAdminID: row.PlatformAdminID, RefreshTokenHash: row.RefreshTokenHash, Status: row.Status, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}, nil
}

// GetPlatformAuthSessionByID 按服务端会话 ID 读取平台管理员 Refresh 会话。
func (t *txStore) GetPlatformAuthSessionByID(ctx context.Context, sessionID int64) (PlatformAuthSession, error) {
	row, err := t.q.GetPlatformAuthSessionByID(ctx, sessionID)
	if err != nil {
		return PlatformAuthSession{}, err
	}
	return PlatformAuthSession{ID: row.ID, PlatformAdminID: row.PlatformAdminID, RefreshTokenHash: row.RefreshTokenHash, DeviceInfo: pgtypex.TextValue(row.DeviceInfo), IP: pgtypex.IPValue(row.Ip), Status: row.Status, ExpireAt: timex.FromTimestamptz(row.ExpireAt), CreatedAt: timex.FromTimestamptz(row.CreatedAt)}, nil
}

// ListPlatformAuthSessionsByAdmin 读取平台管理员全部服务端 Refresh 会话。
func (t *txStore) ListPlatformAuthSessionsByAdmin(ctx context.Context, platformAdminID int64) ([]PlatformAuthSession, error) {
	rows, err := t.q.ListPlatformAuthSessionsByAdmin(ctx, platformAdminID)
	if err != nil {
		return nil, err
	}
	out := make([]PlatformAuthSession, 0, len(rows))
	for _, row := range rows {
		out = append(out, PlatformAuthSession{ID: row.ID, PlatformAdminID: row.PlatformAdminID, RefreshTokenHash: row.RefreshTokenHash, DeviceInfo: pgtypex.TextValue(row.DeviceInfo), IP: pgtypex.IPValue(row.Ip), Status: row.Status, ExpireAt: timex.FromTimestamptz(row.ExpireAt), CreatedAt: timex.FromTimestamptz(row.CreatedAt)})
	}
	return out, nil
}

// RevokePlatformSessions 吊销平台管理员全部有效会话。
func (t *txStore) RevokePlatformSessions(ctx context.Context, platformAdminID int64) error {
	return t.q.RevokePlatformSessions(ctx, platformAdminID)
}

// RevokeOtherPlatformSessions 吊销平台管理员除当前会话外的全部有效会话。
func (t *txStore) RevokeOtherPlatformSessions(ctx context.Context, platformAdminID, keepSessionID int64) error {
	return t.q.RevokeOtherPlatformSessions(ctx, sqlcgen.RevokeOtherPlatformSessionsParams{PlatformAdminID: platformAdminID, ID: keepSessionID})
}

// RevokePlatformAuthSession 吊销单个平台管理员会话。
func (t *txStore) RevokePlatformAuthSession(ctx context.Context, sessionID int64) error {
	affected, err := t.q.RevokePlatformAuthSessionByID(ctx, sessionID)
	if err != nil {
		return err
	}
	if affected == 0 {
		return apperr.ErrIdentitySessionInvalid
	}
	return nil
}

// CreateSMSCode 写入短信验证码哈希。
func (t *txStore) CreateSMSCode(ctx context.Context, input CreateSMSCodeInput) (SMSCode, error) {
	row, err := t.q.CreateSMSCode(ctx, sqlcgen.CreateSMSCodeParams{
		TenantID:  input.TenantID,
		PhoneHash: input.PhoneHash,
		CodeHash:  input.CodeHash,
		Scene:     input.Scene,
		ExpireAt:  timex.RequiredTimestamptz(input.ExpireAt),
	})
	if err != nil {
		return SMSCode{}, err
	}
	return SMSCode{TenantID: row.TenantID, PhoneHash: row.PhoneHash, CodeHash: row.CodeHash, Scene: row.Scene, ExpireAt: timex.FromTimestamptz(row.ExpireAt), VerifyAttempts: row.VerifyAttempts}, nil
}

// GetSMSCode 锁定读取该租户、手机号哈希和用途唯一的当前验证码。
func (t *txStore) GetSMSCode(ctx context.Context, tenantID int64, phoneHash []byte, scene int16) (SMSCode, error) {
	row, err := t.q.GetSMSCode(ctx, sqlcgen.GetSMSCodeParams{TenantID: tenantID, PhoneHash: phoneHash, Scene: scene})
	if err != nil {
		return SMSCode{}, err
	}
	return SMSCode{TenantID: row.TenantID, PhoneHash: row.PhoneHash, CodeHash: row.CodeHash, Scene: row.Scene, ExpireAt: timex.FromTimestamptz(row.ExpireAt), VerifyAttempts: row.VerifyAttempts}, nil
}

// ConsumeSMSCode 在调用方事务内删除已经验证的当前凭据。
func (t *txStore) ConsumeSMSCode(ctx context.Context, tenantID int64, phoneHash []byte, scene int16) (int64, error) {
	return t.q.ConsumeSMSCode(ctx, sqlcgen.ConsumeSMSCodeParams{TenantID: tenantID, PhoneHash: phoneHash, Scene: scene})
}

// IncrementSMSVerifyAttempts 增加短信验证码失败尝试次数。
func (t *txStore) IncrementSMSVerifyAttempts(ctx context.Context, tenantID int64, phoneHash []byte, scene int16) error {
	return t.q.IncrementSMSVerifyAttempts(ctx, sqlcgen.IncrementSMSVerifyAttemptsParams{TenantID: tenantID, PhoneHash: phoneHash, Scene: scene})
}

// DeleteExpiredSMSCodes 按租户内凭据有效期批量清理过期验证码状态。
func (t *txStore) DeleteExpiredSMSCodes(ctx context.Context, batchSize int32) (int64, error) {
	return t.q.DeleteExpiredSMSCodes(ctx, batchSize)
}

// CreateActivationCode 写入账号激活码哈希。
func (t *txStore) CreateActivationCode(ctx context.Context, input CreateActivationInput) (ActivationCode, error) {
	row, err := t.q.CreateActivationCode(ctx, sqlcgen.CreateActivationCodeParams{
		TenantID:  input.TenantID,
		AccountID: input.AccountID,
		CodeHash:  input.CodeHash,
		ExpireAt:  timex.RequiredTimestamptz(input.ExpireAt),
	})
	if err != nil {
		return ActivationCode{}, err
	}
	return ActivationCode{TenantID: row.TenantID, AccountID: row.AccountID, CodeHash: row.CodeHash, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}, nil
}

// GetActivationCodeByHash 读取激活码哈希对应记录。
func (t *txStore) GetActivationCodeByHash(ctx context.Context, codeHash []byte) (ActivationCode, error) {
	row, err := t.q.GetActivationCodeByHashPrivileged(ctx, codeHash)
	if err != nil {
		return ActivationCode{}, err
	}
	return ActivationCode{TenantID: row.TenantID, AccountID: row.AccountID, CodeHash: row.CodeHash, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}, nil
}

// ConsumeActivationCode 删除当前账号激活事务实际使用的未过期凭据。
func (t *txStore) ConsumeActivationCode(ctx context.Context, tenantID, accountID int64, codeHash []byte) (int64, error) {
	return t.q.ConsumeActivationCode(ctx, sqlcgen.ConsumeActivationCodeParams{
		TenantID: tenantID, AccountID: accountID, CodeHash: codeHash,
	})
}

// DeleteActivationCodesForAccount 清除激活成功后已无效的同账号其他激活凭据。
func (t *txStore) DeleteActivationCodesForAccount(ctx context.Context, tenantID, accountID int64) error {
	return t.q.DeleteActivationCodesForAccount(ctx, sqlcgen.DeleteActivationCodesForAccountParams{
		TenantID: tenantID, AccountID: accountID,
	})
}

// DeleteExpiredActivationCodes 按有效期批量清理过期激活凭据。
func (t *txStore) DeleteExpiredActivationCodes(ctx context.Context, batchSize int32) (int64, error) {
	return t.q.DeleteExpiredActivationCodes(ctx, batchSize)
}

// UpsertSSOConfig 创建或更新租户 SSO 配置。
func (t *txStore) UpsertSSOConfig(ctx context.Context, input UpsertSSOInput) (SSOConfig, error) {
	row, err := t.q.UpsertSSOConfig(ctx, sqlcgen.UpsertSSOConfigParams{
		TenantID:   input.TenantID,
		Type:       input.Type,
		Config:     input.Config,
		MatchField: input.MatchField,
		Enabled:    input.Enabled,
	})
	if err != nil {
		return SSOConfig{}, err
	}
	return SSOConfig{TenantID: row.TenantID, Type: row.Type, Config: row.Config, MatchField: row.MatchField, Enabled: row.Enabled}, nil
}

// GetSSOConfig 读取指定类型 SSO 配置。
func (t *txStore) GetSSOConfig(ctx context.Context, tenantID int64, typ int16) (SSOConfig, error) {
	row, err := t.q.GetSSOConfig(ctx, sqlcgen.GetSSOConfigParams{TenantID: tenantID, Type: typ})
	if err != nil {
		return SSOConfig{}, err
	}
	return SSOConfig{TenantID: row.TenantID, Type: row.Type, Config: row.Config, MatchField: row.MatchField, Enabled: row.Enabled}, nil
}

// ListSSOConfigs 读取租户全部 SSO 配置。
func (t *txStore) ListSSOConfigs(ctx context.Context, tenantID int64) ([]SSOConfig, error) {
	rows, err := t.q.ListSSOConfigs(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]SSOConfig, 0, len(rows))
	for _, row := range rows {
		out = append(out, SSOConfig{TenantID: row.TenantID, Type: row.Type, Config: row.Config, MatchField: row.MatchField, Enabled: row.Enabled})
	}
	return out, nil
}

// CreateImportPreview 持久化导入预览中间态。
func (t *txStore) CreateImportPreview(ctx context.Context, input CreateImportPreviewInput) (ImportPreview, error) {
	row, err := t.q.CreateImportPreview(ctx, sqlcgen.CreateImportPreviewParams{
		ID:         input.ID,
		TenantID:   input.TenantID,
		OperatorID: input.OperatorID,
		TargetType: input.TargetType,
		FileName:   input.FileName,
		Rows:       input.Rows,
		Result:     input.PreviewResult,
		ExpireAt:   timex.RequiredTimestamptz(input.ExpireAt),
	})
	if err != nil {
		return ImportPreview{}, err
	}
	return ImportPreview{ID: row.ID, TenantID: row.TenantID, OperatorID: row.OperatorID, TargetType: row.TargetType, FileName: row.FileName, Rows: row.Rows, PreviewResult: row.PreviewResult, Status: row.Status, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}, nil
}

// GetImportPreview 按操作人读取导入预览中间态,防止同租户其他管理员提交不属于自己的预览。
func (t *txStore) GetImportPreview(ctx context.Context, tenantID, operatorID, id int64) (ImportPreview, error) {
	row, err := t.q.GetImportPreview(ctx, sqlcgen.GetImportPreviewParams{ID: id, TenantID: tenantID, OperatorID: operatorID})
	if err != nil {
		return ImportPreview{}, err
	}
	return ImportPreview{ID: row.ID, TenantID: row.TenantID, OperatorID: row.OperatorID, TargetType: row.TargetType, FileName: row.FileName, Rows: row.Rows, PreviewResult: row.PreviewResult, Status: row.Status, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}, nil
}

// ListPendingImportPreviews只读本人尚可恢复的预览元信息,原始行留在提交链路内。
func (t *txStore) ListPendingImportPreviews(ctx context.Context, tenantID, operatorID int64, targetType int16, page, size int) ([]ImportPreview, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := t.q.ListPendingImportPreviews(ctx, sqlcgen.ListPendingImportPreviewsParams{TenantID: tenantID, OperatorID: operatorID, TargetType: targetType, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := t.q.CountPendingImportPreviews(ctx, sqlcgen.CountPendingImportPreviewsParams{TenantID: tenantID, OperatorID: operatorID, TargetType: targetType})
	if err != nil {
		return nil, 0, err
	}
	items := make([]ImportPreview, 0, len(rows))
	for _, row := range rows {
		items = append(items, ImportPreview{ID: row.ID, TenantID: tenantID, OperatorID: operatorID, TargetType: row.TargetType, FileName: row.FileName, PreviewResult: row.PreviewResult, Status: ImportPreviewPending, ExpireAt: timex.FromTimestamptz(row.ExpireAt)})
	}
	return items, total, nil
}

// DiscardImportPreview只清除本人待提交预览,并让并发提交/放弃由同一行锁排序。
func (t *txStore) DiscardImportPreview(ctx context.Context, tenantID, operatorID, id int64) error {
	affected, err := t.q.DiscardImportPreview(ctx, sqlcgen.DiscardImportPreviewParams{ID: id, TenantID: tenantID, OperatorID: operatorID})
	if err != nil {
		return err
	}
	if affected != 1 {
		return apperr.ErrIdentityImportPreviewExpired
	}
	return nil
}

func (t *txStore) CompleteImportBatch(ctx context.Context, input CompleteImportBatchInput) (ImportBatch, error) {
	row, err := t.q.CompleteImportBatch(ctx, sqlcgen.CompleteImportBatchParams{ID: input.ID, TenantID: input.TenantID, OperatorID: input.OperatorID, Result: input.Result})
	if db.IsNoRows(err) {
		return ImportBatch{}, apperr.ErrIdentityImportPreviewExpired
	}
	if err != nil {
		return ImportBatch{}, err
	}
	return ImportBatch{ID: row.ID, TenantID: row.TenantID, OperatorID: row.OperatorID, TargetType: row.TargetType, FileName: row.FileName, Total: row.Total, Success: row.Success, Failed: row.Failed, CreatedAt: timex.FromTimestamptz(row.CreatedAt)}, nil
}

// ListImportBatches 读取导入批次历史。
func (t *txStore) ListImportBatches(ctx context.Context, tenantID int64) ([]ImportBatch, error) {
	rows, err := t.q.ListImportBatches(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]ImportBatch, 0, len(rows))
	for _, row := range rows {
		out = append(out, ImportBatch{ID: row.ID, TenantID: row.TenantID, OperatorID: row.OperatorID, TargetType: row.TargetType, FileName: row.FileName, Total: row.Total, Success: row.Success, Failed: row.Failed, CreatedAt: timex.FromTimestamptz(row.CreatedAt)})
	}
	return out, nil
}

// WriteAudit 写入全平台唯一 audit_log。
func (t *txStore) WriteAudit(ctx context.Context, input WriteAuditInput) error {
	ip, err := pgtypex.IP(input.IP)
	if err != nil {
		return err
	}
	return t.q.CreateAuditLog(ctx, sqlcgen.CreateAuditLogParams{
		ID:         input.ID,
		TenantID:   pgtypex.Int8(input.TenantID),
		ActorID:    input.ActorID,
		ActorRole:  input.ActorRole,
		Action:     input.Action,
		TargetType: input.TargetType,
		TargetID:   pgtypex.Int8(input.TargetID),
		Detail:     input.Detail,
		Ip:         ip,
		TraceID:    pgtypex.Text(input.TraceID),
	})
}

// QueryAuditLogs 按条件分页查询共享审计日志。
func (t *txStore) QueryAuditLogs(ctx context.Context, query AuditQueryInput) ([]AuditLogRow, error) {
	rows, err := t.q.QueryAuditLogs(ctx, sqlcgen.QueryAuditLogsParams{
		AllTenants: query.AllTenants,
		TenantID:   query.TenantID,
		ActorID:    query.ActorID,
		Action:     query.Action,
		TargetType: query.TargetType,
		FromAt:     timex.Timestamptz(query.From),
		ToAt:       timex.Timestamptz(query.To),
		PageLimit:  query.Size,
		PageOffset: (query.Page - 1) * query.Size,
	})
	if err != nil {
		return nil, err
	}
	// audit_log 的 tenant_id/target_id 允许平台级空值,转换时保留零值语义给 service 判定范围。
	out := make([]AuditLogRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, AuditLogRow{
			ID:         row.ID,
			TenantID:   pgtypex.Int8Value(row.TenantID),
			ActorID:    row.ActorID,
			ActorRole:  row.ActorRole,
			Action:     row.Action,
			TargetType: row.TargetType,
			TargetID:   pgtypex.Int8Value(row.TargetID),
			Detail:     string(row.Detail),
			IP:         pgtypex.IPValue(row.Ip),
			TraceID:    pgtypex.TextValue(row.TraceID),
			CreatedAt:  timex.FromTimestamptz(row.CreatedAt),
		})
	}
	return out, nil
}

// QueryAuditActionFacets 按与审计列表完全相同的权限和过滤条件统计动作。
func (t *txStore) QueryAuditActionFacets(ctx context.Context, query AuditQueryInput) ([]AuditFacetRow, error) {
	// 动作分组不套用动作筛选:选中一个动作后,下拉里其他动作的数字仍然可见
	rows, err := t.q.QueryAuditActionFacets(ctx, sqlcgen.QueryAuditActionFacetsParams{TenantID: query.TenantID, AllTenants: query.AllTenants, ActorID: query.ActorID, TargetType: query.TargetType, FromAt: timex.Timestamptz(query.From), ToAt: timex.Timestamptz(query.To)})
	if err != nil {
		return nil, err
	}
	out := make([]AuditFacetRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, AuditFacetRow{Action: row.Action, Count: row.Count})
	}
	return out, nil
}

// PlatformStats 读取平台身份统计。
func (t *txStore) PlatformStats(ctx context.Context) (StatsRow, error) {
	row, err := t.q.PlatformStats(ctx)
	if err != nil {
		return StatsRow{}, err
	}
	return StatsRow{
		TenantCount:          row.TenantCount,
		AccountCount:         row.AccountCount,
		TeacherCount:         row.TeacherCount,
		StudentCount:         row.StudentCount,
		SchoolAdminCount:     row.SchoolAdminCount,
		PlatformAdminCount:   row.PlatformAdminCount,
		ActiveAccountCount:   row.ActiveAccountCount,
		ActiveTenantCount:    row.ActiveTenantCount,
		PendingApplyCount:    row.PendingApplyCount,
		DisabledAccountCount: row.DisabledAccountCount,
	}, nil
}

// TenantStats 读取单租户身份统计。
func (t *txStore) TenantStats(ctx context.Context, tenantID int64) (StatsRow, error) {
	row, err := t.q.TenantStats(ctx, tenantID)
	if err != nil {
		return StatsRow{}, err
	}
	return StatsRow{
		AccountCount:         row.AccountCount,
		TeacherCount:         row.TeacherCount,
		StudentCount:         row.StudentCount,
		ActiveAccountCount:   row.ActiveAccountCount,
		DisabledAccountCount: row.DisabledAccountCount,
	}, nil
}
