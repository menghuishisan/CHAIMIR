// identity 转换文件只做领域模型、DTO 和契约对象之间的纯映射。
package identity

import (
	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/secretmap"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/privacy"
)

// ToTenantDTO 把租户领域快照转换为 HTTP 响应 DTO,并拒绝损坏的租户配置。
func ToTenantDTO(t Tenant) (TenantDTO, error) {
	enabledModules, err := enabledTenantModules(t.EnabledModules)
	if err != nil {
		return TenantDTO{}, apperr.ErrIdentityTenantConfigInvalid.WithCause(err)
	}
	return TenantDTO{
		ID:                   ids.ID(t.ID),
		Code:                 t.Code,
		Name:                 t.Name,
		Type:                 t.Type,
		Status:               t.Status,
		DeployMode:           t.DeployMode,
		ExpireAt:             t.ExpireAt,
		LogoRef:              t.LogoRef,
		DisplayName:          t.DisplayName,
		EnabledModules:       enabledModules,
		AuthMode:             t.AuthMode,
		EnableActivationCode: t.EnableActivationCode,
		CreatedAt:            timex.RFC3339OrEmpty(t.CreatedAt),
		UpdatedAt:            timex.RFC3339OrEmpty(t.UpdatedAt),
	}, nil
}

// ToAccountDTO 把账号领域快照转换为 HTTP 响应 DTO。
func ToAccountDTO(a Account, phonePlain string) AccountDTO {
	dto := AccountDTO{
		ID:             ids.ID(a.ID),
		TenantID:       ids.ID(a.TenantID),
		Name:           a.Name,
		No:             a.No,
		OrgID:          ids.ID(a.OrgID),
		EnrollmentYear: a.EnrollmentYear,
		BaseIdentity:   a.BaseIdentity,
		Roles:          a.Roles,
		Status:         a.Status,
		Title:          a.Title,
	}
	dto.CreatedAt = timex.RFC3339OrEmpty(a.CreatedAt)
	if phonePlain != "" {
		dto.PhoneMasked = privacy.MaskPhone(phonePlain)
	}
	return dto
}

// ToSessionDTO 把服务端会话快照转换为个人中心响应,不暴露 Refresh 哈希;currentSessionID 是发起本次请求的会话。
func ToSessionDTO(session AuthSession, currentSessionID int64) SessionDTO {
	return SessionDTO{
		ID:         ids.ID(session.ID),
		DeviceInfo: session.DeviceInfo,
		IP:         session.IP,
		Status:     session.Status,
		ExpireAt:   timex.RFC3339OrEmpty(session.ExpireAt),
		CreatedAt:  timex.RFC3339OrEmpty(session.CreatedAt),
		Current:    session.ID == currentSessionID,
	}
}

// ToPlatformSessionDTO 把平台管理员会话转换为个人中心响应,不暴露 Refresh 哈希;currentSessionID 是发起本次请求的会话。
func ToPlatformSessionDTO(session PlatformAuthSession, currentSessionID int64) SessionDTO {
	return SessionDTO{
		ID:         ids.ID(session.ID),
		DeviceInfo: session.DeviceInfo,
		IP:         session.IP,
		Status:     session.Status,
		ExpireAt:   timex.RFC3339OrEmpty(session.ExpireAt),
		CreatedAt:  timex.RFC3339OrEmpty(session.CreatedAt),
		Current:    session.ID == currentSessionID,
	}
}

// ToTenantApplicationDTO 将入驻申请领域模型转换为对外 DTO。
func ToTenantApplicationDTO(app TenantApplication) TenantApplicationDTO {
	reviewedAt := ""
	if app.ReviewedAt != nil {
		reviewedAt = timex.RFC3339OrEmpty(*app.ReviewedAt)
	}
	return TenantApplicationDTO{
		ApplicationID: ids.ID(app.ID),
		SchoolName:    app.SchoolName,
		SchoolType:    app.SchoolType,
		ContactName:   app.ContactName,
		ContactPhone:  app.ContactPhone,
		ContactEmail:  app.ContactEmail,
		Status:        app.Status,
		RejectReason:  app.RejectReason,
		ReviewedBy:    ids.ID(app.ReviewedBy),
		TenantID:      ids.ID(app.TenantID),
		SubmittedAt:   timex.RFC3339OrEmpty(app.SubmittedAt),
		ReviewedAt:    reviewedAt,
	}
}

