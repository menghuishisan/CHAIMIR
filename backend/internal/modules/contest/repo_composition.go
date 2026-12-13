package contest

import (
	"context"
	"fmt"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/contest/internal/sqlcgen"
	"chaimir/internal/platform/pgtypex"
)

func (tx *txStore) loadProblem(ctx context.Context, row sqlcgen.ContestProblem) (ContestProblem, error) {
	items, err := tx.loadProblems(ctx, []sqlcgen.ContestProblem{row})
	if err != nil {
		return ContestProblem{}, err
	}
	return items[0], nil
}

func (tx *txStore) loadProblems(ctx context.Context, rows []sqlcgen.ContestProblem) ([]ContestProblem, error) {
	digests := make(map[int64][]string)
	ids := make(map[int64][]int64)
	for _, row := range rows {
		if id := row.ItemID; id > 0 {
			ids[row.TenantID] = append(ids[row.TenantID], id)
		}
		if digest := pgtypex.TextValue(row.CompositionDigest); digest != "" {
			digests[row.TenantID] = append(digests[row.TenantID], digest)
		}
	}
	snapshots, err := tx.loadCompositions(ctx, digests)
	if err != nil {
		return nil, err
	}
	refs, err := tx.loadContentReferences(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]ContestProblem, 0, len(rows))
	for _, row := range rows {
		item, err := problemFromRow(row, snapshots[row.TenantID][pgtypex.TextValue(row.CompositionDigest)])
		if err != nil {
			return nil, err
		}
		ref := refs[row.TenantID][row.ItemID]
		item.ItemCode, item.ItemVersion = ref.ItemCode, ref.ItemVersion
		out = append(out, item)
	}
	return out, nil
}

func (tx *txStore) loadVulnProblem(ctx context.Context, row sqlcgen.VulnProblem) (VulnProblem, error) {
	items, err := tx.loadVulnProblems(ctx, []sqlcgen.VulnProblem{row})
	if err != nil {
		return VulnProblem{}, err
	}
	return items[0], nil
}

func (tx *txStore) loadVulnProblems(ctx context.Context, rows []sqlcgen.VulnProblem) ([]VulnProblem, error) {
	digests := make(map[int64][]string)
	ids := make(map[int64][]int64)
	for _, row := range rows {
		if id := pgtypex.Int8Value(row.ContentItemID); id > 0 {
			ids[row.TenantID] = append(ids[row.TenantID], id)
		}
		if digest := pgtypex.TextValue(row.CompositionDigest); digest != "" {
			digests[row.TenantID] = append(digests[row.TenantID], digest)
		}
	}
	snapshots, err := tx.loadCompositions(ctx, digests)
	if err != nil {
		return nil, err
	}
	refs, err := tx.loadContentReferences(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]VulnProblem, 0, len(rows))
	for _, row := range rows {
		item, err := vulnProblemFromRow(row, snapshots[row.TenantID][pgtypex.TextValue(row.CompositionDigest)])
		if err != nil {
			return nil, err
		}
		ref := refs[row.TenantID][pgtypex.Int8Value(row.ContentItemID)]
		item.ContentItemCode, item.ContentItemVersion = ref.ItemCode, ref.ItemVersion
		out = append(out, item)
	}
	return out, nil
}

func (tx *txStore) loadCompositions(ctx context.Context, digests map[int64][]string) (map[int64]map[string]*contracts.SandboxCompositionSnapshot, error) {
	out := make(map[int64]map[string]*contracts.SandboxCompositionSnapshot, len(digests))
	for tenantID, refs := range digests {
		if tx.compositions == nil {
			return nil, fmt.Errorf("contest composition reader is unavailable")
		}
		snapshots, err := tx.compositions.LoadSandboxCompositions(ctx, tenantID, refs)
		if err != nil {
			return nil, err
		}
		loaded := make(map[string]*contracts.SandboxCompositionSnapshot, len(snapshots))
		for digest, snapshot := range snapshots {
			loaded[digest] = &snapshot
		}
		out[tenantID] = loaded
	}
	return out, nil
}

func (tx *txStore) loadContentReferences(ctx context.Context, ids map[int64][]int64) (map[int64]map[int64]contracts.ContentItemRef, error) {
	out := make(map[int64]map[int64]contracts.ContentItemRef, len(ids))
	for tenantID, requested := range ids {
		loaded, err := tx.references.ReadContentReferences(ctx, tenantID, requested)
		if err != nil {
			return nil, err
		}
		out[tenantID] = loaded
	}
	return out, nil
}
