// identity service_session 文件实现 access token 对应服务端会话的即时有效性校验。
package identity

import (
	"context"
	"net/http"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/timex"
)

// ValidateAccessSession 校验 JWT 绑定的服务端会话仍有效,用于强制下线和单端登录即时生效。
func (s *Service) ValidateAccessSession(ctx context.Context, id auth.SessionIdentity) error {
	if id.IsPlatform {
		if !s.deploy.IsSaaS() {
			return apperr.ErrIdentitySessionInvalid
		}
		return s.validatePlatformAccessSession(ctx, id)
	}
	_, err := s.tenantAccessSession(ctx, id)
	return err
}

// ResolveRealtimeLogin binds a newly admitted connection to its exact credential row.
func (s *Service) ResolveRealtimeLogin(ctx context.Context, tenantID, accountID, sessionID int64) (int64, error) {
	session, err := s.tenantAccessSession(ctx, auth.SessionIdentity{TenantID: tenantID, AccountID: accountID, SessionID: sessionID})
	return session.LoginID, err
}

// ValidateRealtimeLogin accepts the current credential only if it belongs to this login.
func (s *Service) ValidateRealtimeLogin(ctx context.Context, tenantID, accountID, loginID int64) error {
	if loginID <= 0 {
		return apperr.ErrIdentitySessionInvalid
	}
	_, err := s.readTenantSession(ctx, auth.SessionIdentity{TenantID: tenantID, AccountID: accountID}, func(ctx context.Context, tx TxStore) (AuthSession, error) {
		return tx.GetActiveAuthSessionByLogin(ctx, tenantID, accountID, loginID)
	})
	return err
}

func (s *Service) tenantAccessSession(ctx context.Context, id auth.SessionIdentity) (AuthSession, error) {
	if id.SessionID <= 0 {
		return AuthSession{}, apperr.ErrIdentitySessionInvalid
	}
	return s.readTenantSession(ctx, id, func(ctx context.Context, tx TxStore) (AuthSession, error) {
		return tx.GetAuthSessionByID(ctx, id.TenantID, id.SessionID)
	})
}

func (s *Service) readTenantSession(ctx context.Context, id auth.SessionIdentity, load func(context.Context, TxStore) (AuthSession, error)) (AuthSession, error) {
	if id.TenantID <= 0 || id.AccountID <= 0 || !tenantAllowedForDeployment(id.TenantID, s.deploy) {
		return AuthSession{}, apperr.ErrIdentitySessionInvalid
	}
	var session AuthSession
	var account Account
	var tenant Tenant
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		row, err := load(ctx, tx)
		if err != nil {
			return err
		}
		accountRow, err := tx.GetAccount(ctx, id.AccountID)
		if err != nil {
			return err
		}
		tenantRow, err := tx.GetTenantByID(ctx, id.TenantID)
		if err != nil {
			return err
		}
		session = row
		account = accountRow
		tenant = tenantRow
		return nil
	}); err != nil {
		if storeerr.IsMissing(err) {
			return AuthSession{}, apperr.ErrIdentitySessionInvalid
		}
		return AuthSession{}, apperr.ErrInternal.WithCause(err)
	}
	now := timex.Now()
	if session.TenantID != id.TenantID || session.AccountID != id.AccountID || session.Status != SessionStatusActive || !now.Before(session.ExpireAt) {
		return AuthSession{}, apperr.ErrIdentitySessionInvalid
	}
	if err := EnsureTenantCanLogin(tenant, now); err != nil {
		return AuthSession{}, err
	}
	if err := EnsureAccountCanLogin(account, now); err != nil {
		return AuthSession{}, err
	}
	if account.MustChangePwd && !passwordChangeAllowed(id) {
		return AuthSession{}, apperr.ErrIdentityMustChangePassword
	}
	if err := requireTenantModules(tenant, id.RequiredModules...); err != nil {
		return AuthSession{}, err
	}
	return session, nil
}

// validatePlatformAccessSession 检查平台管理员会话的归属、状态和有效期。
func (s *Service) validatePlatformAccessSession(ctx context.Context, id auth.SessionIdentity) error {
	if id.AccountID <= 0 || id.SessionID <= 0 {
		return apperr.ErrIdentitySessionInvalid
	}
	var session PlatformAuthSession
	var admin PlatformAdmin
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		row, err := tx.GetPlatformAuthSessionByID(ctx, id.SessionID)
		if err != nil {
			return err
		}
		adminRow, err := tx.GetPlatformAdminByID(ctx, id.AccountID)
		if err != nil {
			return err
		}
		session = row
		admin = adminRow
		return nil
	}); err != nil {
		if storeerr.IsMissing(err) {
			return apperr.ErrIdentitySessionInvalid
		}
		return apperr.ErrInternal.WithCause(err)
	}
	if session.PlatformAdminID != id.AccountID {
		return apperr.ErrIdentitySessionInvalid
	}
	if admin.Status != TenantStatusActive {
		return apperr.ErrIdentitySessionInvalid
	}
	if session.Status != SessionStatusActive || !timex.Now().Before(session.ExpireAt) {
		return apperr.ErrIdentitySessionInvalid
	}
	return nil
}

// passwordChangeAllowed 只放行首登改密所需的最小 HTTP 入口,避免初始密码账号访问其它业务。
func passwordChangeAllowed(id auth.SessionIdentity) bool {
	switch {
	case id.Method == http.MethodPost && id.Path == "/api/v1/me/password":
		return true
	case id.Method == http.MethodPost && id.Path == "/api/v1/auth/logout":
		return true
	default:
		return false
	}
}
