// contest repo 文件定义 M8 持久化接口和事务边界,只操作竞赛模块自有表。
package contest

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"chaimir/internal/contracts"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/contest/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/storeerr"
	pkgcrypto "chaimir/pkg/crypto"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Store 定义 contest service 所需的事务入口。
type Store interface {
	// TenantTx 在注入 RLS 租户变量后访问 M8 租户表。
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	// JoinTenantTx 仅借用已存在的普通租户事务。
	JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	// PlatformTx 以显式平台标识维护共享源，允许 M1 复用同一普通应用事务。
	PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	// PrivilegedTx 在后台任务或绑定会话身份的受控查询中跨租户访问 M8 自有表。
	PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的数据访问能力,不暴露 sqlc 行类型。
type TxStore interface {
	CreateContest(context.Context, Contest) (Contest, error)
	GetContest(context.Context, int64, int64) (Contest, error)
	GetContestForUpdate(context.Context, int64, int64) (Contest, error)
	FindContestForSandboxSecurityRevoke(context.Context, int64, string, string) (Contest, error)
	PauseContestForSandboxSecurityRevoke(context.Context, int64, int64, time.Time, string) (Contest, error)
	RecordContestSafetyIncident(context.Context, ContestSafetyIncident) (bool, error)
	ListOpenContestSafetyIncidents(context.Context, int64, int64) ([]ContestSafetyIncident, error)
	ResolveOpenContestSafetyIncidents(context.Context, int64, int64, time.Time, int16, int64, float64, int64) error
	CreateContestSafetyNotification(context.Context, ContestSafetyNotification) error
	ListPendingContestSafetyNotifications(context.Context, int32, int32, time.Time) ([]ContestSafetyNotificationRef, error)
	LockPendingContestSafetyNotification(context.Context, int64, int64, int32, time.Time) ([]byte, error)
	CompleteContestSafetyNotificationAttempt(context.Context, int64, int64, bool, string, time.Time) error
	RetryFailedContestSafetyNotifications(context.Context, int64, int64, int32) (int64, error)
	ResumeContestAfterSafetyPause(context.Context, int64, int64, float64, time.Time) (Contest, error)
	FindPublishedContestTenant(context.Context, int64) (int64, error)
	FindTeamTenant(context.Context, int64) (int64, error)
	FindBattleMatchTenant(context.Context, int64) (int64, error)
	ListContests(context.Context, int64, int16, string, int, int) ([]Contest, int64, error)
	ListStudentContests(context.Context, int64, int64, int16, string, int, int) ([]Contest, int64, error)
	UpdateContest(context.Context, Contest) (Contest, error)
	SetContestStatus(context.Context, int64, int64, int16) (Contest, error)
	ListContestLifecycleTenantIDs(context.Context, time.Time) ([]int64, error)
	ListContestsDueToRun(context.Context, time.Time) ([]Contest, error)
	ListContestsDueToFreeze(context.Context, time.Time) ([]Contest, error)
	ListContestsDueToEnd(context.Context, time.Time) ([]Contest, error)
	UpsertContestProblem(context.Context, ContestProblem) (ContestProblem, error)
	GetContestProblem(context.Context, int64, int64, int32) (ContestProblem, error)
	ListContestProblems(context.Context, int64, int64) ([]ContestProblem, error)
	CreateTeam(context.Context, Team) (Team, error)
	GetTeam(context.Context, int64, int64) (Team, error)
	GetTeamByInviteCode(context.Context, int64, int64, string) (Team, error)
	GetTeamForAccount(context.Context, int64, int64, int64, int64) (Team, error)
	LockTeam(context.Context, int64, int64) (Team, error)
	LockContestTeams(context.Context, int64, int64) error
	AddTeamMember(context.Context, TeamMember) (TeamMember, error)
	ListTeamMembers(context.Context, int64, int64) ([]TeamMember, error)
	ListContestParticipantAccounts(context.Context, int64, int64) ([]ContestParticipant, error)
	GetContestAccessGrantForSubject(context.Context, int64, int64, int64, int64) (ContestAccessGrant, error)
	FindContestAccessGrantForSubject(context.Context, int64, int64, int64) (ContestAccessGrant, error)
	UpsertContestAccessGrant(context.Context, ContestAccessGrant) (ContestAccessGrant, error)
	RevokeContestAccessGrantsForSandbox(context.Context, int64, int64) error
	ListContestAccessGrantsForContest(context.Context, int64, int64) ([]ContestAccessGrant, error)
	CreateSolveSubmission(context.Context, SolveSubmission) (SolveSubmission, error)
	GetSolveSubmission(context.Context, int64, int64) (SolveSubmission, error)
	GetLatestSolveSubmission(context.Context, int64, int64, int32, int64) (SolveSubmission, error)
	FindSolveSubmissionTenant(context.Context, int64) (int64, error)
	GetSolveSubmissionByJudgeTask(context.Context, int64, string) (SolveSubmission, error)
	UpdateSolveSubmissionResult(context.Context, int64, int64, int16, bool, int32) (SolveSubmission, error)
	MarkSolveSubmissionPendingForRejudge(context.Context, int64, int64, string) (SolveSubmission, error)
	ListSolveSubmissionsToReconcile(context.Context, int, int64, time.Time) ([]SolveSubmission, error)
	RecentSolveCount(context.Context, int64, int64, int32, int64, int) (int64, error)
	ListRecentSolveTaskRefs(context.Context, int64, int64, int32, int64, int) ([]string, error)
	ListSolveSubmissionSourceRefs(context.Context, int64, int64, int32) ([]string, error)
	CountProblemSolvedTeams(context.Context, int64, int64, int32) (int64, error)
	GetBattleRating(context.Context, int64, int64, int64) (float64, error)
	SetBattleRating(context.Context, BattleRating) error
	MarkLeaderboardPending(context.Context, int64, int64) error
	ListPendingLeaderboardContests(context.Context, int, int64) ([]Contest, error)
	GetPendingLeaderboardContest(context.Context, int64, int64) (Contest, error)
	CompleteLeaderboardPush(context.Context, int64, int64) error
	ListLadder(context.Context, int64, int64, int, int) ([]LadderRank, int64, error)
	TeamNames(context.Context, int64, int64, []int64) (map[int64]string, error)
	NextBattleVersion(context.Context, int64, int64, int32, int64, int16) (int32, error)
	CreateBattleEntry(context.Context, BattleEntry) (BattleEntry, error)
	GetBattleEntry(context.Context, int64, int64) (BattleEntry, error)
	ListBattleEntriesForTeam(context.Context, int64, int64, int64, int, int) ([]BattleEntry, int64, error)
	ListActiveBattleOpponents(context.Context, int64, int64, int32, int64, int64, int16, int, float64) ([]BattleEntry, error)
	CreateBattleMatch(context.Context, BattleMatch) (BattleMatch, error)
	ListUnfinishedBattleMatchesForReplay(context.Context, int64, int64) ([]BattleMatch, error)
	SupersedeBattleMatchForReplay(context.Context, int64, int64) error
	CreateReplayedBattleMatch(context.Context, BattleMatch) (BattleMatch, error)
	ExhaustUnstartedBattleMatches(context.Context, int, int32, time.Time) ([]BattleMatch, error)
	ClaimPendingBattleMatches(context.Context, int, int32, time.Time, time.Time, string) ([]BattleMatch, error)
	ListBattleMatchesToReconcile(context.Context, int, int64, time.Time) ([]BattleMatch, error)
	ClaimBattleMatchFinalization(context.Context, int64, int64, string, time.Time) (bool, error)
	CompleteBattleMatchFinalization(context.Context, int64, int64, string) (bool, error)
	StartBattleMatch(context.Context, int64, int64, string, string, string) (BattleMatch, bool, error)
	ReleaseBattleMatchStartLease(context.Context, int64, int64, string) (bool, error)
	RenewBattleMatchStartLease(context.Context, int64, int64, string, time.Time) (bool, error)
	GetBattleMatch(context.Context, int64, int64) (BattleMatch, error)
	LockBattleMatchByJudgeTask(context.Context, int64, string) (BattleMatch, error)
	ListBattleMatchesForTeam(context.Context, int64, int64, int64, int16, int, int) ([]BattleMatch, int64, error)
	CountBattleMatchesByStatus(context.Context, int64, int64, int64) (pagex.FacetGroup, error)
	ListBattleReplayMatchesForTeam(context.Context, int64, int64, int64, int, int) ([]BattleReplayRow, error)
	CountBattleReplayPendingForTeam(context.Context, int64, int64, int64) (int64, error)
	CountBattleReplayCompletedForTeam(context.Context, int64, int64, int64) (int64, error)
	GetBattleReplayCheckpointForTeam(context.Context, int64, int64, int64, int, int) (BattleReplayCheckpoint, error)
	ListContestSandboxScopeRefsForArchive(context.Context, int64, int64) ([]string, error)
	FinishBattleMatch(context.Context, BattleMatch) (BattleMatch, error)
	FailBattleMatchStart(context.Context, int64, int64, string) (BattleMatch, bool, error)
	FailBattleMatchByJudgeTask(context.Context, int64, int64, string) (BattleMatch, error)
	UpsertLadderSnapshot(context.Context, LadderSnapshot) (LadderSnapshot, error)
	GetLadderSnapshot(context.Context, int64, int64, int16) (LadderSnapshot, error)
	CreateCheatRecord(context.Context, CheatRecord) (CheatRecord, error)
	ListCheatRecords(context.Context, int64, int64, int, int) ([]CheatRecord, int64, error)
	UpsertVulnSource(context.Context, VulnSource) (VulnSource, error)
	ListVulnSources(context.Context, int64) ([]VulnSource, error)
	GetVulnSource(context.Context, int64, int64) (VulnSource, error)
	LockVulnSource(context.Context, int64, int64) (VulnSource, error)
	MarkVulnSourceSynced(context.Context, int64, int64) (VulnSource, error)
	UpsertVulnProblem(context.Context, VulnProblem) (VulnProblem, error)
	CreateVulnProblem(context.Context, VulnProblem) (VulnProblem, error)
	UpdateVulnProblem(context.Context, VulnProblem) (VulnProblem, error)
	GetVulnProblem(context.Context, int64, int64) (VulnProblem, error)
	ListVulnProblems(context.Context, int64, int64, int16, int16, int, int) ([]VulnProblem, int64, error)
	CountVulnProblemsByStatus(context.Context, int64, int64) ([]vulnFacetRow, error)
	SetVulnProblemPrevalidate(context.Context, VulnProblem) (VulnProblem, error)
	FinalizeVulnProblem(context.Context, int64, int64, string, string, time.Time) (VulnProblem, error)
	ListStudentContestRecords(context.Context, int64, int64) ([]StudentContestRecord, error)
	Stats(context.Context, int64) (ContestStatsSnapshot, error)
	ClaimManualArchiveContest(context.Context, int64, int64, time.Time, time.Time, string) (ContestArchiveClaim, error)
	ClaimAutoArchiveContests(context.Context, int, time.Time, time.Time, string) ([]ContestArchiveClaim, error)
	CompleteAutoArchiveContest(context.Context, int64, int64, string) (int64, error)
	RenewContestArchiveLease(context.Context, int64, int64, string, time.Time) (bool, error)
}

// BattleReplayRow 是回放时间窗查询的内部行,包含服务端计算所需的队伍视角。
type BattleReplayRow struct {
	Match        BattleMatch
	SequenceNo   int64
	MySide       string
	EntryID      int64
	EntryRole    int16
	EntryVersion int32
	EntryAt      time.Time
}

// BattleReplayCheckpoint 是窗口之前的服务端聚合状态。
type BattleReplayCheckpoint struct {
	Wins        int32
	Losses      int32
	Draws       int32
	RatingDelta float64
	Rating      float64
}

type store struct {
	database     *db.DB
	compositions contracts.SandboxCompositionReadService
	references   contracts.ContentReferenceReadService
}
type txStore struct {
	q            *sqlcgen.Queries
	compositions contracts.SandboxCompositionReadService
	references   contracts.ContentReferenceReadService
}

// NewStore 创建 contest 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB, compositions contracts.SandboxCompositionReadService, references contracts.ContentReferenceReadService) Store {
	return &store{database: database, compositions: compositions, references: references}
}