// ToTenantApplicationDTOs 批量转换入驻申请并保持原有顺序。
func ToTenantApplicationDTOs(apps []TenantApplication) []TenantApplicationDTO {
	out := make([]TenantApplicationDTO, 0, len(apps))
	for _, app := range apps {
		out = append(out, ToTenantApplicationDTO(app))
	}
	return out
}

// ToContractAccount 把账号领域快照转换为跨模块最小账号摘要。
func ToContractAccount(a Account) contracts.AccountInfo {
	return contracts.AccountInfo{
		AccountID:    a.ID,
		TenantID:     a.TenantID,
		Name:         a.Name,
		No:           a.No,
		BaseIdentity: a.BaseIdentity,
		Roles:        contractRoleCodes(a.Roles),
		Status:       a.Status,
	}
}

func contractRoleCodes(roles []int16) []string {
	codes := make([]string, 0, len(roles))
	for _, role := range roles {
		codes = append(codes, contracts.RoleCode(role))
	}
	return codes
}

func accountRoleNumbers(baseIdentity int16, isSchoolAdmin bool) []int16 {
	if isSchoolAdmin {
		return []int16{contracts.RoleNumSchoolAdmin, contracts.RoleNumTeacher}
	}
	switch baseIdentity {
	case BaseIdentityStudent:
		return []int16{contracts.RoleNumStudent}
	case BaseIdentityTeacher:
		return []int16{contracts.RoleNumTeacher}
	default:
		return nil
	}
}

// ToSSOConfigDTO 把 SSO 配置转换为 HTTP DTO,返回前复用基础层递归脱敏凭据字段。
func ToSSOConfigDTO(cfg SSOConfig) (SSOConfigDTO, error) {
	data, err := jsonx.ObjectMapStrict(cfg.Config)
	if err != nil {
		return SSOConfigDTO{}, apperr.ErrIdentitySSOConfigInvalid.WithCause(err)
	}
	return SSOConfigDTO{
		TenantID:   ids.ID(cfg.TenantID),
		Type:       cfg.Type,
		Config:     secretmap.Mask(data),
		MatchField: cfg.MatchField,
		Enabled:    cfg.Enabled,
	}, nil
}

// ToDepartmentDTO 把院系领域快照转换为 HTTP DTO。
func ToDepartmentDTO(dep Department) DepartmentDTO {
	return DepartmentDTO{ID: ids.ID(dep.ID), TenantID: ids.ID(dep.TenantID), Name: dep.Name, Code: dep.Code}
}

// ToMajorDTO 把专业领域快照转换为 HTTP DTO。
func ToMajorDTO(major Major) MajorDTO {
	return MajorDTO{ID: ids.ID(major.ID), TenantID: ids.ID(major.TenantID), DepartmentID: ids.ID(major.DepartmentID), Name: major.Name}
}

// ToClassDTO 把班级领域快照转换为 HTTP DTO。
func ToClassDTO(class Class) ClassDTO {
	return ClassDTO{ID: ids.ID(class.ID), TenantID: ids.ID(class.TenantID), MajorID: ids.ID(class.MajorID), Name: class.Name, EnrollmentYear: class.EnrollmentYear, Status: class.Status}
}

// ToImportBatchDTO 把导入批次领域快照转换为稳定 HTTP DTO,避免响应暴露 Go 内部字段名。
func ToImportBatchDTO(batch ImportBatch) ImportBatchDTO {
	return ImportBatchDTO{
		ID:         ids.ID(batch.ID),
		TenantID:   ids.ID(batch.TenantID),
		OperatorID: ids.ID(batch.OperatorID),
		TargetType: batch.TargetType,
		FileName:   batch.FileName,
		Total:      batch.Total,
		Success:    batch.Success,
		Failed:     batch.Failed,
		CreatedAt:  timex.RFC3339OrEmpty(batch.CreatedAt),
	}
}
