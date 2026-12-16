// identity service_me 文件实现个人中心信息、改密、换绑手机号和会话查看业务编排。
package identity

import (
	"context"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/crypto"
)

// GetMe 读取当前登录账号信息,手机号只返回脱敏展示。
func (s *Service) GetMe(ctx context.Context) (MeResponse, error) {
	id, err := personalSessionIdentity(ctx)
	if err != nil {
		return MeResponse{}, err
	}
	if err := validatePersonalAccount(id); err != nil {
		return MeResponse{}, err
	}
	if id.IsPlatform {
		return s.getPlatformMe(ctx, id.AccountID)
	}
	var account Account
	var current Tenant
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		row, err := tx.GetAccount(ctx, id.AccountID)
		if err != nil {
			return err
		}
		account = row
		current, err = tx.GetTenantByID(ctx, id.TenantID)
		return err
	}); err != nil {
		if storeerr.IsMissing(err) {
			return MeResponse{}, apperr.ErrIdentitySessionInvalid.WithCause(err)
		}
		return MeResponse{}, apperr.ErrInternal.WithCause(err)
	}
	phone, err := s.decryptPhone(account.PhoneEnc)
	if err != nil {
		return MeResponse{}, apperr.ErrInternal.WithCause(err)
	}
	modules, err := enabledTenantModules(current.EnabledModules)
	if err != nil {
		return MeResponse{}, err
	}
	return MeResponse{Account: ToAccountDTO(account, phone), TenantName: current.Name, EnabledModules: modules}, nil
}

// ChangeMyPassword 校验旧密码后更新为新密码,保留当前会话并吊销其他设备会话。
func (s *Service) ChangeMyPassword(ctx context.Context, currentSessionID int64, req ChangePasswordRequest) error {
	id, err := personalSessionIdentity(ctx)
	if err != nil {
		return err
	}
	if currentSessionID <= 0 {
		return apperr.ErrIdentitySessionContextMissing
	}
	if err := validatePersonalAccount(id); err != nil {
		return err
	}
	if id.IsPlatform {
		return s.changePlatformPassword(ctx, id.AccountID, currentSessionID, req)
	}
	if err := ValidatePassword(req.NewPassword); err != nil {
		return err
	}
	passwordHash, err := crypto.HashPassword(req.NewPassword)
	if err != nil {
		return apperr.ErrInternal.WithCause(err)
	}
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockAccount(ctx, id.TenantID, id.AccountID); err != nil {
			return err
		}
		// 改密前必须读取服务端账号状态并校验旧密码,不能只依赖当前 access token。
		session, err := tx.GetAuthSessionByID(ctx, id.TenantID, currentSessionID)
		if err != nil {
			if storeerr.IsMissing(err) {
				return apperr.ErrIdentitySessionInvalid
			}
			return err
		}
		if session.AccountID != id.AccountID || session.TenantID != id.TenantID || session.Status != SessionStatusActive || !timex.Now().Before(session.ExpireAt) {
			return apperr.ErrIdentitySessionInvalid
		}
		row, err := tx.GetAccount(ctx, id.AccountID)
		if err != nil {
			return err
		}
		if err := EnsureAccountCanLogin(row, timex.Now()); err != nil {
			return err
		}
		ok, err := crypto.VerifyPassword(req.OldPassword, row.PasswordHash)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrIdentityInvalidCredentials
		}
		if err := tx.UpdateAccountPassword(ctx, id.AccountID, id.TenantID, passwordHash, false); err != nil {
			return err
		}
		// 密码变更后保留当前已校验会话,吊销其他设备降低凭据泄露面且不打断首登改密。
		if err := tx.RevokeOtherAccountSessions(ctx, id.TenantID, id.AccountID, currentSessionID); err != nil {
			return err
		}
		return s.auditSelfAccount(ctx, id, row, "account.password.change")
	}); err != nil {
		return apperr.AsAppError(err)
	}
	return nil
}

