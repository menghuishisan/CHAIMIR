// sim service_contract 文件实现 M4 对业务模块开放的会话、回放与检查点契约。
package sim

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/auth"
	"chaimir/pkg/apperr"
)

// ValidatePackage 供业务发布前检查锁定包版本，不产生执行资源。
func (s *Service) ValidatePackage(ctx context.Context, tenantID int64, packageCode, version string) error {
	if tenantID <= 0 {
		return apperr.ErrSimSessionInvalid
	}
	if err := s.identity.RequireTenantModules(ctx, tenantID, contracts.TenantModuleSim); err != nil {
		return err
	}
	return s.store.PlatformTx(ctx, func(ctx context.Context, tx TxStore) error {
		_, err := s.runnablePackage(ctx, tx, packageCode, version)
		return err
	})
}

// CreateBoundSession 仅登记数据库会话，不启动外部计算环境。
func (s *Service) CreateBoundSession(ctx context.Context, req contracts.SimCreateSessionRequest) (contracts.SimSessionInfo, error) {
	req.SourceRef = strings.TrimSpace(req.SourceRef)
	req.ScopeRef = strings.TrimSpace(req.ScopeRef)
	initParams := req.InitParams
	if initParams == nil {
		initParams = map[string]any{}
	}
	if err := validateCreateSession(req); err != nil {
		return contracts.SimSessionInfo{}, err
	}
	if !auth.ServiceSourceRefAuthorized(ctx, req.SourceRef) {
		return contracts.SimSessionInfo{}, apperr.ErrServiceUnauthorized
	}
	sharedAccountIDs, err := normalizeSessionSharedAccountIDs(req.OwnerAccountID, req.AuthorizedAccountIDs)
	if err != nil {
		return contracts.SimSessionInfo{}, err
	}
	var out contracts.SimSessionInfo
	if err := s.store.JoinTenantTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := s.requireSessionModules(ctx, req.TenantID, req.SourceRef); err != nil {
			return err
		}
		if err := s.validateSessionSharedAccounts(ctx, req.TenantID, sharedAccountIDs); err != nil {
			return err
		}
		pkg, err := s.runnablePackage(ctx, tx, req.PackageCode, req.Version)
		if err != nil {
			return err
		}
		// 隔离会话的并发闸门与建行必须处于同一事务,避免并发请求同时绕过配额。
		if pkg.Compute == ComputeIsolated {
			if err := tx.LockIsolatedSessionCreation(ctx, req.TenantID); err != nil {
				return apperr.ErrSimSessionQueryFailed.WithCause(err)
			}
			active, err := tx.CountActiveIsolatedSessions(ctx, req.TenantID)
			if err != nil {
				return apperr.ErrSimSessionQueryFailed.WithCause(err)
			}
			if active >= int64(s.maxIsolatedSessionsPerTenant) {
				return apperr.ErrSimBackendComputeUnavailable.WithCause(fmt.Errorf("租户 %d 隔离执行会话已达上限 %d", req.TenantID, s.maxIsolatedSessionsPerTenant))
			}
		}
		session, err := tx.CreateSession(ctx, Session{ID: s.ids.Generate(), TenantID: req.TenantID, PackageID: pkg.ID, SourceRef: req.SourceRef, ScopeRef: req.ScopeRef, OwnerAccountID: req.OwnerAccountID, SharedAccountIDs: sharedAccountIDs, Seed: req.Seed, InitParams: initParams, Compute: pkg.Compute})
		if err != nil {
			return apperr.ErrSimSessionInvalid.WithCause(err)
		}
		out, err = sessionToContract(session, pkg)
		if err != nil {
			return err
		}
		return s.writeSystemAudit(ctx, req.TenantID, "sim.session.create", "sim_session", session.ID, map[string]any{"source_ref": session.SourceRef, "owner_account_id": req.OwnerAccountID, "package": pkg.Code + ":" + pkg.Version})
	}); err != nil {
		return contracts.SimSessionInfo{}, err
	}
	return out, nil
}

// validateSessionSharedAccounts 确认共享账号真实存在且全部属于目标租户,弥补数组字段无法声明逐元素外键的限制。
func (s *Service) validateSessionSharedAccounts(ctx context.Context, tenantID int64, accountIDs []int64) error {
	if len(accountIDs) == 0 {
		return nil
	}
	accounts, err := s.identity.BatchGetAccounts(ctx, tenantID, accountIDs)
	if err != nil {
		return apperr.ErrSimSessionInvalid.WithCause(err)
	}
	want := make(map[int64]struct{}, len(accountIDs))
	for _, accountID := range accountIDs {
		want[accountID] = struct{}{}
	}
	for _, account := range accounts {
		if account.TenantID != tenantID {
			return apperr.ErrSimSessionInvalid
		}
		delete(want, account.AccountID)
	}
	if len(want) != 0 {
		return apperr.ErrSimSessionInvalid
	}
	return nil
}

// GetReplay 返回可复现的 seed、参数与操作序列。
func (s *Service) GetReplay(ctx context.Context, tenantID, sessionID int64) (contracts.SimReplayInfo, error) {
	session, actions, err := s.loadReplay(ctx, tenantID, sessionID)
	if err != nil {
		return contracts.SimReplayInfo{}, err
	}
	return replayToContract(session, actions), nil
}

