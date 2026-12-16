package content

import (
	"context"
	"maps"
	"slices"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
)

// ResolveContentReferences 将确切版本批量解析为同租户内容编号。
func (s *Service) ResolveContentReferences(ctx context.Context, tenantID int64, refs []contracts.ContentItemRef) (map[contracts.ContentItemRef]int64, error) {
	if tenantID <= 0 {
		return nil, apperr.ErrContentQueryInvalid
	}
	unique := make([]contracts.ContentItemRef, 0, len(refs))
	seen := make(map[contracts.ContentItemRef]bool, len(refs))
	for _, ref := range refs {
		if !seen[ref] {
			seen[ref] = true
			unique = append(unique, ref)
		}
	}
	out := make(map[contracts.ContentItemRef]int64, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	err := s.store.TenantReadTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		for batch := range slices.Chunk(unique, 200) {
			loaded, err := tx.ResolveReferenceIDs(ctx, tenantID, batch)
			if err != nil {
				return err
			}
			maps.Copy(out, loaded)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) != len(unique) {
		return nil, apperr.ErrContentNotFound
	}
	return out, nil
}

// ReadContentReferences 从编号批量恢复同租户稳定版本引用。
func (s *Service) ReadContentReferences(ctx context.Context, tenantID int64, ids []int64) (map[int64]contracts.ContentItemRef, error) {
	if tenantID <= 0 {
		return nil, apperr.ErrContentQueryInvalid
	}
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	out := make(map[int64]contracts.ContentItemRef, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	err := s.store.TenantReadTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		for batch := range slices.Chunk(unique, 200) {
			loaded, err := tx.ReadReferenceNames(ctx, tenantID, batch)
			if err != nil {
				return err
			}
			maps.Copy(out, loaded)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) != len(unique) {
		return nil, apperr.ErrContentNotFound
	}
	return out, nil
}
