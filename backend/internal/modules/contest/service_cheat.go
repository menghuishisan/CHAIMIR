package contest

import (
	"chaimir/internal/platform/tenant"
	"context"
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pagex"
)

// CreateCheatRecord 创建教师确认后的违规处理记录。
func (s *Service) CreateCheatRecord(ctx context.Context, contestID int64, req CheatRecordRequest) (CheatRecordDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return CheatRecordDTO{}, err
	}
	req, err = validateCheatRequest(req)
	if err != nil {
		return CheatRecordDTO{}, err
	}
	item := CheatRecord{ID: s.ids.Generate(), TenantID: id.TenantID, ContestID: contestID, TeamID: req.TeamID.Int64(), Type: req.Type, Evidence: req.Evidence, Action: req.Action, OperatorID: id.AccountID}
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		contest, err := s.lockContestForManage(ctx, tx, id.TenantID, id.AccountID, contestID)
		if err != nil {
			return err
		}
		if err := validateCheatReviewContestStatus(contest.Status); err != nil {
			return err
		}
		team, err := tx.GetTeam(ctx, id.TenantID, req.TeamID.Int64())
		if err != nil {
			return err
		}
		if team.ContestID != contestID {
			return apperr.ErrContestCheatInvalid
		}
		item, err = tx.CreateCheatRecord(ctx, item)
		if err != nil {
			return err
		}
		if item.Action == CheatActionPenalty && contest.Mode == ContestModeBattle {
			penalty, _ := jsonx.Float64FromAnyOK(item.Evidence["penalty_score"])
			if err := s.applyBattlePenalty(ctx, tx, id.TenantID, contestID, item.TeamID, penalty); err != nil {
				return err
			}
		}
		if item.Action == CheatActionPenalty || item.Action == CheatActionDisqualify {
			if err := tx.MarkLeaderboardPending(ctx, id.TenantID, contestID); err != nil {
				return err
			}
		}
		return s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "contest.cheat.record", auditTargetCheatRecord, item.ID, map[string]any{"contest_id": contestID, "team_id": req.TeamID})
	}); err != nil {
		return CheatRecordDTO{}, err
	}
	return cheatDTOFromModel(item), nil
}

// ListCheatRecords 查询教师可见的违规处理记录分页。
func (s *Service) ListCheatRecords(ctx context.Context, contestID int64, page, size int) ([]CheatRecordDTO, int64, int, int, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, 0, page, size, err
	}
	page, size = pagex.Normalize(page, size)
	var items []CheatRecord
	var total int64
	var names map[int64]string
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if _, err := s.loadContestForManage(ctx, tx, id.TenantID, id.AccountID, contestID); err != nil {
			return err
		}
		items, total, err = tx.ListCheatRecords(ctx, id.TenantID, contestID, page, size)
		if err != nil {
			return err
		}
		// 记录只存 team_id:按当前页一次取队名,列表直接写出处理的是哪支队伍
		teamIDs := make([]int64, 0, len(items))
		for _, item := range items {
			teamIDs = append(teamIDs, item.TeamID)
		}
		names, err = tx.TeamNames(ctx, id.TenantID, contestID, teamIDs)
		return err
	}); err != nil {
		return nil, 0, page, size, err
	}
	out := make([]CheatRecordDTO, 0, len(items))
	for _, item := range items {
		record := cheatDTOFromModel(item)
		record.TeamName = names[item.TeamID]
		out = append(out, record)
	}
	return out, total, page, size, nil
}

// ListCheatSuspects 按 M3 指纹服务读取疑似相似提交线索。
func (s *Service) ListCheatSuspects(ctx context.Context, contestID int64, problemSeq int32, codeHash, excludeSourceRef string, threshold float64) ([]CheatSuspectDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, err
	}
	codeHash = strings.TrimSpace(codeHash)
	excludeSourceRef = strings.TrimSpace(excludeSourceRef)
	var problem ContestProblem
	var sourceRefs []string
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		contest, err := s.loadContestForManage(ctx, tx, id.TenantID, id.AccountID, contestID)
		if err != nil {
			return err
		}
		if err := validateCheatReviewContestStatus(contest.Status); err != nil {
			return err
		}
		problem, err = tx.GetContestProblem(ctx, id.TenantID, contestID, problemSeq)
		if err != nil {
			return err
		}
		if problem.ContestID != contestID {
			return apperr.ErrContestCheatInvalid
		}
		sourceRefs, err = tx.ListSolveSubmissionSourceRefs(ctx, id.TenantID, contestID, problemSeq)
		return err
	}); err != nil {
		return nil, err
	}
	if len(sourceRefs) == 0 {
		return []CheatSuspectDTO{}, nil
	}
	matches, err := s.fingerprint.FindSimilarity(ctx, contracts.FingerprintSimilarityRequest{TenantID: id.TenantID, ProblemRef: fmt.Sprintf("%s:%s", problem.ItemCode, problem.ItemVersion), SourceRefs: sourceRefs, CodeHash: codeHash, ExcludeSourceRef: excludeSourceRef, Threshold: threshold})
	if err != nil {
		return nil, err
	}
	out := make([]CheatSuspectDTO, 0, len(matches))
	for _, item := range matches {
		out = append(out, CheatSuspectDTO{SourceRef: item.SourceRef, SubmitterID: ids.ID(item.SubmitterID), Score: item.Score, CodeHash: item.CodeHash})
	}
	return out, nil
}

// applyBattlePenalty 在赛事锁内对当前 ELO 扣分，罚分已在请求边界校验。
func (s *Service) applyBattlePenalty(ctx context.Context, tx TxStore, tenantID, contestID, teamID int64, penalty float64) error {
	score, err := s.battleRatingForTeam(ctx, tx, tenantID, contestID, teamID)
	if err != nil {
		return err
	}
	return tx.SetBattleRating(ctx, BattleRating{TenantID: tenantID, ContestID: contestID, TeamID: teamID, Score: max(score-penalty, 0)})
}
