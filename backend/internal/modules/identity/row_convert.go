// identity 行转换文件只负责 sqlc 行类型到模块领域模型的纯映射。
package identity

import (
	"chaimir/internal/modules/identity/internal/sqlcgen"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"

	"github.com/jackc/pgx/v5/pgtype"
)

// tenantFromRow 转换租户 sqlc 行为领域模型。
func tenantFromRow(row sqlcgen.Tenant) Tenant {
	return tenantFields(row.ID, row.Code, row.Name, row.Type, row.Status, row.DeployMode, row.ExpireAt, row.LogoRef, row.DisplayName, row.EnabledModules, row.AuthMode, row.EnableActivationCode, row.CreatedAt, row.UpdatedAt)
}

// tenantProvisionOutboxFromRow 转换新租户初始化 outbox 行。
func tenantProvisionOutboxFromRow(row sqlcgen.ClaimTenantProvisionOutboxRow) TenantProvisionOutbox {
	return TenantProvisionOutbox{
		TenantID:   row.TenantID,
		DeployMode: row.DeployMode,
		TraceID:    row.TraceID,
		Status:     row.Status,
		RetryCount: row.RetryCount,
		LastError:  pgtypex.TextValue(row.LastError),
		CreatedAt:  timex.FromTimestamptz(row.CreatedAt),
		LeaseToken: row.LeaseToken,
		LeaseUntil: timex.FromTimestamptz(row.LeaseUntil),
	}
}

// tenantFields 统一租户字段映射,避免普通查询和分页查询复制转换口径。
func tenantFields(id int64, code, name string, typ, status, deployMode int16, expireAt pgtype.Timestamptz, logoRef, displayName pgtype.Text, enabledModules []string, authMode int16, enableActivationCode bool, createdAt, updatedAt pgtype.Timestamptz) Tenant {
	return Tenant{
		ID:                   id,
		Code:                 code,
		Name:                 name,
		Type:                 typ,
		Status:               status,
		DeployMode:           deployMode,
		ExpireAt:             timex.PtrFromTimestamptz(expireAt),
		LogoRef:              pgtypex.TextValue(logoRef),
		DisplayName:          pgtypex.TextValue(displayName),
		EnabledModules:       enabledModules,
		AuthMode:             authMode,
		EnableActivationCode: enableActivationCode,
		CreatedAt:            timex.FromTimestamptz(createdAt),
		UpdatedAt:            timex.FromTimestamptz(updatedAt),
	}
}

// applicationFromRow 转换入驻申请 sqlc 行为领域模型。
func applicationFromRow(row sqlcgen.TenantApplication) TenantApplication {
	return TenantApplication{
		ID:               row.ID,
		SchoolName:       row.SchoolName,
		SchoolType:       row.SchoolType,
		ContactName:      row.ContactName,
		contactPhoneEnc:  row.ContactPhoneEnc,
		contactPhoneHash: row.ContactPhoneHash,
		contactEmailEnc:  row.ContactEmailEnc,
		contactEmailHash: row.ContactEmailHash,
		Status:           row.Status,
		RejectReason:     pgtypex.TextValue(row.RejectReason),
		ReviewedBy:       pgtypex.Int8Value(row.ReviewedBy),
		TenantID:         pgtypex.Int8Value(row.TenantID),
		SubmittedAt:      timex.FromTimestamptz(row.SubmittedAt),
		ReviewedAt:       timex.PtrFromTimestamptz(row.ReviewedAt),
	}
}

// accountFromRow 转换单账号查询行为领域模型。
func accountFromRow(row sqlcgen.GetAccountByIDRow) Account {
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
	}
}

// accountFromBatchRow 转换批量账号查询行为领域模型。
func accountFromBatchRow(row sqlcgen.BatchGetAccountsRow) Account {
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
	}
}

// authSessionFromRow 转换租户会话行为领域模型,不暴露 Refresh 明文。
func authSessionFromRow(row sqlcgen.AuthSession) AuthSession {
	return AuthSession{
		ID:               row.ID,
		TenantID:         row.TenantID,
		AccountID:        row.AccountID,
		LoginID:          row.LoginID,
		RefreshTokenHash: row.RefreshTokenHash,
		DeviceInfo:       pgtypex.TextValue(row.DeviceInfo),
		IP:               pgtypex.IPValue(row.Ip),
		Status:           row.Status,
		ExpireAt:         timex.FromTimestamptz(row.ExpireAt),
		CreatedAt:        timex.FromTimestamptz(row.CreatedAt),
	}
}

// platformAdminFromRow 转换平台管理员行为领域模型。
func platformAdminFromRow(row sqlcgen.PlatformAdmin) PlatformAdmin {
	return PlatformAdmin{
		ID:           row.ID,
		Username:     row.Username,
		PasswordHash: row.PasswordHash,
		Name:         row.Name,
		Status:       row.Status,
	}
}

func departmentFields(id, tenantID int64, name string, code pgtype.Text) Department {
	return Department{ID: id, TenantID: tenantID, Name: name, Code: pgtypex.TextValue(code)}
}

func majorFields(id, tenantID, departmentID int64, name string) Major {
	return Major{ID: id, TenantID: tenantID, DepartmentID: departmentID, Name: name}
}

func classFields(id, tenantID, majorID int64, name string, enrollmentYear, status int16) Class {
	return Class{ID: id, TenantID: tenantID, MajorID: majorID, Name: name, EnrollmentYear: enrollmentYear, Status: status}
}
