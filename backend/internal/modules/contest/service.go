package contest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/apperr"
	"chaimir/pkg/crypto"
	"chaimir/pkg/snowflake"
)

// Service 承载 contest 模块业务编排,依赖 repo 接口和跨模块 contracts。
type Service struct {
	cleanupTimeout      time.Duration
	store               Store
	ids                 snowflake.Generator
	cfg                 config.ContestConfig
	audit               audit.Writer
	roles               contracts.IdentityService
	content             contracts.ContentReadService
	contentImport       contracts.ContentImportService
	sandbox             contracts.SandboxService
	judge               contracts.JudgeService
	fingerprint         contracts.FingerprintService
	files               fileService
	draftStore          storage.DraftMaterialStore
	codeBucket          string
	initArchiveMaxBytes int64
	replayStore         replayObjectStore
	replayBucket        string
	bus                 eventbus.Bus
	wsHub               *ws.Hub
	cipher              *crypto.Cipher
}

// ServiceDeps 是 contest service 的装配依赖集合。
type ServiceDeps struct {
	CleanupTimeout      time.Duration
	Store               Store
	IDs                 snowflake.Generator
	Config              config.ContestConfig
	Audit               audit.Writer
	Roles               contracts.IdentityService
	Content             contracts.ContentReadService
	ContentImport       contracts.ContentImportService
	Sandbox             contracts.SandboxService
	Judge               contracts.JudgeService
	Fingerprint         contracts.FingerprintService
	FileService         fileService
	DraftStore          storage.DraftMaterialStore
	CodeBucket          string
	InitArchiveMaxBytes int64
	ReplayStore         replayObjectStore
	ReplayBucket        string
	Bus                 eventbus.Bus
	WSHub               *ws.Hub
	Cipher              *crypto.Cipher
}

// NewService 构造 contest 服务,不接收数据库连接,由装配层传入 Store。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.CleanupTimeout <= 0 {
		return nil, fmt.Errorf("上传清理超时必须大于 0")
	}
	if deps.Store == nil {
		return nil, fmt.Errorf("contest service 缺少 store")
	}
	if deps.IDs == nil {
		return nil, fmt.Errorf("contest service 缺少 ID 生成器")
	}
	if deps.Audit == nil {
		return nil, fmt.Errorf("contest service 缺少审计写入器")
	}
	if deps.Roles == nil {
		return nil, fmt.Errorf("contest service 缺少角色只读契约")
	}
	if deps.Content == nil {
		return nil, fmt.Errorf("contest service 缺少 content 读取契约")
	}
	if deps.ContentImport == nil {
		return nil, fmt.Errorf("contest service 缺少 content 导入契约")
	}
	if deps.Sandbox == nil {
		return nil, fmt.Errorf("contest service 缺少 sandbox 契约")
	}
	if deps.Judge == nil {
		return nil, fmt.Errorf("contest service 缺少 judge 契约")
	}
	if deps.Fingerprint == nil {
		return nil, fmt.Errorf("contest service 缺少 fingerprint 契约")
	}
	if deps.FileService == nil {
		return nil, fmt.Errorf("contest service 缺少统一文件服务")
	}
	if deps.DraftStore == nil || deps.CodeBucket == "" || deps.InitArchiveMaxBytes <= 0 {
		return nil, fmt.Errorf("contest service 缺少草稿材料存储配置")
	}
	if deps.ReplayStore == nil {
		return nil, fmt.Errorf("contest service 缺少共享回放对象存储")
	}
	if deps.ReplayBucket == "" {
		return nil, fmt.Errorf("contest service 缺少回放对象存储桶")
	}
	if deps.Bus == nil {
		return nil, fmt.Errorf("contest service 缺少事件总线")
	}
	if deps.WSHub == nil {
		return nil, fmt.Errorf("contest service 缺少 WebSocket Hub")
	}
	if deps.Cipher == nil {
		return nil, fmt.Errorf("contest service 缺少配置加密器")
	}
	if deps.Config.VulnSourceMaxResponseBytes <= 0 || deps.Config.VulnSourceTimeoutSeconds <= 0 || deps.Config.MatchmakerPollIntervalSeconds <= 0 || deps.Config.AutoArchivePollIntervalSeconds <= 0 || deps.Config.BattleSandboxReadyTimeoutSeconds <= 0 || deps.Config.BattleSandboxReadyPollIntervalMs <= 0 || deps.Config.MatchmakerBatchSize <= 0 || deps.Config.SubmitRateLimitSeconds <= 0 || deps.Config.FailedCooldownSeconds <= 0 || deps.Config.MatchmakerLeaseDurationMs <= 0 || deps.Config.AutoArchiveLeaseDurationMs <= 0 || deps.Config.MatchmakerMaxAttempts <= 0 || deps.Config.BattleELOInitialScore <= 0 || deps.Config.BattleELOKFactor <= 0 {
		return nil, fmt.Errorf("contest service 配置不完整")
	}
	return &Service{cleanupTimeout: deps.CleanupTimeout, store: deps.Store, ids: deps.IDs, cfg: deps.Config, audit: deps.Audit, roles: deps.Roles, content: deps.Content, contentImport: deps.ContentImport, sandbox: deps.Sandbox, judge: deps.Judge, fingerprint: deps.Fingerprint, files: deps.FileService, draftStore: deps.DraftStore, codeBucket: deps.CodeBucket, initArchiveMaxBytes: deps.InitArchiveMaxBytes, replayStore: deps.ReplayStore, replayBucket: deps.ReplayBucket, bus: deps.Bus, wsHub: deps.WSHub, cipher: deps.Cipher}, nil
}

