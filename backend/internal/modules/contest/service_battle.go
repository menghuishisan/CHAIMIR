// 对抗赛参战物提交、撮合执行、结算和回放授权。
package contest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/logging"
)

var (
	errBattleStartLeaseLost             = errors.New("对局启动租约已失效")
	errBattleStartTerminalCleanupNeeded = errors.New("对局启动失败需经终态交付回收")
)

type battleStartTerminalCleanupError struct {
	cause error
}

func (e *battleStartTerminalCleanupError) Error() string { return e.cause.Error() }
func (e *battleStartTerminalCleanupError) Unwrap() error { return e.cause }
func (e *battleStartTerminalCleanupError) Is(target error) bool {
	return target == errBattleStartTerminalCleanupNeeded
}

// SubmitBattleEntry 提交对抗赛参战物并为可用对手创建待执行对局。
func (s *Service) SubmitBattleEntry(ctx context.Context, contestID int64, req BattleEntryRequest) (BattleEntryDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return BattleEntryDTO{}, err
	}
	req, err = validateBattleEntryRequest(req)
	if err != nil {
		return BattleEntryDTO{}, err
	}
	organizerTenantID, err := s.resolvePublishedContestTenant(ctx, contestID)
	if err != nil {
		return BattleEntryDTO{}, err
	}
	contest, problem, team, err := s.loadBattleEntryContext(ctx, organizerTenantID, contestID, req, id.TenantID, id.AccountID)
	if err != nil {
		return BattleEntryDTO{}, err
	}
	saved, err := s.saveContestSubmissionWorkspace(ctx, contest, problem, team, req.SandboxID.Int64(), id.TenantID, id.AccountID)
	if err != nil {
		return BattleEntryDTO{}, err
	}
	var entry BattleEntry
	problemSeq := req.ProblemSeq
	if err := s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		// 与赛事状态变更共用父行锁，串行分配版本并创建对应对局。
		currentContest, err := tx.GetContestForUpdate(ctx, organizerTenantID, contestID)
		if err != nil {
			return err
		}
		if currentContest.Mode != ContestModeBattle {
			return apperr.ErrContestBattleEntryInvalid
		}
		if err := validateContestRunning(currentContest); err != nil {
			return err
		}
		currentProblem, err := tx.GetContestProblem(ctx, organizerTenantID, contestID, problemSeq)
		if err != nil {
			return err
		}
		if currentProblem.ContestID != contestID {
			return apperr.ErrContestProblemInvalid
		}
		if currentProblem.ItemCode != problem.ItemCode || currentProblem.ItemVersion != problem.ItemVersion ||
			currentProblem.CompositionDigest != problem.CompositionDigest {
			return apperr.ErrContestProblemInvalid
		}
		if err := validateBattleEntryRole(currentProblem.BattleRule, req.Role); err != nil {
			return err
		}
		currentTeam, err := s.currentAccountTeam(ctx, tx, organizerTenantID, id.TenantID, contestID, id.AccountID)
		if err != nil {
			return err
		}
		if currentTeam.ID != team.ID {
			return apperr.ErrContestTeamAccessDenied
		}
		version, err := tx.NextBattleVersion(ctx, organizerTenantID, contestID, problemSeq, currentTeam.ID, req.Role)
		if err != nil {
			return err
		}
		entry, err = tx.CreateBattleEntry(ctx, BattleEntry{ID: s.ids.Generate(), TenantID: organizerTenantID, ContestID: contestID, ProblemSeq: problemSeq, TeamID: currentTeam.ID, Role: req.Role, ArtifactRef: saved.CodeStorageKey, ArtifactHash: saved.CodeHash, VersionNo: version})
		if err != nil {
			return err
		}
		opponents, err := tx.ListActiveBattleOpponents(ctx, organizerTenantID, contestID, problemSeq, entry.ID, currentTeam.ID, currentContest.MatchMode, s.cfg.MatchmakerBatchSize, s.cfg.BattleELOInitialScore)
		if err != nil {
			return err
		}
		for _, opponent := range opponents {
			if !battleRolesCompatible(currentProblem.BattleRule, entry.Role, opponent.Role) {
				continue
			}
			matchID := s.ids.Generate()
			matchedAt := timex.Now()
			if _, err := tx.CreateBattleMatch(ctx, BattleMatch{ID: matchID, TenantID: organizerTenantID, ContestID: contestID, ProblemSeq: problemSeq, EntryAID: entry.ID, EntryBID: opponent.ID, SourceRef: battleSourceRef(matchID, matchedAt), MatchedAt: matchedAt}); err != nil {
				return err
			}
		}
		return s.writeStudentAudit(ctx, organizerTenantID, id, "contest.battle.entry.submit", auditTargetBattleEntry, entry.ID, map[string]any{"contest_id": contestID, "problem_seq": req.ProblemSeq})
	}); err != nil {
		return BattleEntryDTO{}, err
	}
	return battleEntryDTOFromModel(entry), nil
}