// ChangeMyPhone 校验新手机号短信验证码后换绑手机号密文和查询哈希。
func (s *Service) ChangeMyPhone(ctx context.Context, req ChangePhoneRequest) error {
	id, err := requireTenantSession(ctx)
	if err != nil {
		return err
	}
	if err := ValidatePhone(req.Phone); err != nil {
		return err
	}
	phone := strings.TrimSpace(req.Phone)
	phoneHash, codeHash, err := s.smsCredentialHashes(phone, req.Code)
	if err != nil {
		return err
	}
	phoneEnc, err := s.cipher.Encrypt([]byte(phone))
	if err != nil {
		return apperr.ErrInternal.WithCause(err)
	}
	var verificationErr error
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockAccount(ctx, id.TenantID, id.AccountID); err != nil {
			return err
		}
		if err := ensurePhoneAvailableInTx(ctx, tx, id, phoneHash); err != nil {
			return err
		}
		if err := s.verifySMSCodeInTx(ctx, tx, id.TenantID, phoneHash, SMSSceneChangePhone, codeHash); err != nil {
			if isSMSVerificationRejection(err) {
				verificationErr = err
				return nil
			}
			return err
		}
		row, err := tx.UpdateAccountPhone(ctx, id.TenantID, id.AccountID, phoneEnc, phoneHash)
		if err != nil {
			return err
		}
		return s.auditSelfAccount(ctx, id, row, "account.phone.change")
	}); err != nil {
		return apperr.AsAppError(err)
	}
	return verificationErr
}

// ListMySessions 读取当前账号的服务端 Refresh 会话,不返回任何令牌明文或哈希;
// currentSessionID 来自本次请求的访问令牌,据此标出「这台设备」。
func (s *Service) ListMySessions(ctx context.Context, currentSessionID int64) ([]SessionDTO, error) {
	id, err := personalSessionIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if err := validatePersonalAccount(id); err != nil {
		return nil, err
	}
	if id.IsPlatform {
		return s.listPlatformSessions(ctx, id.AccountID, currentSessionID)
	}
	var sessions []AuthSession
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		rows, err := tx.ListAuthSessionsByAccount(ctx, id.TenantID, id.AccountID)
		if err != nil {
			return err
		}
		sessions = rows
		return nil
	}); err != nil {
		return nil, apperr.ErrInternal.WithCause(err)
	}
	out := make([]SessionDTO, 0, len(sessions))
	for _, session := range sessions {
		out = append(out, ToSessionDTO(session, currentSessionID))
	}
	return out, nil
}

// getPlatformMe 返回平台管理员个人信息,平台账号不属于任何租户。
func (s *Service) getPlatformMe(ctx context.Context, accountID int64) (MeResponse, error) {
	var admin PlatformAdmin
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		row, err := tx.GetPlatformAdminByID(ctx, accountID)
		if err != nil {
			return err
		}
		admin = row
		return nil
	}); err != nil {
		if storeerr.IsMissing(err) {
			return MeResponse{}, apperr.ErrIdentitySessionInvalid.WithCause(err)
		}
		return MeResponse{}, apperr.ErrInternal.WithCause(err)
	}
	return MeResponse{Account: AccountDTO{ID: ids.ID(admin.ID), Name: admin.Name, Roles: []int16{contracts.RoleNumPlatformAdmin}, Status: admin.Status}, EnabledModules: []string{}}, nil
}