func (s *store) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
	if err == nil && !joined {
		return fmt.Errorf("对局绑定缺少同租户事务")
	}
	return err
}

// TenantTx 在当前租户事务中执行 M8 自有表读写。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("contest store 未初始化")
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
}

// PlatformTx 只设置共享源所需的平台 RLS 标识，不授予跨校维护权限。
func (s *store) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("contest store 未初始化")
	}
	return s.database.WithPlatformTx(ctx, "contest", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
}

// PrivilegedTx 在 contest 模块自有表内执行受控后台扫描事务。
func (s *store) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("contest store 未初始化")
	}
	return s.database.WithPrivilegedModuleTx(ctx, "contest", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
}

// CreateContest 创建竞赛草稿。
func (tx *txStore) CreateContest(ctx context.Context, item Contest) (Contest, error) {
	row, err := tx.q.CreateContest(ctx, sqlcgen.CreateContestParams{ID: item.ID, TenantID: item.TenantID, OrganizerID: item.OrganizerID, Name: item.Name, Mode: item.Mode, MatchMode: pgtypex.Int2(item.MatchMode), TeamMode: item.TeamMode, SignupStart: pgtypex.Timestamptz(item.SignupStart), SignupEnd: pgtypex.Timestamptz(item.SignupEnd), StartAt: pgtypex.Timestamptz(item.StartAt), EndAt: pgtypex.Timestamptz(item.EndAt), FreezeMinutes: item.FreezeMinutes})
	if err != nil {
		return Contest{}, apperr.ErrContestInvalid.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// GetContest 读取竞赛定义。
func (tx *txStore) GetContest(ctx context.Context, tenantID, id int64) (Contest, error) {
	row, err := tx.q.GetContest(ctx, sqlcgen.GetContestParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Contest{}, apperr.ErrContestNotFound.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// GetContestForUpdate 锁定赛事父行,供编排保存和生命周期变更在同一事务内重验当前状态。
func (tx *txStore) GetContestForUpdate(ctx context.Context, tenantID, id int64) (Contest, error) {
	row, err := tx.q.GetContestForUpdate(ctx, sqlcgen.GetContestForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Contest{}, apperr.ErrContestNotFound.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// FindContestForSandboxSecurityRevoke 按 M2 来源定位并锁定仍未归档的赛事。
func (tx *txStore) FindContestForSandboxSecurityRevoke(ctx context.Context, tenantID int64, sourceRef, scopeRef string) (Contest, error) {
	row, err := tx.q.FindContestForSandboxSecurityRevoke(ctx, sqlcgen.FindContestForSandboxSecurityRevokeParams{TenantID: tenantID, SourceRef: sourceRef, ScopeRef: scopeRef, SubmissionIds: contestSourceIDs("submission", sourceRef, scopeRef), BattleIds: contestSourceIDs("battle", sourceRef, scopeRef)})
	if err != nil {
		return Contest{}, err
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// PauseContestForSandboxSecurityRevoke 只允许第一次安全撤销写入暂停事实。
func (tx *txStore) PauseContestForSandboxSecurityRevoke(ctx context.Context, tenantID, contestID int64, pausedAt time.Time, eventID string) (Contest, error) {
	row, err := tx.q.PauseContestForSandboxSecurityRevoke(ctx, sqlcgen.PauseContestForSandboxSecurityRevokeParams{TenantID: tenantID, ContestID: contestID, PausedAt: pgtypex.RequiredTimestamptz(pausedAt), EventID: eventID})
	if err != nil {
		return Contest{}, apperr.ErrContestStateInvalid.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

func (tx *txStore) RecordContestSafetyIncident(ctx context.Context, item ContestSafetyIncident) (bool, error) {
	rows, err := tx.q.RecordContestSafetyIncident(ctx, sqlcgen.RecordContestSafetyIncidentParams{TenantID: item.TenantID, EventID: item.EventID, ContestID: item.ContestID, SandboxID: item.SandboxID, SourceRef: item.SourceRef, ScopeRef: item.ScopeRef, OccurredAt: pgtypex.RequiredTimestamptz(item.OccurredAt)})
	return rows == 1, err
}

func (tx *txStore) ListOpenContestSafetyIncidents(ctx context.Context, tenantID, contestID int64) ([]ContestSafetyIncident, error) {
	rows, err := tx.q.ListOpenContestSafetyIncidents(ctx, sqlcgen.ListOpenContestSafetyIncidentsParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, err
	}
	items := make([]ContestSafetyIncident, 0, len(rows))
	for _, row := range rows {
		items = append(items, ContestSafetyIncident{TenantID: row.TenantID, EventID: row.EventID, ContestID: row.ContestID, SandboxID: row.SandboxID, SourceRef: row.SourceRef, ScopeRef: row.ScopeRef, OccurredAt: pgtypex.FromTimestamptz(row.OccurredAt)})
	}
	return items, nil
}

func (tx *txStore) ResolveOpenContestSafetyIncidents(ctx context.Context, tenantID, contestID int64, resolvedAt time.Time, resolution int16, resolvedBy int64, pausedSeconds float64, expected int64) error {
	pausedSecondsValue, err := pgtypex.NumericScale(pausedSeconds, 9)
	if err != nil {
		return err
	}
	rows, err := tx.q.ResolveOpenContestSafetyIncidents(ctx, sqlcgen.ResolveOpenContestSafetyIncidentsParams{TenantID: tenantID, ContestID: contestID, ResolvedAt: pgtypex.RequiredTimestamptz(resolvedAt), Resolution: resolution, ResolvedBy: resolvedBy, PausedSeconds: pausedSecondsValue})
	if err != nil {
		return err
	}
	if rows != expected {
		return apperr.ErrContestStateInvalid
	}
	return nil
}

// CreateContestSafetyNotification freezes the M10 request in the safety transition transaction.
func (tx *txStore) CreateContestSafetyNotification(ctx context.Context, item ContestSafetyNotification) error {
	payload, err := json.Marshal(item.Payload)
	if err != nil {
		return apperr.ErrContestNotifyFailed.WithCause(err)
	}
	return tx.q.CreateContestSafetyNotification(ctx, sqlcgen.CreateContestSafetyNotificationParams{TenantID: item.TenantID, ContestID: item.ContestID, EventID: item.EventID, NoticeKind: item.NoticeKind, RecipientTenantID: item.RecipientTenantID, Audience: item.Audience, Payload: payload})
}

// ListPendingContestSafetyNotifications discovers each audience's oldest unpublished request across tenants.
func (tx *txStore) ListPendingContestSafetyNotifications(ctx context.Context, limit, maxAttempts int32, now time.Time) ([]ContestSafetyNotificationRef, error) {
	rows, err := tx.q.ListPendingContestSafetyNotifications(ctx, sqlcgen.ListPendingContestSafetyNotificationsParams{PageLimit: limit, MaxAttempts: maxAttempts, NowAt: pgtypex.RequiredTimestamptz(now)})
	if err != nil {
		return nil, err
	}
	items := make([]ContestSafetyNotificationRef, 0, len(rows))
	for _, row := range rows {
		items = append(items, ContestSafetyNotificationRef{ID: row.ID, TenantID: row.TenantID})
	}
	return items, nil
}

// LockPendingContestSafetyNotification owns delivery until the tenant transaction commits.
func (tx *txStore) LockPendingContestSafetyNotification(ctx context.Context, tenantID, id int64, maxAttempts int32, now time.Time) ([]byte, error) {
	row, err := tx.q.LockPendingContestSafetyNotification(ctx, sqlcgen.LockPendingContestSafetyNotificationParams{TenantID: tenantID, ID: id, MaxAttempts: maxAttempts, NowAt: pgtypex.RequiredTimestamptz(now)})
	return row.Payload, err
}

// CompleteContestSafetyNotificationAttempt persists either the broker ACK or a bounded retry.
func (tx *txStore) CompleteContestSafetyNotificationAttempt(ctx context.Context, tenantID, id int64, published bool, reason string, nextAt time.Time) error {
	count, err := tx.q.CompleteContestSafetyNotificationAttempt(ctx, sqlcgen.CompleteContestSafetyNotificationAttemptParams{TenantID: tenantID, ID: id, Published: published, LastError: reason, NextAttemptAt: pgtypex.RequiredTimestamptz(nextAt)})
	if err != nil {
		return err
	}
	if count != 1 {
		return apperr.ErrContestNotifyFailed
	}
	return nil
}

// RetryFailedContestSafetyNotifications preserves payloads and resets only exhausted deliveries.
func (tx *txStore) RetryFailedContestSafetyNotifications(ctx context.Context, tenantID, contestID int64, maxAttempts int32) (int64, error) {
	return tx.q.RetryFailedContestSafetyNotifications(ctx, sqlcgen.RetryFailedContestSafetyNotificationsParams{TenantID: tenantID, ContestID: contestID, MaxAttempts: maxAttempts})
}

// ResumeContestAfterSafetyPause 按本次判定时刻及选定补时统一恢复赛态。
func (tx *txStore) ResumeContestAfterSafetyPause(ctx context.Context, tenantID, contestID int64, compensatedSeconds float64, resumedAt time.Time) (Contest, error) {
	row, err := tx.q.ResumeContestAfterSafetyPause(ctx, sqlcgen.ResumeContestAfterSafetyPauseParams{TenantID: tenantID, ContestID: contestID, CompensatedSeconds: compensatedSeconds, ResumedAt: pgtypex.RequiredTimestamptz(resumedAt)})
	if err != nil {
		return Contest{}, apperr.ErrContestStateInvalid.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// FindPublishedContestTenant 在受控特权事务中解析公开竞赛所属租户,不暴露跨租户读写能力。
func (tx *txStore) FindPublishedContestTenant(ctx context.Context, contestID int64) (int64, error) {
	row, err := tx.q.FindPublishedContestTenant(ctx, contestID)
	if err != nil {
		return 0, apperr.ErrContestNotFound.WithCause(err)
	}
	return row, nil
}

// FindTeamTenant 在受控特权事务中解析队伍所属租户。
func (tx *txStore) FindTeamTenant(ctx context.Context, teamID int64) (int64, error) {
	row, err := tx.q.FindTeamTenant(ctx, teamID)
	if err != nil {
		return 0, apperr.ErrContestTeamNotFound.WithCause(err)
	}
	return row, nil
}

// FindBattleMatchTenant 在受控特权事务中解析对局所属组织租户。
func (tx *txStore) FindBattleMatchTenant(ctx context.Context, matchID int64) (int64, error) {
	row, err := tx.q.FindBattleMatchTenant(ctx, matchID)
	if err != nil {
		return 0, apperr.ErrContestBattleMatchNotFound.WithCause(err)
	}
	return row, nil
}

// ListContests 查询竞赛列表。
func (tx *txStore) ListContests(ctx context.Context, tenantID int64, status int16, keyword string, page, size int) ([]Contest, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListContests(ctx, sqlcgen.ListContestsParams{TenantID: tenantID, Status: status, Keyword: keyword, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, apperr.ErrContestInvalid.WithCause(err)
	}
	total, err := tx.q.CountContests(ctx, sqlcgen.CountContestsParams{TenantID: tenantID, Status: status, Keyword: keyword})
	if err != nil {
		return nil, 0, apperr.ErrContestInvalid.WithCause(err)
	}
	return contestsFromRows(rows, func(row sqlcgen.ListContestsRow) sqlcgen.GetContestRow {
		return sqlcgen.GetContestRow(row)
	}), total, nil
}

// ListStudentContests 按会话学校和账号查询本校及本人已入队的跨校正式赛事。
func (tx *txStore) ListStudentContests(ctx context.Context, tenantID, accountID int64, status int16, keyword string, page, size int) ([]Contest, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListStudentContests(ctx, sqlcgen.ListStudentContestsParams{TenantID: tenantID, AccountID: accountID, Status: status, Keyword: keyword, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := tx.q.CountStudentContests(ctx, sqlcgen.CountStudentContestsParams{TenantID: tenantID, AccountID: accountID, Status: status, Keyword: keyword})
	if err != nil {
		return nil, 0, err
	}
	return contestsFromRows(rows, func(row sqlcgen.ListStudentContestsRow) sqlcgen.GetContestRow { return sqlcgen.GetContestRow(row) }), total, nil
}

// UpdateContest 更新草稿竞赛。
func (tx *txStore) UpdateContest(ctx context.Context, item Contest) (Contest, error) {
	row, err := tx.q.UpdateContest(ctx, sqlcgen.UpdateContestParams{TenantID: item.TenantID, ID: item.ID, Name: item.Name, Mode: item.Mode, MatchMode: pgtypex.Int2(item.MatchMode), TeamMode: item.TeamMode, SignupStart: pgtypex.Timestamptz(item.SignupStart), SignupEnd: pgtypex.Timestamptz(item.SignupEnd), StartAt: pgtypex.Timestamptz(item.StartAt), EndAt: pgtypex.Timestamptz(item.EndAt), FreezeMinutes: item.FreezeMinutes})
	if err != nil {
		return Contest{}, apperr.ErrContestStateInvalid.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// SetContestStatus 更新竞赛生命周期状态。
func (tx *txStore) SetContestStatus(ctx context.Context, tenantID, id int64, status int16) (Contest, error) {
	row, err := tx.q.SetContestStatus(ctx, sqlcgen.SetContestStatusParams{TenantID: tenantID, ID: id, Status: status})
	if err != nil {
		return Contest{}, apperr.ErrContestStateInvalid.WithCause(err)
	}
	return contestFromRow(sqlcgen.GetContestRow(row)), nil
}

// ListContestLifecycleTenantIDs 只读定位待推进学校，不在维护事务中修改状态。
func (tx *txStore) ListContestLifecycleTenantIDs(ctx context.Context, now time.Time) ([]int64, error) {
	return tx.q.ListContestLifecycleTenantIDs(ctx, pgtypex.Timestamptz(now))
}

// ListContestsDueToRun 查询已经到开始时间且仍在结束时间前的报名中赛事。
func (tx *txStore) ListContestsDueToRun(ctx context.Context, now time.Time) ([]Contest, error) {
	rows, err := tx.q.ListContestsDueToRun(ctx, pgtypex.Timestamptz(now))
	if err != nil {
		return nil, err
	}
	return contestsFromRows(rows, func(row sqlcgen.ListContestsDueToRunRow) sqlcgen.GetContestRow { return sqlcgen.GetContestRow(row) }), nil
}

// ListContestsDueToFreeze 查询进入封榜窗口但尚未封榜的赛事。
func (tx *txStore) ListContestsDueToFreeze(ctx context.Context, now time.Time) ([]Contest, error) {
	rows, err := tx.q.ListContestsDueToFreeze(ctx, pgtypex.Timestamptz(now))
	if err != nil {
		return nil, err
	}
	return contestsFromRows(rows, func(row sqlcgen.ListContestsDueToFreezeRow) sqlcgen.GetContestRow { return sqlcgen.GetContestRow(row) }), nil
}

// ListContestsDueToEnd 查询已经到结束时间且尚未结束的赛事。
func (tx *txStore) ListContestsDueToEnd(ctx context.Context, now time.Time) ([]Contest, error) {
	rows, err := tx.q.ListContestsDueToEnd(ctx, pgtypex.Timestamptz(now))
	if err != nil {
		return nil, err
	}
	return contestsFromRows(rows, func(row sqlcgen.ListContestsDueToEndRow) sqlcgen.GetContestRow { return sqlcgen.GetContestRow(row) }), nil
}

// contestsFromRows 转换赛事列表和生命周期扫描结果。
func contestsFromRows[T any](rows []T, normalize func(T) sqlcgen.GetContestRow) []Contest {
	items := make([]Contest, 0, len(rows))
	for _, row := range rows {
		items = append(items, contestFromRow(normalize(row)))
	}
	return items
}

// UpsertContestProblem 新增或更新赛题配置。
func (tx *txStore) UpsertContestProblem(ctx context.Context, item ContestProblem) (ContestProblem, error) {
	ref := contracts.ContentItemRef{ItemCode: item.ItemCode, ItemVersion: item.ItemVersion}
	ids, err := tx.references.ResolveContentReferences(ctx, item.TenantID, []contracts.ContentItemRef{ref})
	if err != nil {
		return ContestProblem{}, err
	}
	var minimum, decay pgtype.Int4
	if item.DynamicScore != nil {
		minimum = pgtype.Int4{Int32: item.DynamicScore.MinScore, Valid: true}
		decay = pgtype.Int4{Int32: item.DynamicScore.DecayPerSolve, Valid: true}
	}
	row, err := tx.q.UpsertContestProblem(ctx, sqlcgen.UpsertContestProblemParams{TenantID: item.TenantID, ContestID: item.ContestID, ItemID: ids[ref], Score: item.Score, MinScore: minimum, DecayPerSolve: decay, BattleRule: pgtypex.Int2(item.BattleRule), Seq: item.Seq, CompositionDigest: pgtypex.Text(item.CompositionDigest)})
	if err != nil {
		return ContestProblem{}, apperr.ErrContestProblemInvalid.WithCause(err)
	}
	return tx.loadProblem(ctx, row)
}

// GetContestProblem 读取单道赛题配置。
func (tx *txStore) GetContestProblem(ctx context.Context, tenantID, contestID int64, problemSeq int32) (ContestProblem, error) {
	row, err := tx.q.GetContestProblem(ctx, sqlcgen.GetContestProblemParams{TenantID: tenantID, ContestID: contestID, Seq: problemSeq})
	if err != nil {
		return ContestProblem{}, apperr.ErrContestProblemInvalid.WithCause(err)
	}
	return tx.loadProblem(ctx, row)
}

// ListContestProblems 查询竞赛题目配置。
func (tx *txStore) ListContestProblems(ctx context.Context, tenantID, contestID int64) ([]ContestProblem, error) {
	rows, err := tx.q.ListContestProblems(ctx, sqlcgen.ListContestProblemsParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, apperr.ErrContestProblemInvalid.WithCause(err)
	}
	return tx.loadProblems(ctx, rows)
}

// CreateTeam 创建参赛队伍。
func (tx *txStore) CreateTeam(ctx context.Context, item Team) (Team, error) {
	row, err := tx.q.CreateTeam(ctx, sqlcgen.CreateTeamParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, Name: item.Name, InviteCode: pgtypex.Text(item.InviteCode)})
	if err != nil {
		return Team{}, apperr.ErrContestTeamInvalid.WithCause(err)
	}
	return teamFromRows(row, nil), nil
}

// GetTeam 读取队伍和成员。
func (tx *txStore) GetTeam(ctx context.Context, tenantID, id int64) (Team, error) {
	row, err := tx.q.GetTeam(ctx, sqlcgen.GetTeamParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Team{}, apperr.ErrContestTeamNotFound.WithCause(err)
	}
	members, err := tx.q.ListTeamMembers(ctx, sqlcgen.ListTeamMembersParams{TenantID: tenantID, TeamID: id})
	if err != nil {
		return Team{}, apperr.ErrContestTeamInvalid.WithCause(err)
	}
	return teamFromRows(row, members), nil
}

// GetTeamByInviteCode 在指定赛事内按邀请码读取队伍。
func (tx *txStore) GetTeamByInviteCode(ctx context.Context, tenantID, contestID int64, inviteCode string) (Team, error) {
	row, err := tx.q.GetTeamByInviteCode(ctx, sqlcgen.GetTeamByInviteCodeParams{TenantID: tenantID, ContestID: contestID, InviteCode: pgtypex.Text(inviteCode)})
	if err != nil {
		return Team{}, apperr.ErrContestTeamNotFound.WithCause(err)
	}
	return teamFromRows(row, nil), nil
}

// GetTeamForAccount 读取账号在某竞赛中的队伍。
func (tx *txStore) GetTeamForAccount(ctx context.Context, tenantID, contestID, memberTenantID, accountID int64) (Team, error) {
	row, err := tx.q.GetTeamForAccount(ctx, sqlcgen.GetTeamForAccountParams{TenantID: tenantID, ContestID: contestID, MemberTenantID: memberTenantID, AccountID: accountID})
	if err != nil {
		return Team{}, err
	}
	return teamFromRows(row, nil), nil
}

// LockTeam 锁定参赛名单。
func (tx *txStore) LockTeam(ctx context.Context, tenantID, id int64) (Team, error) {
	row, err := tx.q.LockTeam(ctx, sqlcgen.LockTeamParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Team{}, apperr.ErrContestTeamInvalid.WithCause(err)
	}
	return teamFromRows(row, nil), nil
}

// LockContestTeams 锁定竞赛全部组建中的队伍。
func (tx *txStore) LockContestTeams(ctx context.Context, tenantID, contestID int64) error {
	if err := tx.q.LockContestTeams(ctx, sqlcgen.LockContestTeamsParams{TenantID: tenantID, ContestID: contestID}); err != nil {
		return apperr.ErrContestTeamInvalid.WithCause(err)
	}
	return nil
}

// AddTeamMember 新增或提升队伍成员。
func (tx *txStore) AddTeamMember(ctx context.Context, item TeamMember) (TeamMember, error) {
	row, err := tx.q.AddTeamMember(ctx, sqlcgen.AddTeamMemberParams{TenantID: item.TenantID, TeamID: item.TeamID, AccountID: item.AccountID, MemberTenantID: item.MemberTenantID, IsLeader: item.IsLeader})
	if err != nil {
		return TeamMember{}, apperr.ErrContestTeamInvalid.WithCause(err)
	}
	return teamMemberFromRow(row), nil
}

// ListTeamMembers 查询队伍成员。
func (tx *txStore) ListTeamMembers(ctx context.Context, tenantID, teamID int64) ([]TeamMember, error) {
	rows, err := tx.q.ListTeamMembers(ctx, sqlcgen.ListTeamMembersParams{TenantID: tenantID, TeamID: teamID})
	if err != nil {
		return nil, apperr.ErrContestTeamInvalid.WithCause(err)
	}
	out := make([]TeamMember, 0, len(rows))
	for _, row := range rows {
		out = append(out, teamMemberFromRow(row))
	}
	return out, nil
}

func (tx *txStore) ListContestParticipantAccounts(ctx context.Context, tenantID, contestID int64) ([]ContestParticipant, error) {
	rows, err := tx.q.ListContestParticipantAccounts(ctx, sqlcgen.ListContestParticipantAccountsParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, apperr.ErrContestTeamInvalid.WithCause(err)
	}
	items := make([]ContestParticipant, 0, len(rows))
	for _, row := range rows {
		items = append(items, ContestParticipant{TenantID: row.MemberTenantID, AccountID: row.AccountID})
	}
	return items, nil
}

// GetContestAccessGrantForSubject 按沙箱与受权主体读取跨校授权。
func (tx *txStore) GetContestAccessGrantForSubject(ctx context.Context, tenantID, sandboxID, memberTenantID, memberAccountID int64) (ContestAccessGrant, error) {
	row, err := tx.q.GetContestAccessGrantForSubject(ctx, sqlcgen.GetContestAccessGrantForSubjectParams{TenantID: tenantID, SandboxID: sandboxID, MemberTenantID: memberTenantID, MemberAccountID: memberAccountID})
	if err != nil {
		return ContestAccessGrant{}, apperr.ErrContestTeamAccessDenied.WithCause(err)
	}
	return contestAccessGrantFromRow(row), nil
}

// FindContestAccessGrantForSubject 在受控特权事务中按成员身份查找唯一的跨校沙箱授权。
func (tx *txStore) FindContestAccessGrantForSubject(ctx context.Context, sandboxID, memberTenantID, memberAccountID int64) (ContestAccessGrant, error) {
	row, err := tx.q.FindContestAccessGrantForSubject(ctx, sqlcgen.FindContestAccessGrantForSubjectParams{SandboxID: sandboxID, MemberTenantID: memberTenantID, MemberAccountID: memberAccountID})
	if err != nil {
		return ContestAccessGrant{}, apperr.ErrContestTeamAccessDenied.WithCause(err)
	}
	return contestAccessGrantFromRow(row), nil
}

// UpsertContestAccessGrant 原子签发或更新跨校授权,不因未变化的幂等请求推进版本。
func (tx *txStore) UpsertContestAccessGrant(ctx context.Context, item ContestAccessGrant) (ContestAccessGrant, error) {
	capabilities := item.Capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	row, err := tx.q.UpsertContestAccessGrant(ctx, sqlcgen.UpsertContestAccessGrantParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, TeamID: item.TeamID, SandboxID: item.SandboxID, MemberTenantID: item.MemberTenantID, MemberAccountID: item.MemberAccountID, Capabilities: capabilities, SourceRef: item.SourceRef, ExpiresAt: pgtypex.Timestamptz(item.ExpiresAt)})
	if err != nil {
		return ContestAccessGrant{}, apperr.ErrContestTeamAccessDenied.WithCause(err)
	}
	return contestAccessGrantFromRow(row), nil
}

// RevokeContestAccessGrantsForSandbox 使指定沙箱的全部跨校授权立即失效。
func (tx *txStore) RevokeContestAccessGrantsForSandbox(ctx context.Context, tenantID, sandboxID int64) error {
	if err := tx.q.RevokeContestAccessGrantsForSandbox(ctx, sqlcgen.RevokeContestAccessGrantsForSandboxParams{TenantID: tenantID, SandboxID: sandboxID}); err != nil {
		return apperr.ErrContestTeamAccessDenied.WithCause(err)
	}
	return nil
}

// ListContestAccessGrantsForContest 读取竞赛的全部沙箱授权，供撤权重试和归档清理复用。
func (tx *txStore) ListContestAccessGrantsForContest(ctx context.Context, tenantID, contestID int64) ([]ContestAccessGrant, error) {
	rows, err := tx.q.ListContestAccessGrantsForContest(ctx, sqlcgen.ListContestAccessGrantsForContestParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, apperr.ErrContestTeamAccessDenied.WithCause(err)
	}
	out := make([]ContestAccessGrant, 0, len(rows))
	for _, row := range rows {
		out = append(out, contestAccessGrantFromRow(row))
	}
	return out, nil
}

// CreateSolveSubmission 创建解题提交记录。
func (tx *txStore) CreateSolveSubmission(ctx context.Context, item SolveSubmission) (SolveSubmission, error) {
	content, err := jsonx.AnyBytes(item.ContentRef, apperr.ErrContestSubmissionInvalid)
	if err != nil {
		return SolveSubmission{}, err
	}
	judgeTaskID, err := parseOptionalIDRef(item.JudgeTaskRef)
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	sandboxID, err := parseOptionalIDRef(item.SandboxRef)
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	row, err := tx.q.CreateSolveSubmission(ctx, sqlcgen.CreateSolveSubmissionParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, ProblemSeq: item.ProblemSeq, TeamID: item.TeamID, SubmitterTenantID: item.SubmitterTenantID, SubmitterID: item.SubmitterID, ContentRef: content, SubmittedAt: pgtypex.RequiredTimestamptz(item.SubmittedAt), JudgeTaskID: judgeTaskID, SandboxID: sandboxID})
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	return submissionFromRow(row)
}

// GetSolveSubmission 读取解题提交。
func (tx *txStore) GetSolveSubmission(ctx context.Context, tenantID, id int64) (SolveSubmission, error) {
	row, err := tx.q.GetSolveSubmission(ctx, sqlcgen.GetSolveSubmissionParams{TenantID: tenantID, ID: id})
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionNotFound.WithCause(err)
	}
	return submissionFromRow(row)
}

// GetLatestSolveSubmission 读取当前队伍在指定竞赛题目下最近一次解题提交。
func (tx *txStore) GetLatestSolveSubmission(ctx context.Context, tenantID, contestID int64, problemSeq int32, teamID int64) (SolveSubmission, error) {
	row, err := tx.q.GetLatestSolveSubmission(ctx, sqlcgen.GetLatestSolveSubmissionParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, TeamID: teamID})
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionNotFound.WithCause(err)
	}
	return submissionFromRow(row)
}

// FindSolveSubmissionTenant 解析提交所属竞赛租户,供跨校学生读取提交。
func (tx *txStore) FindSolveSubmissionTenant(ctx context.Context, id int64) (int64, error) {
	row, err := tx.q.FindSolveSubmissionTenant(ctx, id)
	if err != nil {
		return 0, apperr.ErrContestSubmissionNotFound.WithCause(err)
	}
	return row, nil
}

// GetSolveSubmissionByJudgeTask 锁定赛事及提交，串行保护判分回写、处罚与榜单重算。
func (tx *txStore) GetSolveSubmissionByJudgeTask(ctx context.Context, tenantID int64, judgeTaskRef string) (SolveSubmission, error) {
	judgeTaskID, err := parseRequiredIDRef(judgeTaskRef)
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	row, err := tx.q.GetSolveSubmissionByJudgeTask(ctx, sqlcgen.GetSolveSubmissionByJudgeTaskParams{TenantID: tenantID, JudgeTaskID: judgeTaskID})
	if err != nil {
		return SolveSubmission{}, err
	}
	return submissionFromRow(row)
}

// UpdateSolveSubmissionResult 回写解题判题结果。
func (tx *txStore) UpdateSolveSubmissionResult(ctx context.Context, tenantID, id int64, judgeStatus int16, passed bool, score int32) (SolveSubmission, error) {
	row, err := tx.q.UpdateSolveSubmissionResult(ctx, sqlcgen.UpdateSolveSubmissionResultParams{TenantID: tenantID, ID: id, JudgeStatus: judgeStatus, Passed: passed, Score: score})
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	return submissionFromRow(row)
}

// MarkSolveSubmissionPendingForRejudge removes the prior score before a bound rejudge is queued.
func (tx *txStore) MarkSolveSubmissionPendingForRejudge(ctx context.Context, tenantID, id int64, judgeTaskRef string) (SolveSubmission, error) {
	judgeTaskID, err := parseRequiredIDRef(judgeTaskRef)
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	row, err := tx.q.MarkSolveSubmissionPendingForRejudge(ctx, sqlcgen.MarkSolveSubmissionPendingForRejudgeParams{TenantID: tenantID, SubmissionID: id, JudgeTaskID: judgeTaskID.Int64})
	if err != nil {
		return SolveSubmission{}, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	return submissionFromRow(row)
}

// ListSolveSubmissionsToReconcile 查询已绑定但尚未结算的解题提交,覆盖事件丢失与进程退出。
func (tx *txStore) ListSolveSubmissionsToReconcile(ctx context.Context, limit int, afterID int64, submittedBefore time.Time) ([]SolveSubmission, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestJudgeUnavailable
	}
	rows, err := tx.q.ListSolveSubmissionsToReconcile(ctx, sqlcgen.ListSolveSubmissionsToReconcileParams{PageLimit: limit32, AfterID: afterID, SubmittedBefore: pgtypex.Timestamptz(submittedBefore)})
	if err != nil {
		return nil, apperr.ErrContestJudgeUnavailable.WithCause(err)
	}
	out := make([]SolveSubmission, 0, len(rows))
	for _, row := range rows {
		item, err := submissionFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ListRecentSolveTaskRefs 读取冷却窗口内本队本题的任务引用，不推断判题状态。
func (tx *txStore) ListRecentSolveTaskRefs(ctx context.Context, tenantID, contestID int64, problemSeq int32, teamID int64, seconds int) ([]string, error) {
	refs, err := tx.q.ListRecentSolveTaskRefs(ctx, sqlcgen.ListRecentSolveTaskRefsParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, TeamID: teamID, Column5: fmt.Sprintf("%d", seconds)})
	if err != nil {
		return nil, apperr.ErrContestJudgeUnavailable.WithCause(err)
	}
	return refs, nil
}

// ListSolveSubmissionSourceRefs 返回指定赛事赛题的精确提交范围，不推断来源前缀。
func (tx *txStore) ListSolveSubmissionSourceRefs(ctx context.Context, tenantID, contestID int64, problemSeq int32) ([]string, error) {
	refs, err := tx.q.ListSolveSubmissionSourceRefs(ctx, sqlcgen.ListSolveSubmissionSourceRefsParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq})
	if err != nil {
		return nil, apperr.ErrContestJudgeUnavailable.WithCause(err)
	}
	return refs, nil
}

// RecentSolveCount 统计限频窗口内全部提交数。
func (tx *txStore) RecentSolveCount(ctx context.Context, tenantID, contestID int64, problemSeq int32, teamID int64, seconds int) (int64, error) {
	count, err := tx.q.RecentSolveCount(ctx, sqlcgen.RecentSolveCountParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, TeamID: teamID, Column5: fmt.Sprintf("%d", seconds)})
	if err != nil {
		return 0, apperr.ErrContestSubmitRateLimited.WithCause(err)
	}
	return count, nil
}

// CountProblemSolvedTeams 统计已经解出某题的队伍数。
func (tx *txStore) CountProblemSolvedTeams(ctx context.Context, tenantID, contestID int64, problemSeq int32) (int64, error) {
	count, err := tx.q.CountProblemSolvedTeams(ctx, sqlcgen.CountProblemSolvedTeamsParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq})
	if err != nil {
		return 0, apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	return count, nil
}

func (tx *txStore) GetBattleRating(ctx context.Context, tenantID, contestID, teamID int64) (float64, error) {
	return tx.q.GetBattleRating(ctx, sqlcgen.GetBattleRatingParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID})
}

func (tx *txStore) SetBattleRating(ctx context.Context, item BattleRating) error {
	changed, err := tx.q.SetBattleRating(ctx, sqlcgen.SetBattleRatingParams{TenantID: item.TenantID, ContestID: item.ContestID, TeamID: item.TeamID, Score: item.Score})
	if err != nil {
		return apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	if changed != 1 {
		return apperr.ErrContestSubmissionInvalid
	}
	return nil
}

func (tx *txStore) MarkLeaderboardPending(ctx context.Context, tenantID, contestID int64) error {
	if err := tx.q.MarkLeaderboardPending(ctx, sqlcgen.MarkLeaderboardPendingParams{TenantID: tenantID, ID: contestID}); err != nil {
		return apperr.ErrContestSubmissionInvalid.WithCause(err)
	}
	return nil
}

// TeamNames 按编号一次读取本赛事队伍的名称;没有的编号不在结果里。
func (tx *txStore) TeamNames(ctx context.Context, tenantID, contestID int64, teamIDs []int64) (map[int64]string, error) {
	out := make(map[int64]string, len(teamIDs))
	if len(teamIDs) == 0 {
		return out, nil
	}
	rows, err := tx.q.ListTeamNamesByIDs(ctx, sqlcgen.ListTeamNamesByIDsParams{TenantID: tenantID, ContestID: contestID, TeamIds: teamIDs})
	if err != nil {
		return nil, apperr.ErrContestInvalid.WithCause(err)
	}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}

// ListLadder 查询排行榜。
func (tx *txStore) ListLadder(ctx context.Context, tenantID, contestID int64, page, size int) ([]LadderRank, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListLadder(ctx, sqlcgen.ListLadderParams{TenantID: tenantID, ContestID: contestID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, apperr.ErrContestInvalid.WithCause(err)
	}
	total, err := tx.q.CountLadder(ctx, sqlcgen.CountLadderParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, 0, apperr.ErrContestInvalid.WithCause(err)
	}
	out := make([]LadderRank, 0, len(rows))
	for _, row := range rows {
		out = append(out, ladderFromRow(row))
	}
	return out, total, nil
}

// ListPendingLeaderboardContests 仅定位待推送赛事，投递回到普通租户事务执行。
func (tx *txStore) ListPendingLeaderboardContests(ctx context.Context, limit int, afterID int64) ([]Contest, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestNotifyFailed
	}
	rows, err := tx.q.ListPendingLeaderboardContests(ctx, sqlcgen.ListPendingLeaderboardContestsParams{AfterID: afterID, PageLimit: limit32})
	if err != nil {
		return nil, apperr.ErrContestNotifyFailed.WithCause(err)
	}
	items := make([]Contest, 0, len(rows))
	for _, row := range rows {
		items = append(items, Contest{ID: row.ID, TenantID: row.TenantID})
	}
	return items, nil
}

// GetPendingLeaderboardContest 锁定仍待推送的赛事，与计分和状态变更互斥。
func (tx *txStore) GetPendingLeaderboardContest(ctx context.Context, tenantID, contestID int64) (Contest, error) {
	row, err := tx.q.GetPendingLeaderboardContest(ctx, sqlcgen.GetPendingLeaderboardContestParams{TenantID: tenantID, ID: contestID})
	if err != nil {
		return Contest{}, apperr.ErrContestNotifyFailed.WithCause(err)
	}
	return Contest{ID: row.ID, TenantID: row.TenantID, Status: row.Status}, nil
}

// CompleteLeaderboardPush 在持有赛事锁且发布已持久确认后清除待推送标记。
func (tx *txStore) CompleteLeaderboardPush(ctx context.Context, tenantID, contestID int64) error {
	if err := tx.q.CompleteLeaderboardPush(ctx, sqlcgen.CompleteLeaderboardPushParams{TenantID: tenantID, ID: contestID}); err != nil {
		return apperr.ErrContestNotifyFailed.WithCause(err)
	}
	return nil
}

// NextBattleVersion 计算参战物版本号。
func (tx *txStore) NextBattleVersion(ctx context.Context, tenantID, contestID int64, problemSeq int32, teamID int64, role int16) (int32, error) {
	v, err := tx.q.NextBattleVersion(ctx, sqlcgen.NextBattleVersionParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, TeamID: teamID, Role: role})
	if err != nil {
		return 0, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	return v, nil
}

// CreateBattleEntry 创建参战物。
func (tx *txStore) CreateBattleEntry(ctx context.Context, item BattleEntry) (BattleEntry, error) {
	artifactHash, err := pkgcrypto.DecodeSHA256Hex(item.ArtifactHash)
	if err != nil {
		return BattleEntry{}, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	row, err := tx.q.CreateBattleEntry(ctx, sqlcgen.CreateBattleEntryParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, ProblemSeq: item.ProblemSeq, TeamID: item.TeamID, Role: item.Role, ArtifactRef: item.ArtifactRef, ArtifactHash: artifactHash, VersionNo: item.VersionNo})
	if err != nil {
		return BattleEntry{}, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	return battleEntryFromFields(row.ID, row.TenantID, row.ContestID, row.ProblemSeq, row.TeamID, row.Role, row.ArtifactRef, row.ArtifactHash, row.VersionNo, row.IsActive, row.SubmittedAt)
}

// GetBattleEntry 读取单个参战物。
func (tx *txStore) GetBattleEntry(ctx context.Context, tenantID, id int64) (BattleEntry, error) {
	row, err := tx.q.GetBattleEntry(ctx, sqlcgen.GetBattleEntryParams{TenantID: tenantID, ID: id})
	if err != nil {
		return BattleEntry{}, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	return battleEntryFromFields(row.ID, row.TenantID, row.ContestID, row.ProblemSeq, row.TeamID, row.Role, row.ArtifactRef, row.ArtifactHash, row.VersionNo, row.IsActive, row.SubmittedAt)
}

// ListBattleEntriesForTeam 查询队伍参战物。
func (tx *txStore) ListBattleEntriesForTeam(ctx context.Context, tenantID, contestID, teamID int64, page, size int) ([]BattleEntry, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListBattleEntriesForTeam(ctx, sqlcgen.ListBattleEntriesForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	total, err := tx.q.CountBattleEntriesForTeam(ctx, sqlcgen.CountBattleEntriesForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID})
	if err != nil {
		return nil, 0, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	out := make([]BattleEntry, 0, len(rows))
	for _, row := range rows {
		entry, err := battleEntryFromFields(row.ID, row.TenantID, row.ContestID, row.ProblemSeq, row.TeamID, row.Role, row.ArtifactRef, row.ArtifactHash, row.VersionNo, row.IsActive, row.SubmittedAt)
		if err != nil {
			return nil, 0, apperr.ErrContestBattleEntryInvalid.WithCause(err)
		}
		out = append(out, entry)
	}
	return out, total, nil
}

// ListActiveBattleOpponents 查询可撮合的活跃对手。
func (tx *txStore) ListActiveBattleOpponents(ctx context.Context, tenantID, contestID int64, problemSeq int32, excludeEntryID, excludeTeamID int64, matchMode int16, limit int, initialScore float64) ([]BattleEntry, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestBattleEntryInvalid
	}
	rows, err := tx.q.ListActiveBattleOpponents(ctx, sqlcgen.ListActiveBattleOpponentsParams{TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, ID: excludeEntryID, TeamID: excludeTeamID, Column6: matchMode, Limit: limit32, Column8: initialScore})
	if err != nil {
		return nil, apperr.ErrContestBattleEntryInvalid.WithCause(err)
	}
	out := make([]BattleEntry, 0, len(rows))
	for _, row := range rows {
		entry, err := battleEntryFromFields(row.ID, row.TenantID, row.ContestID, row.ProblemSeq, row.TeamID, row.Role, row.ArtifactRef, row.ArtifactHash, row.VersionNo, row.IsActive, row.SubmittedAt)
		if err != nil {
			return nil, apperr.ErrContestBattleEntryInvalid.WithCause(err)
		}
		out = append(out, entry)
	}
	return out, nil
}

// CreateBattleMatch 创建待执行对局。
func (tx *txStore) CreateBattleMatch(ctx context.Context, item BattleMatch) (BattleMatch, error) {
	row, err := tx.q.CreateBattleMatch(ctx, sqlcgen.CreateBattleMatchParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, ProblemSeq: item.ProblemSeq, EntryAID: item.EntryAID, EntryBID: item.EntryBID, MatchedAt: pgtypex.RequiredTimestamptz(item.MatchedAt)})
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
}

// ListUnfinishedBattleMatchesForReplay 锁定赛事内尚未完成的对局,供统一重放。
func (tx *txStore) ListUnfinishedBattleMatchesForReplay(ctx context.Context, tenantID, contestID int64) ([]BattleMatch, error) {
	rows, err := tx.q.ListUnfinishedBattleMatchesForReplay(ctx, sqlcgen.ListUnfinishedBattleMatchesForReplayParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	out := make([]BattleMatch, 0, len(rows))
	for _, row := range rows {
		item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// SupersedeBattleMatchForReplay 保留原对局证据并标记为已重放。
func (tx *txStore) SupersedeBattleMatchForReplay(ctx context.Context, tenantID, matchID int64) error {
	rows, err := tx.q.SupersedeBattleMatchForReplay(ctx, sqlcgen.SupersedeBattleMatchForReplayParams{TenantID: tenantID, MatchID: matchID})
	if err != nil {
		return apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	if rows != 1 {
		return apperr.ErrContestBattleMatchFailed
	}
	return nil
}

// CreateReplayedBattleMatch 创建同一双方、同一题目的新来源,旧判题事件不会再命中新对局。
func (tx *txStore) CreateReplayedBattleMatch(ctx context.Context, item BattleMatch) (BattleMatch, error) {
	row, err := tx.q.CreateReplayedBattleMatch(ctx, sqlcgen.CreateReplayedBattleMatchParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, ProblemSeq: item.ProblemSeq, EntryAID: item.EntryAID, EntryBID: item.EntryBID, MatchedAt: pgtypex.RequiredTimestamptz(item.MatchedAt)})
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
}

// ExhaustUnstartedBattleMatches 把启动租约已过期、重试次数用尽且还没交给判题的对局收为失败并返回;
// 已交给判题的对局由判题生命周期收敛,不在这里处理。
func (tx *txStore) ExhaustUnstartedBattleMatches(ctx context.Context, limit int, maxAttempts int32, staleBefore time.Time) ([]BattleMatch, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestBattleMatchFailed
	}
	rows, err := tx.q.ExhaustUnstartedBattleMatches(ctx, sqlcgen.ExhaustUnstartedBattleMatchesParams{PageLimit: limit32, MaxAttempts: maxAttempts, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore)})
	if err != nil {
		return nil, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	out := make([]BattleMatch, 0, len(rows))
	for _, row := range rows {
		item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ClaimPendingBattleMatches 跨租户认领待执行对局。
func (tx *txStore) ClaimPendingBattleMatches(ctx context.Context, limit int, maxAttempts int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]BattleMatch, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestBattleMatchFailed
	}
	rows, err := tx.q.ClaimPendingBattleMatchesAcrossTenants(ctx, sqlcgen.ClaimPendingBattleMatchesAcrossTenantsParams{PageLimit: limit32, MaxAttempts: maxAttempts, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore), LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil), LeaseToken: leaseToken})
	if err != nil {
		return nil, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	out := make([]BattleMatch, 0, len(rows))
	for _, row := range rows {
		item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ListBattleMatchesToReconcile 查询待结算或终态交付未完成的对局,覆盖事件丢失与进程退出。
func (tx *txStore) ListBattleMatchesToReconcile(ctx context.Context, limit int, afterID int64, matchedBefore time.Time) ([]BattleMatch, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestBattleMatchFailed
	}
	rows, err := tx.q.ListBattleMatchesToReconcile(ctx, sqlcgen.ListBattleMatchesToReconcileParams{PageLimit: limit32, AfterID: afterID, MatchedBefore: pgtypex.Timestamptz(matchedBefore)})
	if err != nil {
		return nil, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	out := make([]BattleMatch, 0, len(rows))
	for _, row := range rows {
		item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ClaimBattleMatchFinalization 复用短租约认领终态交付,防止事件与周期扫描并发交付。
func (tx *txStore) ClaimBattleMatchFinalization(ctx context.Context, tenantID, id int64, token string, until time.Time) (bool, error) {
	rows, err := tx.q.ClaimBattleMatchFinalization(ctx, sqlcgen.ClaimBattleMatchFinalizationParams{TenantID: tenantID, ID: id, LeaseToken: token, LeaseUntil: pgtypex.RequiredTimestamptz(until)})
	return rows > 0, err
}

// CompleteBattleMatchFinalization 仅由仍持有租约的交付者确认全部外部动作完成。
func (tx *txStore) CompleteBattleMatchFinalization(ctx context.Context, tenantID, id int64, token string) (bool, error) {
	rows, err := tx.q.CompleteBattleMatchFinalization(ctx, sqlcgen.CompleteBattleMatchFinalizationParams{TenantID: tenantID, ID: id, LeaseToken: token})
	return rows > 0, err
}

// StartBattleMatch 保存对局沙箱和判题任务引用,未命中表示启动租约已经失效。
func (tx *txStore) StartBattleMatch(ctx context.Context, tenantID, id int64, sandboxRef, judgeTaskRef, leaseToken string) (BattleMatch, bool, error) {
	sandboxID, err := parseOptionalIDRef(sandboxRef)
	if err != nil {
		return BattleMatch{}, false, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	judgeTaskID, err := parseOptionalIDRef(judgeTaskRef)
	if err != nil {
		return BattleMatch{}, false, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	row, err := tx.q.StartBattleMatch(ctx, sqlcgen.StartBattleMatchParams{TenantID: tenantID, ID: id, SandboxID: sandboxID, JudgeTaskID: judgeTaskID, LeaseToken: leaseToken})
	if storeerr.IsMissing(err) {
		return BattleMatch{}, false, nil
	}
	if err != nil {
		return BattleMatch{}, false, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
	if err != nil {
		return BattleMatch{}, false, err
	}
	return item, true, nil
}

// RenewBattleMatchStartLease 延长当前 worker 的启动租约,未命中表示租约已失效或对局已进入 M3 生命周期。
func (tx *txStore) RenewBattleMatchStartLease(ctx context.Context, tenantID, id int64, leaseToken string, leaseUntil time.Time) (bool, error) {
	updated, err := tx.q.RenewBattleMatchStartLease(ctx, sqlcgen.RenewBattleMatchStartLeaseParams{TenantID: tenantID, ID: id, LeaseToken: leaseToken, LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil)})
	if err != nil {
		return false, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return updated == 1, nil
}

// ReleaseBattleMatchStartLease 安全暂停竞赛时把尚未交给 M3 的启动租约退回待执行。
func (tx *txStore) ReleaseBattleMatchStartLease(ctx context.Context, tenantID, id int64, leaseToken string) (bool, error) {
	updated, err := tx.q.ReleaseBattleMatchStartLease(ctx, sqlcgen.ReleaseBattleMatchStartLeaseParams{TenantID: tenantID, ID: id, LeaseToken: leaseToken})
	if err != nil {
		return false, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return updated == 1, nil
}

// GetBattleMatch 读取对局。
func (tx *txStore) GetBattleMatch(ctx context.Context, tenantID, id int64) (BattleMatch, error) {
	row, err := tx.q.GetBattleMatch(ctx, sqlcgen.GetBattleMatchParams{TenantID: tenantID, ID: id})
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchNotFound.WithCause(err)
	}
	return battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
}

// LockBattleMatchByJudgeTask 按判题任务锁定赛事及对局,串行保护结算和当前 ELO。
func (tx *txStore) LockBattleMatchByJudgeTask(ctx context.Context, tenantID int64, judgeTaskRef string) (BattleMatch, error) {
	judgeTaskID, err := parseRequiredIDRef(judgeTaskRef)
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	row, err := tx.q.LockBattleMatchByJudgeTask(ctx, sqlcgen.LockBattleMatchByJudgeTaskParams{TenantID: tenantID, JudgeTaskID: judgeTaskID})
	if err != nil {
		return BattleMatch{}, err
	}
	return battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
}

// ListBattleMatchesForTeam 查询对局历史和总数。
// teamID 传 0 表示不按队伍过滤(组织者视角看本赛事全部对局);status 传 0 表示不按状态过滤。
func (tx *txStore) ListBattleMatchesForTeam(ctx context.Context, tenantID, contestID, teamID int64, status int16, page, size int) ([]BattleMatch, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListBattleMatchesForTeam(ctx, sqlcgen.ListBattleMatchesForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID, Status: status, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	out := make([]BattleMatch, 0, len(rows))
	for _, row := range rows {
		item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	total, err := tx.q.CountBattleMatchesForTeam(ctx, sqlcgen.CountBattleMatchesForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID, Status: status})
	if err != nil {
		return nil, 0, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return out, total, nil
}

// CountBattleMatchesByStatus 按状态聚合对局(视角同列表,不套用状态筛选)。
func (tx *txStore) CountBattleMatchesByStatus(ctx context.Context, tenantID, contestID, teamID int64) (pagex.FacetGroup, error) {
	rows, err := tx.q.CountBattleMatchesByStatus(ctx, sqlcgen.CountBattleMatchesByStatusParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID})
	if err != nil {
		return nil, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	group := pagex.FacetGroup{}
	for _, row := range rows {
		group.Add(row.Status, row.Count)
	}
	return group, nil
}

// ListBattleReplayMatchesForTeam 查询按完成时间排序的回放时间窗。
func (tx *txStore) ListBattleReplayMatchesForTeam(ctx context.Context, tenantID, contestID, teamID int64, page, size int) ([]BattleReplayRow, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListBattleReplayMatchesForTeam(ctx, sqlcgen.ListBattleReplayMatchesForTeamParams{
		TenantID: tenantID, ContestID: contestID, TeamID: teamID, PageLimit: int64(limit), PageOffset: int64(offset),
	})
	if err != nil {
		return nil, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	out := make([]BattleReplayRow, 0, len(rows))
	for _, row := range rows {
		match, err := battleMatchFromReplayRow(row)
		if err != nil {
			return nil, err
		}
		item := BattleReplayRow{
			Match: match, SequenceNo: row.SequenceNo, MySide: row.MySide,
			EntryID: row.EntryID, EntryRole: row.EntryRole,
			EntryVersion: row.EntryVersionNo, EntryAt: pgtypex.FromTimestamptz(row.EntrySubmittedAt),
		}
		out = append(out, item)
	}
	return out, nil
}

// CountBattleReplayPendingForTeam 统计当前队伍尚未完成的对局数量。
func (tx *txStore) CountBattleReplayPendingForTeam(ctx context.Context, tenantID, contestID, teamID int64) (int64, error) {
	count, err := tx.q.CountBattleReplayPendingForTeam(ctx, sqlcgen.CountBattleReplayPendingForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID})
	if err != nil {
		return 0, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return count, nil
}

// CountBattleReplayCompletedForTeam 统计当前队伍已完成的对局总量。
func (tx *txStore) CountBattleReplayCompletedForTeam(ctx context.Context, tenantID, contestID, teamID int64) (int64, error) {
	count, err := tx.q.CountBattleReplayCompletedForTeam(ctx, sqlcgen.CountBattleReplayCompletedForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID})
	if err != nil {
		return 0, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return count, nil
}

// GetBattleReplayCheckpointForTeam 获取时间窗之前的服务端战绩检查点。
func (tx *txStore) GetBattleReplayCheckpointForTeam(ctx context.Context, tenantID, contestID, teamID int64, page, size int) (BattleReplayCheckpoint, error) {
	_, offset := pagex.LimitOffset(page, size)
	row, err := tx.q.GetBattleReplayCheckpointForTeam(ctx, sqlcgen.GetBattleReplayCheckpointForTeamParams{TenantID: tenantID, ContestID: contestID, TeamID: teamID, PageOffset: int64(offset)})
	if err != nil {
		return BattleReplayCheckpoint{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return BattleReplayCheckpoint{Wins: row.Wins, Losses: row.Losses, Draws: row.Draws, RatingDelta: row.RatingDelta, Rating: row.Rating}, nil
}

// ListContestSandboxScopeRefsForArchive 查询归档需要回收的解题与对局环境作用域。
func (tx *txStore) ListContestSandboxScopeRefsForArchive(ctx context.Context, tenantID, contestID int64) ([]string, error) {
	refs, err := tx.q.ListContestSandboxScopeRefsForArchive(ctx, sqlcgen.ListContestSandboxScopeRefsForArchiveParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, apperr.ErrContestSandboxUnavailable.WithCause(err)
	}
	return refs, nil
}

// FinishBattleMatch 保存对局终态结果。
func (tx *txStore) FinishBattleMatch(ctx context.Context, item BattleMatch) (BattleMatch, error) {
	delta := item.ScoreDelta
	if delta == nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed
	}
	sandboxID, err := parseOptionalIDRef(item.SandboxRef)
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	judgeTaskID, err := parseOptionalIDRef(item.JudgeTaskRef)
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	row, err := tx.q.FinishBattleMatch(ctx, sqlcgen.FinishBattleMatchParams{TenantID: item.TenantID, ID: item.ID, SandboxID: sandboxID, JudgeTaskID: judgeTaskID, Result: pgtypex.Int2(item.Result), RatingABefore: delta.RatingABefore, RatingBBefore: delta.RatingBBefore, RatingDelta: delta.DeltaA, KFactor: delta.KFactor, ReplayRef: item.ReplayRef})
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
}

// FailBattleMatchStart 仅由仍持有启动租约的 worker 标记失败,未命中表示租约已失效。
func (tx *txStore) FailBattleMatchStart(ctx context.Context, tenantID, id int64, leaseToken string) (BattleMatch, bool, error) {
	row, err := tx.q.FailBattleMatchStart(ctx, sqlcgen.FailBattleMatchStartParams{TenantID: tenantID, ID: id, LeaseToken: leaseToken})
	if storeerr.IsMissing(err) {
		return BattleMatch{}, false, nil
	}
	if err != nil {
		return BattleMatch{}, false, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	item, err := battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
	if err != nil {
		return BattleMatch{}, false, err
	}
	return item, true, nil
}

// FailBattleMatchByJudgeTask 只允许已持久化判题引用的终态事件结算对局。
func (tx *txStore) FailBattleMatchByJudgeTask(ctx context.Context, tenantID, id int64, judgeTaskRef string) (BattleMatch, error) {
	judgeTaskID, err := parseRequiredIDRef(judgeTaskRef)
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	row, err := tx.q.FailBattleMatchByJudgeTask(ctx, sqlcgen.FailBattleMatchByJudgeTaskParams{TenantID: tenantID, ID: id, JudgeTaskID: judgeTaskID})
	if err != nil {
		return BattleMatch{}, apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	return battleMatchFromRow(sqlcgen.GetBattleMatchRow(row))
}

func parseOptionalIDRef(ref string) (pgtype.Int8, error) {
	if ref == "" {
		return pgtypex.Int8When(0, false), nil
	}
	id, ok := ids.Parse(ref)
	if !ok {
		return pgtype.Int8{}, fmt.Errorf("invalid decimal ID reference %q", ref)
	}
	return pgtypex.Int8(id), nil
}

func parseRequiredIDRef(ref string) (pgtype.Int8, error) {
	id, ok := ids.Parse(ref)
	if !ok {
		return pgtype.Int8{}, fmt.Errorf("invalid decimal ID reference %q", ref)
	}
	return pgtypex.Int8(id), nil
}

// UpsertLadderSnapshot 保存封榜或归档阶段的权威榜单快照。
func (tx *txStore) UpsertLadderSnapshot(ctx context.Context, item LadderSnapshot) (LadderSnapshot, error) {
	raw, err := jsonx.AnyBytes(ladderSnapshotEntriesJSON(item.Ranking), apperr.ErrContestInvalid)
	if err != nil {
		return LadderSnapshot{}, err
	}
	row, err := tx.q.UpsertLadderSnapshot(ctx, sqlcgen.UpsertLadderSnapshotParams{TenantID: item.TenantID, ContestID: item.ContestID, SnapshotStatus: item.SnapshotStatus, Ranking: raw})
	if err != nil {
		return LadderSnapshot{}, apperr.ErrContestInvalid.WithCause(err)
	}
	return ladderSnapshotFromRow(sqlcgen.GetLadderSnapshotRow(row))
}

// GetLadderSnapshot 按竞赛状态读取封榜或归档榜单快照。
func (tx *txStore) GetLadderSnapshot(ctx context.Context, tenantID, contestID int64, snapshotStatus int16) (LadderSnapshot, error) {
	row, err := tx.q.GetLadderSnapshot(ctx, sqlcgen.GetLadderSnapshotParams{TenantID: tenantID, ContestID: contestID, SnapshotStatus: snapshotStatus})
	if err != nil {
		return LadderSnapshot{}, apperr.ErrContestNotFound.WithCause(err)
	}
	return ladderSnapshotFromRow(sqlcgen.GetLadderSnapshotRow(row))
}

// CreateCheatRecord 创建违规处理记录。
func (tx *txStore) CreateCheatRecord(ctx context.Context, item CheatRecord) (CheatRecord, error) {
	evidence, err := jsonx.AnyBytes(item.Evidence, apperr.ErrContestCheatInvalid)
	if err != nil {
		return CheatRecord{}, err
	}
	row, err := tx.q.CreateCheatRecord(ctx, sqlcgen.CreateCheatRecordParams{ID: item.ID, TenantID: item.TenantID, ContestID: item.ContestID, TeamID: item.TeamID, Type: item.Type, Evidence: evidence, Action: item.Action, OperatorID: pgtypex.Int8(item.OperatorID)})
	if err != nil {
		return CheatRecord{}, apperr.ErrContestCheatInvalid.WithCause(err)
	}
	return cheatFromRow(row)
}

// ListCheatRecords 查询违规记录和总数。
func (tx *txStore) ListCheatRecords(ctx context.Context, tenantID, contestID int64, page, size int) ([]CheatRecord, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListCheatRecords(ctx, sqlcgen.ListCheatRecordsParams{TenantID: tenantID, ContestID: contestID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, apperr.ErrContestCheatInvalid.WithCause(err)
	}
	out := make([]CheatRecord, 0, len(rows))
	for _, row := range rows {
		item, err := cheatFromRow(row)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	total, err := tx.q.CountCheatRecords(ctx, sqlcgen.CountCheatRecordsParams{TenantID: tenantID, ContestID: contestID})
	if err != nil {
		return nil, 0, apperr.ErrContestCheatInvalid.WithCause(err)
	}
	return out, total, nil
}

// UpsertVulnSource 新增或更新租户漏洞源配置。
func (tx *txStore) UpsertVulnSource(ctx context.Context, item VulnSource) (VulnSource, error) {
	cfg, err := jsonx.AnyBytes(item.Config, apperr.ErrContestVulnSourceInvalid)
	if err != nil {
		return VulnSource{}, err
	}
	row, err := tx.q.UpsertVulnSource(ctx, sqlcgen.UpsertVulnSourceParams{ID: item.ID, TenantID: pgtypex.Int8(item.TenantID), Type: item.Type, Name: item.Name, Config: cfg, DefaultLevel: item.DefaultLevel, Enabled: item.Enabled})
	if err != nil {
		return VulnSource{}, apperr.ErrContestVulnSourceInvalid.WithCause(err)
	}
	return vulnSourceFromRow(row)
}

// ListVulnSources 查询平台源和本租户源。
func (tx *txStore) ListVulnSources(ctx context.Context, tenantID int64) ([]VulnSource, error) {
	rows, err := tx.q.ListVulnSources(ctx, pgtypex.Int8(tenantID))
	if err != nil {
		return nil, apperr.ErrContestVulnSourceInvalid.WithCause(err)
	}
	out := make([]VulnSource, 0, len(rows))
	for _, row := range rows {
		item, err := vulnSourceFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// GetVulnSource 读取漏洞源。
func (tx *txStore) GetVulnSource(ctx context.Context, tenantID, id int64) (VulnSource, error) {
	row, err := tx.q.GetVulnSource(ctx, sqlcgen.GetVulnSourceParams{TenantID: pgtypex.Int8(tenantID), ID: id})
	if err != nil {
		return VulnSource{}, apperr.ErrContestVulnSourceInvalid.WithCause(err)
	}
	return vulnSourceFromRow(row)
}

// LockVulnSource 锁定归属完全匹配的来源，配置更新据此保留当前密文。
func (tx *txStore) LockVulnSource(ctx context.Context, tenantID, id int64) (VulnSource, error) {
	row, err := tx.q.LockVulnSource(ctx, sqlcgen.LockVulnSourceParams{TenantID: pgtypex.Int8(tenantID), ID: id})
	if err != nil {
		return VulnSource{}, apperr.ErrContestVulnSourceInvalid.WithCause(err)
	}
	return vulnSourceFromRow(row)
}

// MarkVulnSourceSynced 更新时间同步标记。
func (tx *txStore) MarkVulnSourceSynced(ctx context.Context, tenantID, id int64) (VulnSource, error) {
	row, err := tx.q.MarkVulnSourceSynced(ctx, sqlcgen.MarkVulnSourceSyncedParams{TenantID: pgtypex.Int8(tenantID), ID: id})
	if err != nil {
		return VulnSource{}, apperr.ErrContestVulnSourceSyncMarkFailed.WithCause(err)
	}
	return vulnSourceFromRow(row)
}

// CreateVulnProblem 仅新建手工草稿，来源编号冲突不能覆盖已有内容。
func (tx *txStore) CreateVulnProblem(ctx context.Context, item VulnProblem) (VulnProblem, error) {
	body, err := jsonx.AnyBytes(item.DraftBody, apperr.ErrContestVulnProblemInvalid)
	if err != nil {
		return VulnProblem{}, err
	}
	row, err := tx.q.CreateVulnProblem(ctx, sqlcgen.CreateVulnProblemParams{ID: item.ID, TenantID: item.TenantID, SourceID: pgtypex.Int8(item.SourceID), ExternalRef: pgtypex.Text(item.ExternalRef), Title: item.Title, Level: item.Level, RuntimeMode: item.RuntimeMode, DraftBody: body})
	if db.IsUniqueViolation(err) {
		return VulnProblem{}, apperr.ErrContestVulnProblemDuplicate.WithCause(err)
	}
	if err != nil {
		return VulnProblem{}, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	return tx.loadVulnProblem(ctx, row)
}

// UpdateVulnProblem 原子保存指定版本草稿并撤销旧验证；零匹配表示状态或版本已变化。
func (tx *txStore) UpdateVulnProblem(ctx context.Context, item VulnProblem) (VulnProblem, error) {
	body, err := jsonx.AnyBytes(item.DraftBody, apperr.ErrContestVulnProblemInvalid)
	if err != nil {
		return VulnProblem{}, err
	}
	row, err := tx.q.UpdateVulnProblem(ctx, sqlcgen.UpdateVulnProblemParams{ID: item.ID, TenantID: item.TenantID, SourceID: pgtypex.Int8(item.SourceID), ExternalRef: pgtypex.Text(item.ExternalRef), Title: item.Title, Level: item.Level, RuntimeMode: item.RuntimeMode, DraftBody: body, ExpectedUpdatedAt: pgtypex.RequiredTimestamptz(item.UpdatedAt)})
	if storeerr.IsMissing(err) {
		return VulnProblem{}, apperr.ErrConflict.WithCause(err)
	}
	if db.IsUniqueViolation(err) {
		return VulnProblem{}, apperr.ErrContestVulnProblemDuplicate.WithCause(err)
	}
	if err != nil {
		return VulnProblem{}, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	return tx.loadVulnProblem(ctx, row)
}

// UpsertVulnProblem 按来源同步草稿；不重新打开已固化或废弃记录。
func (tx *txStore) UpsertVulnProblem(ctx context.Context, item VulnProblem) (VulnProblem, error) {
	body, err := jsonx.AnyBytes(item.DraftBody, apperr.ErrContestVulnProblemInvalid)
	if err != nil {
		return VulnProblem{}, err
	}
	row, err := tx.q.UpsertVulnProblem(ctx, sqlcgen.UpsertVulnProblemParams{ID: item.ID, TenantID: item.TenantID, SourceID: pgtypex.Int8(item.SourceID), ExternalRef: pgtypex.Text(item.ExternalRef), Title: item.Title, Level: item.Level, RuntimeMode: item.RuntimeMode, DraftBody: body})
	if err != nil {
		return VulnProblem{}, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	return tx.loadVulnProblem(ctx, row)
}

// GetVulnProblem 读取漏洞题草稿。
func (tx *txStore) GetVulnProblem(ctx context.Context, tenantID, id int64) (VulnProblem, error) {
	row, err := tx.q.GetVulnProblem(ctx, sqlcgen.GetVulnProblemParams{TenantID: tenantID, ID: id})
	if err != nil {
		return VulnProblem{}, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	return tx.loadVulnProblem(ctx, row)
}

// CountVulnProblemsByStatus 按状态与预验证结果聚合本校漏洞题(套用来源筛选)。
func (tx *txStore) CountVulnProblemsByStatus(ctx context.Context, tenantID, sourceID int64) ([]vulnFacetRow, error) {
	rows, err := tx.q.CountVulnProblemsByStatus(ctx, sqlcgen.CountVulnProblemsByStatusParams{TenantID: tenantID, SourceID: sourceID})
	if err != nil {
		return nil, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	out := make([]vulnFacetRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, vulnFacetRow{Status: row.Status, PrevalidateStatus: row.PrevalidateStatus, Count: row.Count})
	}
	return out, nil
}

// ListVulnProblems 查询漏洞题草稿和总数。
func (tx *txStore) ListVulnProblems(ctx context.Context, tenantID, sourceID int64, status, prevalidateStatus int16, page, size int) ([]VulnProblem, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListVulnProblems(ctx, sqlcgen.ListVulnProblemsParams{TenantID: tenantID, SourceID: sourceID, Status: status, PrevalidateStatus: prevalidateStatus, PageOffset: offset, PageLimit: limit})
	if err != nil {
		return nil, 0, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	out, err := tx.loadVulnProblems(ctx, rows)
	if err != nil {
		return nil, 0, err
	}
	total, err := tx.q.CountVulnProblems(ctx, sqlcgen.CountVulnProblemsParams{TenantID: tenantID, SourceID: sourceID, Status: status, PrevalidateStatus: prevalidateStatus})
	if err != nil {
		return nil, 0, apperr.ErrContestVulnProblemInvalid.WithCause(err)
	}
	return out, total, nil
}

// SetVulnProblemPrevalidate 仅在 UpdatedAt 仍为读取时版本时保存预验证结论。
func (tx *txStore) SetVulnProblemPrevalidate(ctx context.Context, item VulnProblem) (VulnProblem, error) {
	raw, err := jsonx.AnyBytes(item.PrevalidateDetail, apperr.ErrContestVulnProblemInvalid)
	if err != nil {
		return VulnProblem{}, err
	}
	row, err := tx.q.SetVulnProblemPrevalidate(ctx, sqlcgen.SetVulnProblemPrevalidateParams{TenantID: item.TenantID, ID: item.ID, PrevalidateStatus: item.PrevalidateStatus, PrevalidateDetail: raw, CompositionDigest: pgtypex.Text(item.CompositionDigest), ExpectedUpdatedAt: pgtypex.RequiredTimestamptz(item.UpdatedAt)})
	if err != nil {
		return VulnProblem{}, apperr.ErrContestVulnPrevalidateFailed.WithCause(err)
	}
	return tx.loadVulnProblem(ctx, row)
}

// FinalizeVulnProblem 仅为导入前读取的草稿版本绑定 M5 内容。
func (tx *txStore) FinalizeVulnProblem(ctx context.Context, tenantID, id int64, code, version string, expectedUpdatedAt time.Time) (VulnProblem, error) {
	ref := contracts.ContentItemRef{ItemCode: code, ItemVersion: version}
	ids, err := tx.references.ResolveContentReferences(ctx, tenantID, []contracts.ContentItemRef{ref})
	if err != nil {
		return VulnProblem{}, err
	}
	row, err := tx.q.FinalizeVulnProblem(ctx, sqlcgen.FinalizeVulnProblemParams{TenantID: tenantID, ID: id, ContentItemID: pgtypex.Int8(ids[ref]), ExpectedUpdatedAt: pgtypex.RequiredTimestamptz(expectedUpdatedAt)})
	if err != nil {
		return VulnProblem{}, apperr.ErrContestVulnFinalizeFailed.WithCause(err)
	}
	return tx.loadVulnProblem(ctx, row)
}

// ListStudentContestRecords 查询学生竞赛战绩。
func (tx *txStore) ListStudentContestRecords(ctx context.Context, tenantID, accountID int64) ([]StudentContestRecord, error) {
	rows, err := tx.q.ListStudentContestRecords(ctx, sqlcgen.ListStudentContestRecordsParams{MemberTenantID: tenantID, AccountID: accountID})
	if err != nil {
		return nil, apperr.ErrContestInvalid.WithCause(err)
	}
	out := make([]StudentContestRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, recordFromRow(row))
	}
	return out, nil
}

// Stats 返回租户维度竞赛统计。
func (tx *txStore) Stats(ctx context.Context, tenantID int64) (ContestStatsSnapshot, error) {
	row, err := tx.q.ContestStats(ctx, tenantID)
	if err != nil {
		return ContestStatsSnapshot{}, apperr.ErrContestInvalid.WithCause(err)
	}
	return ContestStatsSnapshot{ContestCount: row.ContestCount, ActiveContestCount: row.ActiveContestCount, ParticipantCount: row.ParticipantCount}, nil
}

// ClaimManualArchiveContest 为人工归档领取已结束竞赛的归档租约;与自动归档共用同一租约栅栏,
// 仍有待执行或进行中的对局时不领取,避免并发生成不同的最终快照。
func (tx *txStore) ClaimManualArchiveContest(ctx context.Context, tenantID, contestID int64, staleBefore, leaseUntil time.Time, leaseToken string) (ContestArchiveClaim, error) {
	row, err := tx.q.ClaimManualArchiveContest(ctx, sqlcgen.ClaimManualArchiveContestParams{TenantID: tenantID, ContestID: contestID, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore), LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil), LeaseToken: leaseToken})
	if err != nil {
		return ContestArchiveClaim{}, err
	}
	return contestArchiveClaimFromManualRow(row), nil
}

// ClaimAutoArchiveContests 跨租户认领已到结束时间的竞赛并标记为已结束。
func (tx *txStore) ClaimAutoArchiveContests(ctx context.Context, limit int, staleBefore, leaseUntil time.Time, leaseToken string) ([]ContestArchiveClaim, error) {
	limit32, ok := intx.Int32(limit)
	if !ok || limit32 <= 0 {
		return nil, apperr.ErrContestStateInvalid
	}
	rows, err := tx.q.ClaimAutoArchiveContestsAcrossTenants(ctx, sqlcgen.ClaimAutoArchiveContestsAcrossTenantsParams{PageLimit: limit32, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore), LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil), LeaseToken: leaseToken})
	if err != nil {
		return nil, apperr.ErrContestStateInvalid.WithCause(err)
	}
	out := make([]ContestArchiveClaim, 0, len(rows))
	for _, row := range rows {
		out = append(out, contestArchiveClaimFromAutoRow(row))
	}
	return out, nil
}

// RenewContestArchiveLease 延长当前仍有效的归档租约；事务提交前持有赛事行锁。
func (tx *txStore) RenewContestArchiveLease(ctx context.Context, tenantID, contestID int64, leaseToken string, leaseUntil time.Time) (bool, error) {
	affected, err := tx.q.RenewContestArchiveLease(ctx, sqlcgen.RenewContestArchiveLeaseParams{TenantID: tenantID, ContestID: contestID, LeaseToken: leaseToken, LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil)})
	return affected == 1, err
}

// CompleteAutoArchiveContest 仅允许仍持有有效租约的 worker 完成归档。
func (tx *txStore) CompleteAutoArchiveContest(ctx context.Context, tenantID, contestID int64, leaseToken string) (int64, error) {
	return tx.q.CompleteAutoArchiveContest(ctx, sqlcgen.CompleteAutoArchiveContestParams{TenantID: tenantID, ContestID: contestID, LeaseToken: leaseToken})
}

// contestArchiveClaimFromAutoRow 把自动归档领取到的结果行转成归档租约。
func contestArchiveClaimFromAutoRow(row sqlcgen.ClaimAutoArchiveContestsAcrossTenantsRow) ContestArchiveClaim {
	return ContestArchiveClaim{ID: row.ID, TenantID: row.TenantID, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt), ArchiveLeaseToken: row.ArchiveLeaseToken, ArchiveLeaseUntil: pgtypex.FromTimestamptz(row.ArchiveLeaseUntil)}
}

// contestArchiveClaimFromManualRow 把人工归档领取到的结果行转成归档租约。
func contestArchiveClaimFromManualRow(row sqlcgen.ClaimManualArchiveContestRow) ContestArchiveClaim {
	return ContestArchiveClaim{ID: row.ID, TenantID: row.TenantID, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt), ArchiveLeaseToken: row.ArchiveLeaseToken, ArchiveLeaseUntil: pgtypex.FromTimestamptz(row.ArchiveLeaseUntil)}
}