// loadBattleEntryContext 读取并校验当前竞赛、题目和队伍,不写入对局状态。
func (s *Service) loadBattleEntryContext(ctx context.Context, organizerTenantID, contestID int64, req BattleEntryRequest, memberTenantID, accountID int64) (Contest, ContestProblem, Team, error) {
	var contest Contest
	var problem ContestProblem
	var team Team
	err := s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		contest, err = tx.GetContest(ctx, organizerTenantID, contestID)
		if err != nil {
			return err
		}
		if contest.Mode != ContestModeBattle {
			return apperr.ErrContestBattleEntryInvalid
		}
		if err := validateContestRunning(contest); err != nil {
			return err
		}
		problem, err = tx.GetContestProblem(ctx, organizerTenantID, contestID, req.ProblemSeq)
		if err != nil {
			return err
		}
		if problem.ContestID != contestID {
			return apperr.ErrContestProblemInvalid
		}
		if err := validateBattleEntryRole(problem.BattleRule, req.Role); err != nil {
			return err
		}
		team, err = s.currentAccountTeam(ctx, tx, organizerTenantID, memberTenantID, contestID, accountID)
		return err
	})
	return contest, problem, team, err
}

// ListBattleEntries 查询当前账号队伍的参战物列表。
func (s *Service) ListBattleEntries(ctx context.Context, contestID int64, page, size int) ([]BattleEntryDTO, int64, int, int, error) {
	page, size = pagex.Normalize(page, size)
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, 0, page, size, err
	}
	organizerTenantID, err := s.resolvePublishedContestTenant(ctx, contestID)
	if err != nil {
		return nil, 0, page, size, err
	}
	var entries []BattleEntry
	var total int64
	if err := s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		team, err := s.currentAccountTeam(ctx, tx, organizerTenantID, id.TenantID, contestID, id.AccountID)
		if err != nil {
			return err
		}
		entries, total, err = tx.ListBattleEntriesForTeam(ctx, organizerTenantID, contestID, team.ID, page, size)
		return err
	}); err != nil {
		return nil, 0, page, size, err
	}
	out := make([]BattleEntryDTO, 0, len(entries))
	for _, entry := range entries {
		out = append(out, battleEntryDTOFromModel(entry))
	}
	return out, total, page, size, nil
}

// ListBattleMatches 返回对局分页：主办学校的组织教师或校管可查整场，其他成员仅查本队。
// 状态计数使用相同权限范围，不套用 status 筛选。
func (s *Service) ListBattleMatches(ctx context.Context, contestID int64, status int16, page, size int) ([]BattleMatchDTO, int64, int, int, pagex.Facets, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, 0, page, size, nil, err
	}
	organizerTenantID, err := s.resolvePublishedContestTenant(ctx, contestID)
	if err != nil {
		return nil, 0, page, size, nil, err
	}
	page, size = pagex.Normalize(page, size)
	var matches []BattleMatch
	var total int64
	var byStatus pagex.FacetGroup
	if err := s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		contest, err := tx.GetContest(ctx, organizerTenantID, contestID)
		if err != nil {
			return err
		}
		teamID := int64(0)
		isSchoolAdmin, err := s.isSchoolAdmin(ctx, id.AccountID)
		if err != nil {
			return err
		}
		if id.TenantID != organizerTenantID || canManageContest(id.AccountID, isSchoolAdmin, contest) != nil {
			team, err := s.currentAccountTeam(ctx, tx, organizerTenantID, id.TenantID, contestID, id.AccountID)
			if err != nil {
				return err
			}
			teamID = team.ID
		}
		matches, total, err = tx.ListBattleMatchesForTeam(ctx, organizerTenantID, contestID, teamID, status, page, size)
		if err != nil {
			return err
		}
		byStatus, err = tx.CountBattleMatchesByStatus(ctx, organizerTenantID, contestID, teamID)
		return err
	}); err != nil {
		return nil, 0, page, size, nil, err
	}
	out := make([]BattleMatchDTO, 0, len(matches))
	for _, match := range matches {
		out = append(out, battleMatchDTOFromModel(match))
	}
	return out, total, page, size, pagex.Facets{"status": byStatus}, nil
}