// changePlatformPassword 校验平台管理员旧密码并保留当前会话、吊销其他会话。
func (s *Service) changePlatformPassword(ctx context.Context, accountID, currentSessionID int64, req ChangePasswordRequest) error {
	if err := ValidatePassword(req.NewPassword); err != nil {
		return err
	}
	passwordHash, err := crypto.HashPassword(req.NewPassword)
	if err != nil {
		return apperr.ErrInternal.WithCause(err)
	}
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockPlatformAdmin(ctx, accountID); err != nil {
			return err
		}
		session, err := tx.GetPlatformAuthSessionByID(ctx, currentSessionID)
		if err != nil {
			if storeerr.IsMissing(err) {
				return apperr.ErrIdentitySessionInvalid
			}
			return err
		}
		if session.PlatformAdminID != accountID || session.Status != SessionStatusActive || !timex.Now().Before(session.ExpireAt) {
			return apperr.ErrIdentitySessionInvalid
		}
		row, err := tx.GetPlatformAdminByID(ctx, accountID)
		if err != nil {
			return err
		}
		if row.Status != TenantStatusActive {
			return apperr.ErrIdentityAccountDisabled
		}
		ok, err := crypto.VerifyPassword(req.OldPassword, row.PasswordHash)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrIdentityPlatformOldPasswordInvalid
		}
		if err := tx.UpdatePlatformAdminPassword(ctx, accountID, passwordHash); err != nil {
			return err
		}
		if err := tx.RevokeOtherPlatformSessions(ctx, accountID, currentSessionID); err != nil {
			return err
		}
		return s.auditPlatformOperation(ctx, row.ID, "platform_admin.password.change", "identity.platform_admin", row.ID, map[string]any{})
	}); err != nil {
		return apperr.AsAppError(err)
	}
	return nil
}

// listPlatformSessions 返回平台管理员服务端会话列表,不暴露 Refresh 哈希。
func (s *Service) listPlatformSessions(ctx context.Context, accountID, currentSessionID int64) ([]SessionDTO, error) {
	var sessions []PlatformAuthSession
	if err := s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		rows, err := tx.ListPlatformAuthSessionsByAdmin(ctx, accountID)
		if err != nil {
			return err
		}
		sessions = rows
		return nil
	}); err != nil {
		return nil, apperr.ErrInternal.WithCause(err)
	}
	out := make([]SessionDTO, 0, len(sessions))
	for _, session := range sessions {
		out = append(out, ToPlatformSessionDTO(session, currentSessionID))
	}
	return out, nil
}

// ensurePhoneAvailableInTx 确认新手机号未被同租户其他账号占用。
func ensurePhoneAvailableInTx(ctx context.Context, tx TxStore, id tenant.Identity, phoneHash []byte) error {
	account, err := tx.GetAccountByPhoneHash(ctx, id.TenantID, phoneHash)
	if storeerr.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if account.ID != id.AccountID {
		return apperr.ErrIdentityPhoneAlreadyUsed
	}
	return nil
}

func validatePersonalAccount(id tenant.Identity) error {
	if id.AccountID <= 0 || (!id.IsPlatform && id.TenantID <= 0) {
		return apperr.ErrForbidden
	}
	return nil
}

func personalSessionIdentity(ctx context.Context) (tenant.Identity, error) {
	id, ok := tenant.FromContext(ctx)
	if !ok {
		return tenant.Identity{}, apperr.ErrUnauthorized
	}
	return id, nil
}

// requireTenantSession 读取当前租户登录身份,拒绝平台身份进入租户个人中心。
func requireTenantSession(ctx context.Context) (tenant.Identity, error) {
	id, err := personalSessionIdentity(ctx)
	if err != nil {
		return tenant.Identity{}, err
	}
	if id.IsPlatform || id.TenantID <= 0 || id.AccountID <= 0 {
		return tenant.Identity{}, apperr.ErrForbidden
	}
	return id, nil
}

// auditSelfAccount 写入个人中心敏感操作审计,角色来自服务端账号快照。
func (s *Service) auditSelfAccount(ctx context.Context, id tenant.Identity, account Account, action string) error {
	entry, err := audit.BuildEntry(ctx, id.TenantID, id.AccountID, audit.ActorRoleFromAccount(ToContractAccount(account)), action, "identity.account", id.AccountID, map[string]any{})
	if err != nil {
		return err
	}
	return s.auditWriter.Write(ctx, entry)
}
