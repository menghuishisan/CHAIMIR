// contest service_contract 文件实现 M8 对聚合层开放的只读契约。
package contest

import (
	"context"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/tenant"
)

// AuthorizeLeaderboardSubscription 只授予当前队员指定已发布赛事的榜单订阅权。
func (s *Service) AuthorizeLeaderboardSubscription(ctx context.Context, organizerTenantID, contestID int64) error {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return err
	}
	if organizerTenantID <= 0 || contestID <= 0 {
		return apperr.ErrContestNotFound
	}
	if err := s.roles.RequireTenantModules(ctx, id.TenantID, contracts.TenantModuleContest); err != nil {
		return err
	}
	return s.store.TenantTx(ctx, organizerTenantID, func(ctx context.Context, tx TxStore) error {
		item, err := tx.GetContest(ctx, organizerTenantID, contestID)
		if err != nil {
			return err
		}
		if item.Status < ContestStatusSignup || item.Status > ContestStatusArchived {
			return apperr.ErrContestNotFound
		}
		_, err = tx.GetTeamForAccount(ctx, organizerTenantID, contestID, id.TenantID, id.AccountID)
		return err
	})
}

// Stats 读取租户级竞赛统计,供 M9 学校看板聚合。
func (s *Service) Stats(ctx context.Context, tenantID int64) (contracts.ContestStats, error) {
	var stats ContestStatsSnapshot
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		stats, err = tx.Stats(ctx, tenantID)
		return err
	}); err != nil {
		return contracts.ContestStats{}, err
	}
	return contracts.ContestStats{TenantID: tenantID, ContestCount: stats.ContestCount, ActiveContestCount: stats.ActiveContestCount, ParticipantCount: stats.ParticipantCount}, nil
}

// listStudentAchievements 读取学生个人战绩摘要。
func (s *Service) listStudentAchievements(ctx context.Context, tenantID, studentID int64) ([]ContestAchievementDTO, error) {
	records, err := s.studentContestRecords(ctx, tenantID, studentID, false)
	if err != nil {
		return nil, err
	}
	out := make([]ContestAchievementDTO, 0, len(records))
	for _, item := range records {
		out = append(out, contestAchievementDTOFromRecord(tenantID, studentID, item))
	}
	return out, nil
}

// ListMyContestRecords 读取当前学生自己的竞赛战绩。
func (s *Service) ListMyContestRecords(ctx context.Context) ([]ContestRecordDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, err
	}
	records, err := s.studentContestRecords(ctx, id.TenantID, id.AccountID, true)
	if err != nil {
		return nil, err
	}
	out := make([]ContestRecordDTO, 0, len(records))
	for _, item := range records {
		out = append(out, ContestRecordDTO{ContestID: ids.ID(item.ContestID), TeamID: ids.ID(item.TeamID), Score: item.Score, Rank: item.Rank, SolvedCount: item.SolvedCount, LastSolveAt: item.LastSolveAt, ContestName: item.ContestName, ContestStatus: item.ContestStatus})
	}
	return out, nil
}

// 学生本人可聚合跨校参赛记录，校内成就保持调用方的租户范围。
func (s *Service) studentContestRecords(ctx context.Context, tenantID, studentID int64, crossSchool bool) ([]StudentContestRecord, error) {
	var records []StudentContestRecord
	load := func(ctx context.Context, tx TxStore) error {
		var err error
		records, err = tx.ListStudentContestRecords(ctx, tenantID, studentID)
		return err
	}
	if crossSchool {
		if err := s.store.PrivilegedTx(ctx, load); err != nil {
			return nil, err
		}
	} else if err := s.store.TenantTx(ctx, tenantID, load); err != nil {
		return nil, err
	}
	for i := range records {
		record := &records[i]
		if record.ContestStatus != ContestStatusFrozen {
			continue
		}
		organizer := tenantID
		if crossSchool {
			var err error
			organizer, err = s.resolvePublishedContestTenant(ctx, record.ContestID)
			if err != nil {
				return nil, err
			}
		}
		if err := s.store.TenantTx(ctx, organizer, func(ctx context.Context, tx TxStore) error {
			team, err := tx.GetTeamForAccount(ctx, organizer, record.ContestID, tenantID, studentID)
			if err != nil {
				return err
			}
			if team.ID != record.TeamID {
				return apperr.ErrContestTeamAccessDenied
			}
			snapshot, err := tx.GetLadderSnapshot(ctx, organizer, record.ContestID, ContestStatusFrozen)
			if err != nil {
				return err
			}
			record.applyFrozenRanking(snapshot.Ranking)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return records, nil
}