// GetBattleReplayWindow 返回已完成对局的有序时间窗及窗口前检查点。
// 回放状态不复用通用对局分页,避免客户端把单页切片误当成整场历史。
func (s *Service) GetBattleReplayWindow(ctx context.Context, contestID int64, page, size int) (BattleReplayWindowDTO, error) {
	page, size = pagex.Normalize(page, size)
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return BattleReplayWindowDTO{}, err
	}
	organizerTenantID, err := s.resolvePublishedContestTenant(ctx, contestID)
	if err != nil {
		return BattleReplayWindowDTO{}, err
	}
	var rows []BattleReplayRow
	var total, pending int64
	var checkpoint BattleReplayCheckpoint
	if err := s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		team, err := s.currentAccountTeam(ctx, tx, organizerTenantID, id.TenantID, contestID, id.AccountID)
		if err != nil {
			return err
		}
		rows, err = tx.ListBattleReplayMatchesForTeam(ctx, organizerTenantID, contestID, team.ID, page, size)
		if err != nil {
			return err
		}
		// 总完成数与待处理数分开统计,不再把 pending/running 宣称为已打完。
		pending, err = tx.CountBattleReplayPendingForTeam(ctx, organizerTenantID, contestID, team.ID)
		if err != nil {
			return err
		}
		total, err = tx.CountBattleReplayCompletedForTeam(ctx, organizerTenantID, contestID, team.ID)
		if err != nil {
			return err
		}
		checkpoint, err = tx.GetBattleReplayCheckpointForTeam(ctx, organizerTenantID, contestID, team.ID, page, size)
		if err != nil {
			return err
		}
		return nil
	}); err != nil {
		return BattleReplayWindowDTO{}, err
	}

	out := BattleReplayWindowDTO{
		List:  make([]BattleReplayWindowItemDTO, 0, len(rows)),
		Total: total, Page: page, Size: size, Pending: pending,
		Checkpoint: BattleReplayCheckpointDTO(checkpoint),
	}
	for _, row := range rows {
		out.List = append(out.List, BattleReplayWindowItemDTO{
			Match: battleMatchDTOFromModel(row.Match), Sequence: row.SequenceNo, MySide: row.MySide,
			Entry: BattleReplayEntryDTO{ID: ids.ID(row.EntryID), Role: row.EntryRole, VersionNo: row.EntryVersion, SubmittedAt: row.EntryAt},
		})
	}
	return out, nil
}

// IssueBattleReplayDownloadGrant 为已授权队伍成员签发回放归档的一次性取件授权。
func (s *Service) IssueBattleReplayDownloadGrant(ctx context.Context, matchID int64) (BattleReplayDownloadGrantDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return BattleReplayDownloadGrantDTO{}, err
	}
	organizerTenantID, err := s.resolveBattleMatchTenant(ctx, matchID)
	if err != nil {
		return BattleReplayDownloadGrantDTO{}, err
	}
	match, err := s.authorizedBattleReplay(ctx, organizerTenantID, id.TenantID, id.AccountID, matchID)
	if err != nil {
		return BattleReplayDownloadGrantDTO{}, err
	}
	ref, err := storage.ParseObjectRef(match.ReplayRef)
	if err != nil {
		return BattleReplayDownloadGrantDTO{}, apperr.ErrContestReplayUnavailable.WithCause(err)
	}
	prefix, err := storage.ObjectKey(organizerTenantID, "contest", "replay", ids.Format(match.ID))
	if err != nil {
		return BattleReplayDownloadGrantDTO{}, apperr.ErrContestReplayUnavailable.WithCause(err)
	}
	if ref.Bucket != s.replayBucket || path.Dir(ref.Key) != prefix || path.Ext(ref.Key) != ".json" {
		return BattleReplayDownloadGrantDTO{}, apperr.ErrContestReplayUnavailable
	}
	token, grant, err := s.files.IssueDownloadGrant(storage.IssueDownloadGrantRequest{
		TenantID: id.TenantID, ResourceTenantID: organizerTenantID, AccountID: id.AccountID, ObjectRef: match.ReplayRef,
		Module: "contest", ResourceType: "replay", ResourceID: ids.Format(match.ID), Mode: storage.DownloadModeDownload,
	})
	if err != nil {
		return BattleReplayDownloadGrantDTO{}, apperr.ErrContestReplayUnavailable.WithCause(err)
	}
	if err := s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumStudent, "contest.battle.replay.download_grant", auditTargetBattleMatch, matchID, map[string]any{"match_id": matchID}); err != nil {
		return BattleReplayDownloadGrantDTO{}, err
	}
	return BattleReplayDownloadGrantDTO{Token: token, Mode: grant.Mode, FileName: path.Base(ref.Key), ExpiresAt: timex.RFC3339OrEmpty(grant.ExpiresAt)}, nil
}

// authorizedBattleReplay 读取回放并复用同一条队伍成员鉴权逻辑。
func (s *Service) authorizedBattleReplay(ctx context.Context, organizerTenantID, memberTenantID, accountID, matchID int64) (BattleMatch, error) {
	var match BattleMatch
	if err := s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		match, err = tx.GetBattleMatch(ctx, organizerTenantID, matchID)
		if err != nil {
			return err
		}
		a, err := tx.GetBattleEntry(ctx, organizerTenantID, match.EntryAID)
		if err != nil {
			return err
		}
		b, err := tx.GetBattleEntry(ctx, organizerTenantID, match.EntryBID)
		if err != nil {
			return err
		}
		teamA, err := tx.GetTeam(ctx, organizerTenantID, a.TeamID)
		if err != nil {
			return err
		}
		teamB, err := tx.GetTeam(ctx, organizerTenantID, b.TeamID)
		if err != nil {
			return err
		}
		if ensureTeamAccess(memberTenantID, accountID, teamA) == nil || ensureTeamAccess(memberTenantID, accountID, teamB) == nil {
			return nil
		}
		return apperr.ErrContestTeamAccessDenied
	}); err != nil {
		return BattleMatch{}, err
	}
	if match.ReplayRef == "" {
		return BattleMatch{}, apperr.ErrContestReplayUnavailable
	}
	return match, nil
}