// fileService 描述竞赛复用统一文件服务签发受控下载授权所需能力。
type fileService interface {
	IssueDownloadGrant(storage.IssueDownloadGrantRequest) (string, storage.DownloadGrant, error)
}

// replayObjectStore 描述 M8 写入回放归档所需的共享对象存储能力。
type replayObjectStore interface {
	Put(context.Context, string, string, io.Reader, int64, string) error
	Delete(context.Context, string, string) error
}

// resolvePublishedContestTenant 解析已发布竞赛的组织租户,供受控跨校入口使用。
// 解析结果只用于后续 M8 租户事务,不会改变当前请求身份或把组织租户写入用户会话。
func (s *Service) resolvePublishedContestTenant(ctx context.Context, contestID int64) (int64, error) {
	if contestID <= 0 {
		return 0, apperr.ErrContestNotFound
	}
	var organizerTenantID int64
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		organizerTenantID, err = tx.FindPublishedContestTenant(ctx, contestID)
		return err
	}); err != nil {
		return 0, err
	}
	if organizerTenantID <= 0 {
		return 0, apperr.ErrContestNotFound
	}
	return organizerTenantID, nil
}

// resolveContestTenantForProblemRead 解析题目摘要读取所需的组织租户。
// 已发布竞赛沿用跨校公开入口;草稿只允许同租户内的教师作者或学校管理员读取,
// 学生即使与组织租户相同也不能通过共享摘要接口观察草稿存在性。
func (s *Service) resolveContestTenantForProblemRead(ctx context.Context, id tenant.Identity, contestID int64) (int64, error) {
	organizerTenantID, err := s.resolvePublishedContestTenant(ctx, contestID)
	if err == nil {
		return organizerTenantID, nil
	}
	if !errors.Is(err, apperr.ErrContestNotFound) {
		return 0, err
	}
	teacher, err := s.roles.HasRole(ctx, id.AccountID, contracts.RoleTeacher)
	if err != nil {
		return 0, apperr.ErrForbidden.WithCause(err)
	}
	schoolAdmin, err := s.isSchoolAdmin(ctx, id.AccountID)
	if err != nil {
		return 0, err
	}
	if !teacher && !schoolAdmin {
		return 0, apperr.ErrContestNotFound
	}
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if _, err := s.loadContestForRead(ctx, tx, id.TenantID, id.AccountID, contestID); err != nil {
			if errors.Is(err, apperr.ErrForbidden) {
				return apperr.ErrContestNotFound
			}
			return err
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return id.TenantID, nil
}

// ensurePublishedContestReadAccess 允许本校读取，跨校须当前队员；未授权时隐藏赛事存在性。
func (s *Service) ensurePublishedContestReadAccess(ctx context.Context, tx TxStore, organizerTenantID, contestID int64, id tenant.Identity) error {
	if id.TenantID == organizerTenantID {
		return nil
	}
	if _, err := tx.GetTeamForAccount(ctx, organizerTenantID, contestID, id.TenantID, id.AccountID); err != nil {
		if db.IsNoRows(err) {
			return apperr.ErrContestNotFound
		}
		return err
	}
	return nil
}

// resolveTeamTenant 解析队伍所属组织租户,供队伍深链和锁定入口使用。
func (s *Service) resolveTeamTenant(ctx context.Context, teamID int64) (int64, error) {
	if teamID <= 0 {
		return 0, apperr.ErrContestTeamNotFound
	}
	var organizerTenantID int64
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		organizerTenantID, err = tx.FindTeamTenant(ctx, teamID)
		return err
	}); err != nil {
		return 0, err
	}
	if organizerTenantID <= 0 {
		return 0, apperr.ErrContestTeamNotFound
	}
	return organizerTenantID, nil
}

