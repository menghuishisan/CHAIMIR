package teaching

import (
	"chaimir/internal/contracts"
	"chaimir/internal/modules/teaching/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
)

func (s *txStore) loadJudgeOutbox(ctx context.Context, row sqlcgen.CreateJudgeOutboxRow) (JudgeOutbox, error) {
	item, err := outboxFromRow(row)
	if err != nil {
		return JudgeOutbox{}, err
	}
	loaded, err := s.loadJudgeOutboxReferences(ctx, []JudgeOutbox{item})
	if err != nil {
		return JudgeOutbox{}, err
	}
	return loaded[0], nil
}

func (s *txStore) loadJudgeOutboxReferences(ctx context.Context, items []JudgeOutbox) ([]JudgeOutbox, error) {
	itemIDs := make(map[int64][]int64)
	submissionIDs := make(map[int64][]int64)
	for _, item := range items {
		itemIDs[item.TenantID] = append(itemIDs[item.TenantID], item.ItemID)
		submissionIDs[item.TenantID] = append(submissionIDs[item.TenantID], item.SubmissionID)
	}
	refs := make(map[int64]map[int64]contracts.ContentItemRef, len(itemIDs))
	inputs := make(map[int64]map[string]any)
	for tenantID, requested := range itemIDs {
		loaded, err := s.references.ReadContentReferences(ctx, tenantID, requested)
		if err != nil {
			return nil, err
		}
		refs[tenantID] = loaded
		if err := s.database.WithTenantReadTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := sqlcgen.New(tx).ListSubmissionJudgeInputs(ctx, sqlcgen.ListSubmissionJudgeInputsParams{TenantID: tenantID, SubmissionIds: submissionIDs[tenantID]})
			if err != nil {
				return err
			}
			for _, row := range rows {
				answers, err := decodeMap(row.Answers)
				if err != nil {
					return err
				}
				inputs[row.ID] = answers
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	for i := range items {
		ref := refs[items[i].TenantID][items[i].ItemID]
		items[i].ItemCode, items[i].ItemVersion = ref.ItemCode, ref.ItemVersion
		answers, ok := inputs[items[i].SubmissionID]
		if !ok {
			return nil, fmt.Errorf("判题输入对应的提交不存在")
		}
		items[i].ExtraInput = map[string]any{}
		if answer, exists := answers[ids.Format(int64(items[i].AssignmentItemSeq))]; exists {
			items[i].ExtraInput["student_answer"] = answer
		}
	}
	return items, nil
}