// RunMatchmakerOnce 执行一次待对局认领和启动,供统一 background runner 调用。
func (s *Service) RunMatchmakerOnce(ctx context.Context) error {
	failures := errors.Join(s.reconcileBattleMatches(ctx), s.reconcileSolveSubmissions(ctx))
	if failures != nil {
		logging.ErrorContext(ctx, "contest judgement reconciliation failed", apperr.AsAppError(failures))
	}
	maxAttempts, ok := intx.Int32(s.cfg.AsyncMaxAttempts)
	if !ok || maxAttempts <= 0 {
		return errors.Join(failures, apperr.ErrContestBattleMatchFailed)
	}
	var exhausted []BattleMatch
	var matches []BattleMatch
	leaseToken, err := pkgcrypto.RandomToken(48)
	if err != nil {
		return errors.Join(failures, apperr.ErrContestBattleMatchFailed.WithCause(err))
	}
	leaseUntil := time.Now().Add(time.Duration(s.cfg.MatchmakerLeaseDurationMs) * time.Millisecond)
	staleBefore := time.Now()
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		exhausted, err = tx.ExhaustUnstartedBattleMatches(ctx, s.cfg.MatchmakerBatchSize, maxAttempts, staleBefore)
		if err != nil {
			return err
		}
		matches, err = tx.ClaimPendingBattleMatches(ctx, s.cfg.MatchmakerBatchSize, maxAttempts, staleBefore, leaseUntil, leaseToken)
		return err
	}); err != nil {
		return errors.Join(failures, err)
	}
	for _, match := range exhausted {
		if err := s.finalizeBattleMatch(ctx, match); err != nil {
			wrapped := apperr.ErrContestSandboxUnavailable.WithCause(err)
			logging.ErrorContext(ctx, "battle match exhausted resource cleanup failed", wrapped, slog.Int64("tenant_id", match.TenantID), slog.Int64("match_id", match.ID))
			failures = errors.Join(failures, wrapped)
		}
	}
	for _, match := range matches {
		if err := s.executeBattleMatch(ctx, match); err != nil {
			logging.ErrorContext(ctx, "battle match start failed", apperr.AsAppError(err), slog.Int64("tenant_id", match.TenantID), slog.Int64("match_id", match.ID))
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

// reconcileBattleMatches 补偿尚未结算和终态交付未完成的对局,仍只通过 M3 contract 读取判题结果。
func (s *Service) reconcileBattleMatches(ctx context.Context) error {
	if s.cfg.MatchmakerBatchSize <= 0 {
		return apperr.ErrContestBattleMatchFailed
	}
	matchedBefore := timex.Now()
	afterID := int64(0)
	var failures error
	for {
		var matches []BattleMatch
		if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
			var err error
			matches, err = tx.ListBattleMatchesToReconcile(ctx, s.cfg.MatchmakerBatchSize, afterID, matchedBefore)
			return err
		}); err != nil {
			return errors.Join(failures, err)
		}
		for _, match := range matches {
			afterID = match.ID
			if err := s.reconcileBattleMatch(ctx, match); err != nil {
				logging.ErrorContext(ctx, "battle match terminal reconciliation item failed", apperr.AsAppError(err), slog.Int64("tenant_id", match.TenantID), slog.Int64("match_id", match.ID), slog.String("judge_task_ref", match.JudgeTaskRef))
				failures = errors.Join(failures, err)
			}
		}
		if len(matches) < s.cfg.MatchmakerBatchSize {
			return failures
		}
	}
}

// reconcileBattleMatch 根据 M3 任务终态幂等结算对局,避免 NATS 短暂失败后对局永久停留在 running。
func (s *Service) reconcileBattleMatch(ctx context.Context, match BattleMatch) error {
	if match.Status == BattleMatchStatusDone || match.Status == BattleMatchStatusFailed || match.Status == BattleMatchStatusReplayed {
		return s.finalizeBattleMatch(ctx, match)
	}
	taskID, ok := ids.Parse(strings.TrimSpace(match.JudgeTaskRef))
	if !ok {
		return apperr.ErrContestBattleMatchFailed.WithCause(fmt.Errorf("对局判题任务引用不是规范雪花 ID: %q", match.JudgeTaskRef))
	}
	if taskID <= 0 {
		return apperr.ErrContestBattleMatchFailed.WithCause(fmt.Errorf("invalid judge_task_ref %q", match.JudgeTaskRef))
	}
	task, err := s.judge.GetJudgeTask(ctx, match.TenantID, taskID)
	if err != nil {
		return apperr.ErrContestJudgeUnavailable.WithCause(err)
	}
	switch task.Status {
	case contracts.JudgeTaskStatusDone:
		return s.HandleBattleJudgeCompleted(ctx, contracts.JudgeCompletedEvent{TenantID: match.TenantID, TaskID: taskID, SourceRef: match.SourceRef, Status: task.Status, Score: task.Result.Score, Passed: task.Result.Passed, FinishedAt: timex.Now()})
	case contracts.JudgeTaskStatusFailed, contracts.JudgeTaskStatusCanceled:
		return s.HandleBattleJudgeFailed(ctx, contracts.JudgeFailedEvent{TenantID: match.TenantID, TaskID: taskID, SourceRef: match.SourceRef, Reason: "judge_terminal_state", FailedAt: timex.Now()})
	default:
		return nil
	}
}

