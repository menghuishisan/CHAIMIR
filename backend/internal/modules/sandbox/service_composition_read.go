package sandbox

import (
	"context"
	"fmt"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
)

type CompositionReader struct{ store Store }

func NewCompositionReader(store Store) *CompositionReader { return &CompositionReader{store: store} }

// LoadSandboxCompositions reads registered facts without re-resolving or changing catalog admission.
func (s *CompositionReader) LoadSandboxCompositions(ctx context.Context, tenantID int64, digests []string) (map[string]contracts.SandboxCompositionSnapshot, error) {
	if tenantID <= 0 {
		return nil, apperr.ErrSandboxCreateRequestInvalid
	}
	return s.loadCompositions(ctx, digests, func(ctx context.Context, fn func(context.Context, TxStore) error) error {
		return s.store.CompositionReadTx(ctx, tenantID, fn)
	})
}

func (s *CompositionReader) LoadPlatformSandboxCompositions(ctx context.Context, digests []string) (map[string]contracts.SandboxCompositionSnapshot, error) {
	return s.loadCompositions(ctx, digests, s.store.PlatformCompositionReadTx)
}

func (s *CompositionReader) loadCompositions(ctx context.Context, digests []string, readTx func(context.Context, func(context.Context, TxStore) error) error) (map[string]contracts.SandboxCompositionSnapshot, error) {
	unique, err := uniqueCompositionDigests(digests)
	if err != nil {
		return nil, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	out := make(map[string]contracts.SandboxCompositionSnapshot, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	err = readTx(ctx, func(ctx context.Context, tx TxStore) error {
		rows, err := tx.ListCompositionSnapshots(ctx, unique)
		if err != nil {
			return err
		}
		for _, digest := range unique {
			raw, ok := rows[digest]
			if !ok {
				return fmt.Errorf("registered composition %s is missing", digest)
			}
			snapshot, err := verifiedCompositionSnapshot(Sandbox{CompositionDigest: digest, CompositionSnapshot: raw})
			if err != nil {
				return err
			}
			out[digest] = snapshot
		}
		return nil
	})
	if err != nil {
		return nil, apperr.ErrSandboxCreateRequestInvalid.WithCause(err)
	}
	return out, nil
}

var _ contracts.SandboxCompositionReadService = (*CompositionReader)(nil)

var _ contracts.SandboxPlatformCompositionReadService = (*CompositionReader)(nil)
