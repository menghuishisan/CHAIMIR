package experiment

import (
	"context"
	"fmt"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/experiment/internal/sqlcgen"
	"chaimir/internal/platform/jsonx"
	"chaimir/pkg/jsonvalue"
)

type storedComponents struct {
	Envs        []storedEnvironment   `json:"envs"`
	Sims        []SimComponent        `json:"sims"`
	Checkpoints []CheckpointComponent `json:"checkpoints"`
	Stages      []StageConfig         `json:"stages"`
}

type storedEnvironment struct {
	CompositionDigest        string `json:"composition_digest"`
	InitCodeRef              string `json:"init_code_ref"`
	InitScriptRef            string `json:"init_script_ref"`
	KeepAlive                bool   `json:"keep_alive"`
	SnapshotEnabled          bool   `json:"snapshot_enabled"`
	KeepAliveMinutes         int32  `json:"keep_alive_minutes"`
	SnapshotRetentionMinutes int32  `json:"snapshot_retention_minutes"`
}

func encodeComponentConfig(components ComponentConfig) ([]byte, error) {
	stored := storedComponents{Envs: make([]storedEnvironment, 0, len(components.Envs)), Sims: components.Sims, Checkpoints: components.Checkpoints, Stages: components.Stages}
	for _, env := range components.Envs {
		if err := validatePersistedCompositionSnapshot(env); err != nil {
			return nil, err
		}
		stored.Envs = append(stored.Envs, storedEnvironment{CompositionDigest: env.CompositionSnapshot.Digest, InitCodeRef: env.InitCodeRef, InitScriptRef: env.InitScriptRef, KeepAlive: env.KeepAlive, SnapshotEnabled: env.SnapshotEnabled, KeepAliveMinutes: env.KeepAliveMinutes, SnapshotRetentionMinutes: env.SnapshotRetentionMinutes})
	}
	return jsonx.AnyBytes(stored, apperr.ErrExperimentInvalid)
}

func (tx *txStore) loadExperiment(ctx context.Context, row sqlcgen.Experiment) (Experiment, error) {
	items, err := tx.loadExperiments(ctx, []sqlcgen.Experiment{row})
	if err != nil {
		return Experiment{}, err
	}
	return items[0], nil
}

func (tx *txStore) loadExperiments(ctx context.Context, rows []sqlcgen.Experiment) ([]Experiment, error) {
	stored := make([]storedComponents, len(rows))
	byTenant := make(map[int64][]string)
	templateIDs := make(map[int64][]int64)
	for i, row := range rows {
		if row.TemplateItemID.Valid {
			templateIDs[row.TenantID] = append(templateIDs[row.TenantID], row.TemplateItemID.Int64)
		}
		if err := jsonvalue.DecodeKnownFields(row.Components, &stored[i]); err != nil {
			return nil, apperr.ErrExperimentInvalid.WithCause(err)
		}
		for _, env := range stored[i].Envs {
			byTenant[row.TenantID] = append(byTenant[row.TenantID], env.CompositionDigest)
		}
	}
	templates := make(map[int64]map[int64]contracts.ContentItemRef, len(templateIDs))
	for tenantID, ids := range templateIDs {
		if tx.references == nil {
			return nil, fmt.Errorf("experiment content reference reader is unavailable")
		}
		loaded, err := tx.references.ReadContentReferences(ctx, tenantID, ids)
		if err != nil {
			return nil, err
		}
		templates[tenantID] = loaded
	}
	snapshots := make(map[int64]map[string]contracts.SandboxCompositionSnapshot, len(byTenant))
	for tenantID, digests := range byTenant {
		if tx.compositions == nil {
			return nil, fmt.Errorf("experiment composition reader is unavailable")
		}
		loaded, err := tx.compositions.LoadSandboxCompositions(ctx, tenantID, digests)
		if err != nil {
			return nil, err
		}
		snapshots[tenantID] = loaded
	}
	out := make([]Experiment, 0, len(rows))
	for i, row := range rows {
		components := ComponentConfig{Envs: make([]EnvComponent, 0, len(stored[i].Envs)), Sims: stored[i].Sims, Checkpoints: stored[i].Checkpoints, Stages: stored[i].Stages}
		if components.Sims == nil {
			components.Sims = []SimComponent{}
		}
		if components.Checkpoints == nil {
			components.Checkpoints = []CheckpointComponent{}
		}
		if components.Stages == nil {
			components.Stages = []StageConfig{}
		}
		for _, env := range stored[i].Envs {
			snapshot, ok := snapshots[row.TenantID][env.CompositionDigest]
			if !ok || !isExperimentComposition(snapshot) {
				return nil, apperr.ErrExperimentInvalid
			}
			components.Envs = append(components.Envs, EnvComponent{ID: snapshot.Spec.ID, CompositionSnapshot: snapshot, InitCodeRef: env.InitCodeRef, InitScriptRef: env.InitScriptRef, KeepAlive: env.KeepAlive, SnapshotEnabled: env.SnapshotEnabled, KeepAliveMinutes: env.KeepAliveMinutes, SnapshotRetentionMinutes: env.SnapshotRetentionMinutes})
		}
		item, err := experimentFromRow(row, components, templates[row.TenantID][row.TemplateItemID.Int64])
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (tx *txStore) resolveTemplate(ctx context.Context, item Experiment) (int64, error) {
	if item.TemplateRef == "" && item.TemplateVersion == "" {
		return 0, nil
	}
	if item.TemplateRef == "" || item.TemplateVersion == "" {
		return 0, apperr.ErrExperimentInvalid
	}
	if tx.references == nil {
		return 0, fmt.Errorf("experiment content reference reader is unavailable")
	}
	ref := contracts.ContentItemRef{ItemCode: item.TemplateRef, ItemVersion: item.TemplateVersion}
	refs, err := tx.references.ResolveContentReferences(ctx, item.TenantID, []contracts.ContentItemRef{ref})
	if err != nil {
		return 0, err
	}
	id, found := refs[ref]
	if !found {
		return 0, apperr.ErrExperimentInvalid
	}
	return id, nil
}