// executeBattleMatch 在启动期间续租，失去租约不触碰新 worker 的状态或资源。
func (s *Service) executeBattleMatch(ctx context.Context, match BattleMatch) error {
	leaseDuration := time.Duration(s.cfg.MatchmakerLeaseDurationMs) * time.Millisecond
	if leaseDuration < 3*time.Second {
		return apperr.ErrContestBattleMatchFailed
	}
	started, lost, err := background.WithRenewal(ctx, leaseDuration, func(ctx context.Context) (bool, error) {
		return s.renewBattleMatchStartLease(ctx, match, leaseDuration)
	}, func(ctx context.Context) error {
		return s.executeBattleMatchWithLease(ctx, match)
	})
	if !started {
		if err != nil {
			return apperr.ErrContestBattleMatchFailed.WithCause(err)
		}
		slog.Default().LogAttrs(ctx, slog.LevelWarn, "battle match start lease lost before execution", logging.AttrsFromContext(ctx, slog.Int64("tenant_id", match.TenantID), slog.Int64("match_id", match.ID))...)
		return nil
	}
	if cleanupRequired, ok := errors.AsType[*battleStartTerminalCleanupError](err); ok {
		if cleanupErr := s.finalizeFailedBattleStart(ctx, match); cleanupErr != nil {
			return errors.Join(cleanupRequired.cause, cleanupErr)
		}
		return cleanupRequired.cause
	}
	if lost {
		logging.ErrorContext(ctx, "battle match start lease renewal failed", err, slog.Int64("tenant_id", match.TenantID), slog.Int64("match_id", match.ID))
		return nil
	}
	return err
}

// renewBattleMatchStartLease 仅允许当前持有者延长仍有效的对局启动租约。
func (s *Service) renewBattleMatchStartLease(ctx context.Context, match BattleMatch, leaseDuration time.Duration) (bool, error) {
	var renewed bool
	err := s.store.TenantTx(ctx, match.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		renewed, err = tx.RenewBattleMatchStartLease(ctx, match.TenantID, match.ID, match.LeaseToken, timex.Now().Add(leaseDuration))
		return err
	})
	return renewed, err
}

// executeBattleMatchWithLease 创建对局沙箱并提交 M3 判题任务,调用方必须持有启动租约。
func (s *Service) executeBattleMatchWithLease(ctx context.Context, match BattleMatch) error {
	var contest Contest
	var problem ContestProblem
	var entryA BattleEntry
	var entryB BattleEntry
	if err := s.store.TenantTx(ctx, match.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		contest, err = tx.GetContest(ctx, match.TenantID, match.ContestID)
		if err != nil {
			return err
		}
		problem, err = tx.GetContestProblem(ctx, match.TenantID, match.ContestID, match.ProblemSeq)
		if err != nil {
			return err
		}
		entryA, err = tx.GetBattleEntry(ctx, match.TenantID, match.EntryAID)
		if err != nil {
			return err
		}
		entryB, err = tx.GetBattleEntry(ctx, match.TenantID, match.EntryBID)
		return err
	}); err != nil {
		return err
	}
	if contest.SafetyPaused {
		releaseErr := s.store.TenantTx(ctx, match.TenantID, func(ctx context.Context, tx TxStore) error {
			_, err := tx.ReleaseBattleMatchStartLease(ctx, match.TenantID, match.ID, match.LeaseToken)
			return err
		})
		return releaseErr
	}
	snapshot, err := compositionFromProblem(problem, contracts.SandboxAccessContestBattle)
	if err != nil {
		if marked, failErr := s.markBattleFailed(ctx, match); failErr != nil {
			return apperr.ErrContestBattleMatchFailed.WithCause(fmt.Errorf("对局配置无效: %w; 标记对局失败也失败: %w", err, failErr))
		} else if !marked {
			return nil
		}
		return &battleStartTerminalCleanupError{cause: err}
	}
	info, err := s.sandbox.CreateSandbox(ctx, contracts.SandboxCreateRequest{TenantID: match.TenantID, CompositionSnapshot: snapshot, InitCodeRef: snapshot.Spec.InitCodeRef, InitScriptRef: snapshot.Spec.InitScriptRef, OwnerAccountID: contest.OrganizerID, SourceRef: match.SourceRef, ScopeRef: match.ScopeRef, KeepAlive: false, SnapshotEnabled: false})
	if err != nil {
		if marked, failErr := s.markBattleFailed(ctx, match); failErr != nil {
			return apperr.ErrContestBattleMatchFailed.WithCause(fmt.Errorf("创建对局沙箱失败: %w; 标记对局失败也失败: %w", err, failErr))
		} else if !marked {
			return nil
		}
		return &battleStartTerminalCleanupError{cause: apperr.ErrContestSandboxUnavailable.WithCause(err)}
	}
	if err := s.prepareBattleSandbox(ctx, match, info.SandboxID, entryA, entryB); err != nil {
		marked, failErr := s.markBattleFailed(ctx, match)
		if failErr != nil {
			return apperr.ErrContestBattleMatchFailed.WithCause(fmt.Errorf("准备对局沙箱失败: %w; 标记对局失败也失败: %w", err, failErr))
		}
		if !marked {
			return nil
		}
		return &battleStartTerminalCleanupError{cause: apperr.ErrContestSandboxUnavailable.WithCause(err)}
	}
	sandboxRef := ids.Format(info.SandboxID)
	_, err = s.judge.SubmitBoundJudgeTask(ctx, contracts.JudgeSubmitRequest{
		TenantID: match.TenantID, ItemCode: problem.ItemCode, ItemVersion: problem.ItemVersion,
		SubmitterTenantID: match.TenantID, SubmitterID: contest.OrganizerID,
		SourceRef: match.SourceRef, SourceOwnerID: contest.OrganizerID, SourceScope: "contest",
		SandboxMode: contracts.JudgeSandboxModeReuse, TargetSandboxRef: sandboxRef,
		SandboxSourceRef: match.SourceRef, SandboxCompositionDigest: snapshot.Digest, RequiresOutcome: problem.BattleRule == BattleRuleGame, Priority: 9,
	}, func(ctx context.Context, task contracts.JudgeTaskInfo) error {
		return s.store.JoinTenantTx(ctx, match.TenantID, func(ctx context.Context, tx TxStore) error {
			_, started, err := tx.StartBattleMatch(ctx, match.TenantID, match.ID, sandboxRef, ids.Format(task.TaskID), match.LeaseToken)
			if err != nil {
				return err
			}
			if !started {
				return errBattleStartLeaseLost
			}
			return nil
		})
	})
	// A wrapped lease loss also carries a transaction failure and must surface.
	if err == nil || err == errBattleStartLeaseLost {
		return nil
	}
	// The scanner uses the persisted binding to choose reconciliation or lease recovery.
	return apperr.ErrContestBattleMatchFailed.WithCause(err)
}

