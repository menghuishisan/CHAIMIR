package judge

import (
	"context"
	"fmt"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/judge/internal/sqlcgen"

	"github.com/jackc/pgx/v5/pgtype"
)

func judgeComposition(digest pgtype.Text, snapshots map[string]contracts.SandboxCompositionSnapshot) (contracts.SandboxCompositionSnapshot, error) {
	if !digest.Valid {
		return contracts.SandboxCompositionSnapshot{}, nil
	}
	snapshot, ok := snapshots[digest.String]
	if !ok || snapshot.Digest != digest.String || snapshot.Spec.AccessProfile != contracts.SandboxAccessJudgePrivate {
		return contracts.SandboxCompositionSnapshot{}, fmt.Errorf("registered judge composition %q is missing or invalid", digest.String)
	}
	return snapshot, nil
}

func (s *txStore) loadJudger(ctx context.Context, row sqlcgen.Judger) (Judger, error) {
	items, err := s.loadJudgers(ctx, []sqlcgen.Judger{row})
	if err != nil {
		return Judger{}, err
	}
	return items[0], nil
}

func (s *txStore) loadJudgers(ctx context.Context, rows []sqlcgen.Judger) ([]Judger, error) {
	digests := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.CompositionDigest.Valid {
			digests = append(digests, row.CompositionDigest.String)
		}
	}
	var snapshots map[string]contracts.SandboxCompositionSnapshot
	if len(digests) > 0 {
		if s.compositions == nil {
			return nil, fmt.Errorf("judge composition reader is unavailable")
		}
		var err error
		snapshots, err = s.compositions.LoadPlatformSandboxCompositions(ctx, digests)
		if err != nil {
			return nil, err
		}
	}
	out := make([]Judger, 0, len(rows))
	for _, row := range rows {
		snapshot, err := judgeComposition(row.CompositionDigest, snapshots)
		if err != nil {
			return nil, err
		}
		item, err := judgerFromRow(row, snapshot)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

type taskCompositionRef struct {
	tenantID int64
	digest   pgtype.Text
}

func (s *txStore) taskCompositions(ctx context.Context, refs []taskCompositionRef) (map[int64]map[string]contracts.SandboxCompositionSnapshot, error) {
	byTenant := make(map[int64][]string)
	for _, ref := range refs {
		if ref.digest.Valid {
			byTenant[ref.tenantID] = append(byTenant[ref.tenantID], ref.digest.String)
		}
	}
	out := make(map[int64]map[string]contracts.SandboxCompositionSnapshot, len(byTenant))
	for tenantID, digests := range byTenant {
		if s.compositions == nil {
			return nil, fmt.Errorf("judge composition reader is unavailable")
		}
		snapshots, err := s.compositions.LoadSandboxCompositions(ctx, tenantID, digests)
		if err != nil {
			return nil, err
		}
		out[tenantID] = snapshots
	}
	return out, nil
}

func (s *txStore) loadTask(ctx context.Context, row sqlcgen.GetJudgeTaskRow) (JudgeTask, error) {
	items, err := loadTasksFromRows(ctx, s, []sqlcgen.GetJudgeTaskRow{row}, func(row sqlcgen.GetJudgeTaskRow) sqlcgen.GetJudgeTaskRow { return row })
	if err != nil {
		return JudgeTask{}, err
	}
	return items[0], nil
}

func loadTasksFromRows[T any](ctx context.Context, s *txStore, rows []T, normalize func(T) sqlcgen.GetJudgeTaskRow) ([]JudgeTask, error) {
	refs := make([]taskCompositionRef, 0, len(rows))
	for _, raw := range rows {
		row := normalize(raw)
		refs = append(refs, taskCompositionRef{row.TenantID, row.CompositionDigest})
	}
	snapshots, err := s.taskCompositions(ctx, refs)
	if err != nil {
		return nil, err
	}
	out := make([]JudgeTask, 0, len(rows))
	for _, raw := range rows {
		row := normalize(raw)
		snapshot, err := judgeComposition(row.CompositionDigest, snapshots[row.TenantID])
		if err != nil {
			return nil, err
		}
		item, err := taskFromRow(row, snapshot)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (s *txStore) loadTaskInfo(ctx context.Context, row sqlcgen.GetJudgeTaskWithResultRow) (JudgeTaskInfo, error) {
	items, err := s.loadTaskInfos(ctx, []sqlcgen.ListJudgeTasksRow{sqlcgen.ListJudgeTasksRow(row)})
	if err != nil {
		return JudgeTaskInfo{}, err
	}
	return items[0], nil
}

func (s *txStore) loadTaskInfos(ctx context.Context, rows []sqlcgen.ListJudgeTasksRow) ([]JudgeTaskInfo, error) {
	refs := make([]taskCompositionRef, 0, len(rows))
	for _, row := range rows {
		refs = append(refs, taskCompositionRef{row.TenantID, row.CompositionDigest})
	}
	snapshots, err := s.taskCompositions(ctx, refs)
	if err != nil {
		return nil, err
	}
	out := make([]JudgeTaskInfo, 0, len(rows))
	for _, row := range rows {
		snapshot, err := judgeComposition(row.CompositionDigest, snapshots[row.TenantID])
		if err != nil {
			return nil, err
		}
		info, err := taskInfoFromJoined(sqlcgen.GetJudgeTaskWithResultRow(row), snapshot)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}