// resolveSubmissionTenant 解析提交所属组织租户,避免学生读取跨校提交时把当前租户当作存储租户。
func (s *Service) resolveSubmissionTenant(ctx context.Context, submissionID int64) (int64, error) {
	if submissionID <= 0 {
		return 0, apperr.ErrContestSubmissionNotFound
	}
	var organizerTenantID int64
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		organizerTenantID, err = tx.FindSolveSubmissionTenant(ctx, submissionID)
		return err
	}); err != nil {
		return 0, err
	}
	if organizerTenantID <= 0 {
		return 0, apperr.ErrContestSubmissionNotFound
	}
	return organizerTenantID, nil
}

// resolveBattleMatchTenant 解析对局所属组织租户,避免跨校成员把当前租户误当成回放存储租户。
func (s *Service) resolveBattleMatchTenant(ctx context.Context, matchID int64) (int64, error) {
	if matchID <= 0 {
		return 0, apperr.ErrContestBattleMatchNotFound
	}
	var organizerTenantID int64
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		organizerTenantID, err = tx.FindBattleMatchTenant(ctx, matchID)
		return err
	}); err != nil {
		return 0, err
	}
	if organizerTenantID <= 0 {
		return 0, apperr.ErrContestBattleMatchNotFound
	}
	return organizerTenantID, nil
}

// isSchoolAdmin 判断当前账号是否具备学校管理员权限,并显式保留角色服务错误链。
func (s *Service) isSchoolAdmin(ctx context.Context, accountID int64) (bool, error) {
	ok, err := s.roles.HasRole(ctx, accountID, contracts.RoleSchoolAdmin)
	if err != nil {
		return false, apperr.ErrForbidden.WithCause(err)
	}
	return ok, nil
}

// loadContestForManage 读取竞赛并校验教师或学校管理员管理权限。
func (s *Service) loadContestForManage(ctx context.Context, tx TxStore, tenantID, accountID, contestID int64) (Contest, error) {
	item, err := tx.GetContest(ctx, tenantID, contestID)
	if err != nil {
		return Contest{}, err
	}
	isSchoolAdmin, err := s.isSchoolAdmin(ctx, accountID)
	if err != nil {
		return Contest{}, err
	}
	if err := canManageContest(accountID, isSchoolAdmin, item); err != nil {
		return Contest{}, err
	}
	return item, nil
}

// lockContestForManage 锁定赛事后重验管理权限,保护编排和状态写入的共同边界。
func (s *Service) lockContestForManage(ctx context.Context, tx TxStore, tenantID, accountID, contestID int64) (Contest, error) {
	item, err := tx.GetContestForUpdate(ctx, tenantID, contestID)
	if err != nil {
		return Contest{}, err
	}
	isSchoolAdmin, err := s.isSchoolAdmin(ctx, accountID)
	if err != nil {
		return Contest{}, err
	}
	if err := canManageContest(accountID, isSchoolAdmin, item); err != nil {
		return Contest{}, err
	}
	return item, nil
}

// loadContestForRead 允许读取已发布竞赛，并把草稿严格限制为组织者或学校管理员。
func (s *Service) loadContestForRead(ctx context.Context, tx TxStore, tenantID, accountID, contestID int64) (Contest, error) {
	item, err := tx.GetContest(ctx, tenantID, contestID)
	if err != nil {
		return Contest{}, err
	}
	if item.Status != ContestStatusDraft {
		return item, nil
	}
	isSchoolAdmin, err := s.isSchoolAdmin(ctx, accountID)
	if err != nil {
		return Contest{}, err
	}
	if err := canManageContest(accountID, isSchoolAdmin, item); err != nil {
		return Contest{}, err
	}
	return item, nil
}