// prepareBattleSandbox 等待对局沙箱就绪后恢复双方参战物到工作区。
func (s *Service) prepareBattleSandbox(ctx context.Context, match BattleMatch, sandboxID int64, entryA, entryB BattleEntry) error {
	dirA, dirB, err := battleArtifactDirectories(entryA.Role, entryB.Role)
	if err != nil {
		return err
	}
	if err := s.waitSandboxReady(ctx, match.TenantID, sandboxID); err != nil {
		return err
	}
	for _, item := range []struct {
		entry BattleEntry
		dir   string
	}{
		{entry: entryA, dir: dirA},
		{entry: entryB, dir: dirB},
	} {
		if err := s.sandbox.RestoreSandboxArchive(ctx, contracts.SandboxArchiveRestoreRequest{TenantID: match.TenantID, SandboxID: sandboxID, SourceRef: match.SourceRef, ObjectRef: item.entry.ArtifactRef, ExpectedHash: item.entry.ArtifactHash, TargetDir: item.dir}); err != nil {
			return err
		}
	}
	return nil
}

// battleArtifactDirectories 将攻守角色映射到固定执行目录,博弈策略保持对阵顺序。
func battleArtifactDirectories(roleA, roleB int16) (string, string, error) {
	switch {
	case roleA == BattleRoleAttack && roleB == BattleRoleDefense:
		return "battle/attack", "battle/defense", nil
	case roleA == BattleRoleDefense && roleB == BattleRoleAttack:
		return "battle/defense", "battle/attack", nil
	case roleA == BattleRoleStrategy && roleB == BattleRoleStrategy:
		return "battle/entry_a", "battle/entry_b", nil
	default:
		return "", "", apperr.ErrContestBattleEntryInvalid
	}
}