// DestroySession 回收单个仿真会话,并强制来源标识与目标会话一致。
func (s *Service) DestroySession(ctx context.Context, req contracts.SimDestroySessionRequest) error {
	req.SourceRef = strings.TrimSpace(req.SourceRef)
	if req.TenantID <= 0 || req.SessionID <= 0 || !auth.ValidSourceRef(req.SourceRef) {
		return apperr.ErrSimSessionInvalid
	}
	if !auth.ServiceSourceRefAuthorized(ctx, req.SourceRef) {
		return apperr.ErrServiceUnauthorized
	}
	var archived Session
	if err := s.store.TenantTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		session, err := tx.GetSession(ctx, req.TenantID, req.SessionID)
		if err != nil {
			return lookupError(err, apperr.ErrSimSessionNotFound, apperr.ErrSimSessionQueryFailed)
		}
		if session.SourceRef != req.SourceRef {
			return apperr.ErrServiceUnauthorized
		}
		if session.Status == SessionArchived {
			archived = session
		} else if session.Status != SessionAvailable {
			return apperr.ErrSimSessionStateInvalid
		} else {
			archived, err = tx.ArchiveSession(ctx, req.TenantID, req.SessionID)
			if err != nil {
				return apperr.ErrSimSessionStateInvalid.WithCause(err)
			}
		}
		return s.writeSystemAudit(ctx, req.TenantID, "sim.session.archive", "sim_session", archived.ID, map[string]any{"source_ref": archived.SourceRef})
	}); err != nil {
		return err
	}
	return s.releaseBackendSessions(ctx, req.TenantID, []Session{archived})
}

// UpdateSessionAuthorizedAccounts 原子替换仿真会话共享账号,并精确关闭已撤销账号的在线流。
func (s *Service) UpdateSessionAuthorizedAccounts(ctx context.Context, req contracts.SimAuthorizedAccountsRequest) error {
	req.SourceRef = strings.TrimSpace(req.SourceRef)
	if req.TenantID <= 0 || req.SessionID <= 0 || !auth.ValidSourceRef(req.SourceRef) {
		return apperr.ErrSimSessionInvalid
	}
	if !auth.ServiceSourceRefAuthorized(ctx, req.SourceRef) {
		return apperr.ErrServiceUnauthorized
	}
	return s.store.AuthorizationTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockSessionActions(ctx, req.TenantID, req.SessionID); err != nil {
			return apperr.ErrSimSessionStateInvalid.WithCause(err)
		}
		session, err := tx.GetSession(ctx, req.TenantID, req.SessionID)
		if err != nil {
			return lookupError(err, apperr.ErrSimSessionNotFound, apperr.ErrSimSessionQueryFailed)
		}
		if session.SourceRef != req.SourceRef {
			return apperr.ErrServiceUnauthorized
		}
		if session.Status != SessionAvailable {
			return apperr.ErrSimSessionStateInvalid
		}
		accountIDs, err := normalizeSessionSharedAccountIDs(session.OwnerAccountID, req.AuthorizedAccountIDs)
		if err != nil {
			return err
		}
		if err := s.validateSessionSharedAccounts(ctx, req.TenantID, accountIDs); err != nil {
			return err
		}
		_, err = tx.UpdateSessionAuthorizedAccounts(ctx, req.TenantID, req.SessionID, req.SourceRef, accountIDs)
		if err != nil {
			return apperr.ErrSimSessionStateInvalid.WithCause(err)
		}
		return nil
	}, func(ctx context.Context) error {
		return s.publishSessionChanged(ctx, req.TenantID, req.SessionID)
	})
}

func (s *Service) RevokeSessionSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) error {
	if tenantID <= 0 || accountID <= 0 {
		return apperr.ErrSimSessionInvalid
	}
	for _, source := range sourceRefs {
		if source != strings.TrimSpace(source) || !auth.ValidSourceRef(source) {
			return apperr.ErrSimSessionInvalid
		}
		if !auth.ServiceSourceRefAuthorized(ctx, source) {
			return apperr.ErrServiceUnauthorized
		}
	}
	var changed []int64
	return s.store.AuthorizationTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		changed, err = tx.RevokeSessionSharedAccount(ctx, tenantID, accountID, sourceRefs)
		if err != nil {
			return apperr.ErrSimSessionStateInvalid.WithCause(err)
		}
		return nil
	}, func(ctx context.Context) error {
		var failures []error
		for _, sessionID := range changed {
			if err := s.publishSessionChanged(ctx, tenantID, sessionID); err != nil {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	})
}

// RecycleByScopeRef 按生命周期作用域归档仿真会话并释放后端计算资源。
func (s *Service) RecycleByScopeRef(ctx context.Context, req contracts.SimRecycleRequest) error {
	req.SourceRef = strings.TrimSpace(req.SourceRef)
	req.ScopeRef = strings.TrimSpace(req.ScopeRef)
	if req.TenantID <= 0 || !auth.ValidSourceRef(req.SourceRef) || !auth.ValidScopeRef(req.ScopeRef) {
		return apperr.ErrSimSessionInvalid
	}
	if !auth.ServiceSourceRefAuthorized(ctx, req.SourceRef) {
		return apperr.ErrServiceUnauthorized
	}
	var archived []Session
	if err := s.store.TenantTx(ctx, req.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		archived, err = tx.ArchiveSessionsByScopeRef(ctx, req.TenantID, req.ScopeRef, req.SourceRef)
		if err != nil {
			return apperr.ErrSimSessionStateInvalid.WithCause(err)
		}
		for _, session := range archived {
			if err := s.writeSystemAudit(ctx, req.TenantID, "sim.session.archive", "sim_session", session.ID, map[string]any{"source_ref": session.SourceRef, "reason": strings.TrimSpace(req.Reason)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return s.releaseBackendSessions(ctx, req.TenantID, archived)
}
