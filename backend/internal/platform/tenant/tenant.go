// Package tenant 在上下文中保存经服务端验证的租户身份。
package tenant

import (
	"context"

	"chaimir/internal/contracts/apperr"
)

type ctxKey struct{}

// Identity 是经服务端鉴权后确立的租户身份上下文。
type Identity struct {
	TenantID   int64
	AccountID  int64
	IsPlatform bool
	IsSystem   bool
}

// WithContext 把已验证身份注入上下文,供下游基础设施读取。
func WithContext(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext 读取已注入的租户身份;缺失时返回 ok=false。
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}

// RequireAuthenticatedAccount 返回已验证且绑定账号的身份,允许平台和租户身份共用。
func RequireAuthenticatedAccount(ctx context.Context) (Identity, error) {
	id, ok := FromContext(ctx)
	if !ok || id.AccountID <= 0 {
		return Identity{}, apperr.ErrUnauthorized
	}
	return id, nil
}

// RequireTenantAccount 返回已验证的租户账号身份。
func RequireTenantAccount(ctx context.Context) (Identity, error) {
	id, ok := FromContext(ctx)
	if !ok || id.TenantID <= 0 || id.AccountID <= 0 {
		return Identity{}, apperr.ErrUnauthorized
	}
	return id, nil
}

// RequireTenantUser 返回非平台的租户账号身份。
func RequireTenantUser(ctx context.Context) (Identity, error) {
	id, err := RequireTenantAccount(ctx)
	if err != nil || id.IsPlatform {
		return Identity{}, apperr.ErrUnauthorized
	}
	return id, nil
}

// RequirePlatformAccount 返回已验证的平台管理员身份。
func RequirePlatformAccount(ctx context.Context) (Identity, error) {
	id, ok := FromContext(ctx)
	if !ok || !id.IsPlatform || id.AccountID <= 0 {
		return Identity{}, apperr.ErrUnauthorized
	}
	return id, nil
}

// RequireServiceTenant 返回已验证的内部服务租户边界。
func RequireServiceTenant(ctx context.Context) (int64, error) {
	id, ok := FromContext(ctx)
	if !ok || id.TenantID <= 0 || !id.IsSystem {
		return 0, apperr.ErrServiceUnauthorized
	}
	return id.TenantID, nil
}