// HandleBattleJudgeCompleted 消费 M3 判题完成事件并结算对局。
func (s *Service) HandleBattleJudgeCompleted(ctx context.Context, event contracts.JudgeCompletedEvent) error {
	if event.TenantID <= 0 || event.TaskID <= 0 || !validContestSourceRef(event.SourceRef) {
		return apperr.ErrContestEventPayloadInvalid
	}
	task, err := s.judge.GetJudgeTask(ctx, event.TenantID, event.TaskID)
	if err != nil {
		return apperr.ErrContestJudgeUnavailable.WithCause(err)
	}
	if task.SourceRef != event.SourceRef {
		return apperr.ErrContestEventSourceMismatch
	}
	if task.Status != contracts.JudgeTaskStatusDone {
		return apperr.ErrContestBattleMatchFailed
	}
	var preflightPaused bool
	if err := s.store.TenantTx(ctx, event.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.LockBattleMatchByJudgeTask(ctx, event.TenantID, ids.Format(event.TaskID))
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.ErrContestBattleMatchNotFound
			}
			return err
		}
		if current.SourceRef != event.SourceRef {
			return apperr.ErrContestEventSourceMismatch
		}
		contest, err := tx.GetContest(ctx, event.TenantID, current.ContestID)
		if err != nil {
			return err
		}
		preflightPaused = current.Status == BattleMatchStatusReplayed || contest.SafetyPaused
		return nil
	}); err != nil {
		return err
	}
	if preflightPaused {
		return nil
	}
	candidateRef, err := s.prepareBattleReplay(ctx, event.TenantID, event.TaskID, task.Result, event.SourceRef)
	if err != nil {
		return err
	}
	var match BattleMatch
	adopted := false
	deferredBySafetyPause := false
	err = s.store.TenantTx(ctx, event.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.LockBattleMatchByJudgeTask(ctx, event.TenantID, ids.Format(event.TaskID))
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.ErrContestBattleMatchNotFound
			}
			return err
		}
		if current.SourceRef != event.SourceRef {
			return apperr.ErrContestEventSourceMismatch
		}
		contest, err := tx.GetContest(ctx, event.TenantID, current.ContestID)
		if err != nil {
			return err
		}
		if current.Status == BattleMatchStatusReplayed || contest.SafetyPaused {
			match = current
			deferredBySafetyPause = true
			return nil
		}
		if current.Status == BattleMatchStatusDone && current.ReplayRef != "" {
			match = current
			return nil
		}
		if current.Status != BattleMatchStatusRunning || candidateRef == "" {
			return apperr.ErrContestBattleMatchFailed
		}
		problem, err := tx.GetContestProblem(ctx, event.TenantID, current.ContestID, current.ProblemSeq)
		if err != nil {
			return err
		}
		a, err := tx.GetBattleEntry(ctx, event.TenantID, current.EntryAID)
		if err != nil {
			return err
		}
		b, err := tx.GetBattleEntry(ctx, event.TenantID, current.EntryBID)
		if err != nil {
			return err
		}
		result, err := battleResultFromTask(task.Result, problem.BattleRule, a.Role, b.Role)
		if err != nil {
			return err
		}
		ratingA, err := s.battleRatingForTeam(ctx, tx, event.TenantID, current.ContestID, a.TeamID)
		if err != nil {
			return err
		}
		ratingB, err := s.battleRatingForTeam(ctx, tx, event.TenantID, current.ContestID, b.TeamID)
		if err != nil {
			return err
		}
		deltaA, deltaB := battleScoreDelta(result, ratingA, ratingB, s.cfg.BattleELOKFactor)
		current.Result = result
		current.ScoreDelta = &BattleScoreDelta{TeamAID: a.TeamID, TeamBID: b.TeamID, RatingABefore: ratingA, RatingBBefore: ratingB, RatingAAfter: ratingA + deltaA, RatingBAfter: ratingB + deltaB, DeltaA: deltaA, DeltaB: deltaB, KFactor: s.cfg.BattleELOKFactor, Result: result}
		current.ReplayRef = candidateRef
		match, err = tx.FinishBattleMatch(ctx, current)
		if err != nil {
			return err
		}
		if err := tx.SetBattleRating(ctx, BattleRating{TenantID: event.TenantID, ContestID: current.ContestID, TeamID: a.TeamID, Score: ratingA + deltaA}); err != nil {
			return err
		}
		if err := tx.SetBattleRating(ctx, BattleRating{TenantID: event.TenantID, ContestID: current.ContestID, TeamID: b.TeamID, Score: ratingB + deltaB}); err != nil {
			return err
		}
		if err := tx.MarkLeaderboardPending(ctx, event.TenantID, current.ContestID); err != nil {
			return err
		}
		adopted = true
		return nil
	})
	if candidateRef != "" && (!adopted || err != nil) {
		uncertain := adopted && errors.Is(err, db.ErrCommitOutcomeUnknown)
		err = storage.CompensateUpload(ctx, s.cleanupTimeout, err, uncertain, func(ctx context.Context) error {
			return s.deleteBattleReplay(ctx, candidateRef)
		})
	}
	if err != nil {
		return err
	}
	if deferredBySafetyPause {
		return nil
	}
	return s.finalizeBattleMatch(ctx, match)
}

// HandleBattleJudgeFailed 消费 M3 判题失败事件并标记对局失败。
func (s *Service) HandleBattleJudgeFailed(ctx context.Context, event contracts.JudgeFailedEvent) error {
	if event.TenantID <= 0 || event.TaskID <= 0 || !validContestSourceRef(event.SourceRef) {
		return apperr.ErrContestEventPayloadInvalid
	}
	var match BattleMatch
	deferredBySafetyPause := false
	if err := s.store.TenantTx(ctx, event.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.LockBattleMatchByJudgeTask(ctx, event.TenantID, ids.Format(event.TaskID))
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.ErrContestBattleMatchNotFound
			}
			return err
		}
		if current.SourceRef != event.SourceRef {
			return apperr.ErrContestEventSourceMismatch
		}
		contest, err := tx.GetContest(ctx, event.TenantID, current.ContestID)
		if err != nil {
			return err
		}
		if current.Status == BattleMatchStatusReplayed || contest.SafetyPaused {
			match = current
			deferredBySafetyPause = true
			return nil
		}
		if current.Status == BattleMatchStatusFailed {
			match = current
			return nil
		}
		if current.Status != BattleMatchStatusRunning {
			return apperr.ErrContestBattleMatchFailed
		}
		match, err = tx.FailBattleMatchByJudgeTask(ctx, event.TenantID, current.ID, ids.Format(event.TaskID))
		return err
	}); err != nil {
		return err
	}
	if deferredBySafetyPause {
		return nil
	}
	logging.ErrorContext(ctx, "battle match judge failed", errors.New(event.Reason), slog.Int64("tenant_id", match.TenantID), slog.Int64("match_id", match.ID), slog.Int64("judge_task_id", event.TaskID))
	return s.finalizeBattleMatch(ctx, match)
}

