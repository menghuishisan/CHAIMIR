package storage

import (
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"context"
	"strings"
)

// RewriteObjectRefs 改写已深拷贝 JSON 内的对象引用；解析和改写失败均中止。
func RewriteObjectRefs(value any, rewrite func(ObjectRef) (string, error)) (any, error) {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			out, err := RewriteObjectRefs(child, rewrite)
			if err != nil {
				return nil, err
			}
			node[key] = out
		}
	case []any:
		for i, child := range node {
			out, err := RewriteObjectRefs(child, rewrite)
			if err != nil {
				return nil, err
			}
			node[i] = out
		}
	case string:
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(node)), "s3://") {
			ref, err := ParseObjectRef(strings.TrimSpace(node))
			if err != nil {
				return nil, err
			}
			return rewrite(ref)
		}
	}
	return value, nil
}

type DraftMaterialStore interface {
	publicMaterialStore
	BucketAttach() string
}

// SaveDraftBody validates all references before promoting any school material.
func SaveDraftBody(ctx context.Context, store DraftMaterialStore, body map[string]any, tenantID int64, codeBucket string, maxBytes int64) (map[string]any, error) {
	cloned, err := jsonx.CloneObjectStrict(body)
	if err != nil {
		return nil, err
	}
	materials := make(map[ObjectRef]string)
	_, err = RewriteObjectRefs(cloned, func(ref ObjectRef) (string, error) {
		if store == nil {
			return "", ErrObjectRefInvalid
		}
		if err := ValidateDraftObjectRef(ref, tenantID, store.BucketAttach(), codeBucket); err != nil {
			return "", err
		}
		if digest, managed := PublicMaterialInput(ref, tenantID, store.BucketAttach()); managed {
			if digest == "" {
				return "", ErrObjectRefInvalid
			}
			materials[ref] = ""
		}
		return ObjectRefString(ref.Bucket, ref.Key)
	})
	if err != nil {
		return nil, err
	}
	if len(materials) > 0 {
		for ref := range materials {
			materials[ref], err = SavePublicMaterial(ctx, store, ref, tenantID, store.BucketAttach(), maxBytes)
			if err != nil {
				return nil, err
			}
		}
		_, err = RewriteObjectRefs(cloned, func(ref ObjectRef) (string, error) {
			if dest, ok := materials[ref]; ok {
				return dest, nil
			}
			return ObjectRefString(ref.Bucket, ref.Key)
		})
		if err != nil {
			return nil, err
		}
	}
	return cloned, nil
}

func ValidateDraftObjectRef(ref ObjectRef, tenantID int64, attachBucket, codeBucket string) error {
	if ref.Bucket != attachBucket && ref.Bucket != codeBucket {
		return ErrObjectRefInvalid
	}
	if !strings.HasPrefix(ref.Key, ids.Format(tenantID)+"/") && !strings.HasPrefix(ref.Key, "0/") {
		return ErrObjectRefInvalid
	}
	return nil
}
