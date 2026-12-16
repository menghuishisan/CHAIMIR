package audit

import (
	"context"
	"slices"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/tenant"
)

const (
	// ActorRoleSystem 表示已通过服务签名的内部系统任务。
	ActorRoleSystem int16 = 5
)

// ResolveActor 从服务端身份上下文与账号摘要解析操作者 ID 和审计角色。
func ResolveActor(ctx context.Context, identity contracts.AccountReader) (int64, int16, error) {
	id, ok := tenant.FromContext(ctx)
	if !ok {
		return 0, 0, apperr.ErrUnauthorized
	}
	if id.IsSystem {
		return 0, ActorRoleSystem, nil
	}
	if id.IsPlatform {
		return id.AccountID, contracts.RoleNumPlatformAdmin, nil
	}
	if id.TenantID <= 0 || id.AccountID <= 0 || identity == nil {
		return 0, 0, apperr.ErrAuditActorResolveFailed
	}
	account, err := identity.GetAccount(ctx, id.TenantID, id.AccountID)
	if err != nil {
		return 0, 0, apperr.ErrAuditActorResolveFailed.WithCause(err)
	}
	if account.TenantID != id.TenantID || account.AccountID != id.AccountID {
		return 0, 0, apperr.ErrAuditActorResolveFailed
	}
	return id.AccountID, ActorRoleFromAccount(account), nil
}

// ActorRoleFromAccount 按统一优先级把账号摘要映射到审计角色。
func ActorRoleFromAccount(account contracts.AccountInfo) int16 {
	if slices.Contains(account.Roles, contracts.RoleSchoolAdmin) {
		return contracts.RoleNumSchoolAdmin
	}
	if slices.Contains(account.Roles, contracts.RoleTeacher) {
		return contracts.RoleNumTeacher
	}
	if account.BaseIdentity == 2 {
		return contracts.RoleNumTeacher
	}
	return contracts.RoleNumStudent
}