// battleRatingForTeam 读取队伍当前 ELO,首次参战时使用统一配置的初始分。
func (s *Service) battleRatingForTeam(ctx context.Context, tx TxStore, tenantID, contestID, teamID int64) (float64, error) {
	score, err := tx.GetBattleRating(ctx, tenantID, contestID, teamID)
	if err != nil {
		if db.IsNoRows(err) {
			return s.cfg.BattleELOInitialScore, nil
		}
		return 0, err
	}
	return score, nil
}

// markBattleFailed 标记对局启动失败;false 表示租约已失效,调用方不得再回收共享 source_ref 资源。
func (s *Service) markBattleFailed(ctx context.Context, match BattleMatch) (bool, error) {
	cleanupCtx, cancel := s.battleStartCleanupContext(ctx)
	defer cancel()
	marked := false
	err := s.store.TenantTx(cleanupCtx, match.TenantID, func(ctx context.Context, tx TxStore) error {
		_, changed, err := tx.FailBattleMatchStart(ctx, match.TenantID, match.ID, match.LeaseToken)
		marked = changed
		return err
	})
	return marked, err
}

// finalizeFailedBattleStart 让失败的启动 worker 释放启动租约后，经终态交付租约统一回收作用域。
func (s *Service) finalizeFailedBattleStart(ctx context.Context, match BattleMatch) error {
	cleanupCtx, cancel := s.battleStartCleanupContext(ctx)
	defer cancel()
	var current BattleMatch
	if err := s.store.TenantTx(cleanupCtx, match.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		current, err = tx.GetBattleMatch(ctx, match.TenantID, match.ID)
		return err
	}); err != nil {
		return apperr.ErrContestBattleMatchFailed.WithCause(err)
	}
	if current.Status != BattleMatchStatusDone && current.Status != BattleMatchStatusFailed && current.Status != BattleMatchStatusReplayed {
		return nil
	}
	return s.finalizeBattleMatch(cleanupCtx, current)
}

func (s *Service) battleStartCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	leaseDuration := time.Duration(s.cfg.MatchmakerLeaseDurationMs) * time.Millisecond
	return context.WithTimeout(context.WithoutCancel(ctx), leaseDuration)
}

// battleRolesCompatible 判断两份参战物是否可组成对局。
func battleRolesCompatible(rule, a, b int16) bool {
	if rule == BattleRuleGame {
		return a == BattleRoleStrategy && b == BattleRoleStrategy
	}
	return (a == BattleRoleAttack && b == BattleRoleDefense) || (a == BattleRoleDefense && b == BattleRoleAttack)
}

// battleResultFromTask 从判题结果和对抗规则提取胜负,攻防型按断言是否攻破映射到攻击/防守角色。
func battleResultFromTask(result contracts.JudgeTaskResult, rule, roleA, roleB int16) (int16, error) {
	if rule == BattleRuleAttackDefense {
		for _, detail := range result.Details {
			if detail.Outcome != "" {
				return 0, apperr.ErrContestBattleMatchFailed
			}
		}
		if roleA == BattleRoleAttack && roleB == BattleRoleDefense {
			if result.Passed {
				return BattleResultAWin, nil
			}
			return BattleResultBWin, nil
		}
		if roleA == BattleRoleDefense && roleB == BattleRoleAttack {
			if result.Passed {
				return BattleResultBWin, nil
			}
			return BattleResultAWin, nil
		}
		return 0, apperr.ErrContestBattleMatchFailed
	}
	if rule == BattleRuleGame && roleA == BattleRoleStrategy && roleB == BattleRoleStrategy && result.Passed {
		var outcome contracts.JudgeOutcome
		for _, detail := range result.Details {
			if !detail.Passed {
				return 0, apperr.ErrContestBattleMatchFailed
			}
			if detail.Outcome != "" {
				if outcome != "" || !detail.Outcome.Valid() {
					return 0, apperr.ErrContestBattleMatchFailed
				}
				outcome = detail.Outcome
			}
		}
		switch outcome {
		case contracts.JudgeOutcomeAWin:
			return BattleResultAWin, nil
		case contracts.JudgeOutcomeBWin:
			return BattleResultBWin, nil
		case contracts.JudgeOutcomeDraw:
			return BattleResultDraw, nil
		}
	}
	return 0, apperr.ErrContestBattleMatchFailed
}

// battleScoreDelta 按标准 ELO 公式计算双方积分增量。
func battleScoreDelta(result int16, ratingA, ratingB, kFactor float64) (float64, float64) {
	expectedA := 1 / (1 + math.Pow(10, (ratingB-ratingA)/400))
	actualA := 0.5
	switch result {
	case BattleResultAWin:
		actualA = 1
	case BattleResultBWin:
		actualA = 0
	}
	deltaA := kFactor * (actualA - expectedA)
	return deltaA, -deltaA
}
