package content

import (
	"context"
	"strings"

	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/storage"
)

func (s *Service) prepareObjectBody(ctx context.Context, body map[string]any, sourceTenantID, targetTenantID int64) (map[string]any, error) {
	cloned, err := jsonx.CloneObjectStrict(body)
	if err != nil {
		return nil, err
	}
	refs := make([]string, 0)
	seen := make(map[string]struct{})
	if _, err := storage.RewriteObjectRefs(cloned, func(ref storage.ObjectRef) (string, error) {
		if err := validateContentObjectRef(ref, sourceTenantID, s.storage.BucketAttach(), s.codeBucket); err != nil {
			return "", err
		}
		canonical, err := storage.ObjectRefString(ref.Bucket, ref.Key)
		if err != nil {
			return "", err
		}
		if _, ok := seen[canonical]; !ok {
			seen[canonical] = struct{}{}
			refs = append(refs, canonical)
		}
		return canonical, nil
	}); err != nil {
		return nil, err
	}
	replacements := map[string]string{}
	if sourceTenantID > 0 {
		replacements, err = s.sandboxMaterials.PrepareSandboxPublicMaterials(ctx, sourceTenantID, targetTenantID, refs)
		if err != nil {
			return nil, err
		}
	}
	_, err = storage.RewriteObjectRefs(cloned, func(ref storage.ObjectRef) (string, error) {
		canonical, err := storage.ObjectRefString(ref.Bucket, ref.Key)
		if err != nil {
			return "", err
		}
		if replacement, ok := replacements[canonical]; ok {
			return replacement, nil
		}
		return canonical, nil
	})
	return cloned, err
}

func validateContentObjectRef(ref storage.ObjectRef, tenantID int64, attachBucket, codeBucket string) error {
	if ref.Bucket != attachBucket && ref.Bucket != codeBucket {
		return storage.ErrObjectRefInvalid
	}
	if !strings.HasPrefix(ref.Key, ids.Format(tenantID)+"/") && !strings.HasPrefix(ref.Key, "0/") {
		return storage.ErrObjectRefInvalid
	}
	return nil
}
