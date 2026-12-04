package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/crypto"
)

type objectCopyStore interface {
	CopyObject(context.Context, string, string, string, string) (int64, error)
	Delete(context.Context, string, string) error
}

const (
	PublicMaterialResource       = "public-material"
	PublicMaterialUploadResource = "public-material-upload"
)

// PublicMaterialInput recognizes reserved paths even when the material reference is invalid.
func PublicMaterialInput(ref ObjectRef, tenantID int64, bucket string) (digest string, managed bool) {
	parts := strings.SplitN(ref.Key, "/", 4)
	if len(parts) < 3 || parts[1] != "sandbox" || (parts[2] != PublicMaterialResource && parts[2] != PublicMaterialUploadResource) {
		return "", false
	}
	return publicMaterialDigest(ref, tenantID, bucket, parts[2]), true
}

// PublicMaterialDigest identifies school-owned immutable archive objects across course and question copies.
func PublicMaterialDigest(ref ObjectRef, tenantID int64, bucket string) string {
	return publicMaterialDigest(ref, tenantID, bucket, PublicMaterialResource)
}

func publicMaterialDigest(ref ObjectRef, tenantID int64, bucket, resource string) string {
	parts := strings.Split(ref.Key, "/")
	if tenantID <= 0 || ref.Bucket != bucket || len(parts) != 5 || parts[0] != ids.Format(tenantID) || parts[1] != "sandbox" || parts[2] != resource || !crypto.ValidSHA256Hex(parts[3]) || (parts[4] != "archive.tar" && parts[4] != "archive.zip") {
		return ""
	}
	return parts[3]
}

type publicMaterialStore interface {
	Get(context.Context, string, string) (io.ReadCloser, error)
	Put(context.Context, string, string, io.Reader, int64, string) error
}

// CopyPublicMaterial preserves content identity. Concurrent clones share the target, so rollback must never delete it.
func CopyPublicMaterial(ctx context.Context, store publicMaterialStore, ref ObjectRef, sourceTenantID, targetTenantID int64, bucket string, maxBytes int64) (string, error) {
	digest := PublicMaterialDigest(ref, sourceTenantID, bucket)
	return persistPublicMaterial(ctx, store, ref, targetTenantID, bucket, maxBytes, digest)
}

// SavePublicMaterial verifies saved materials and promotes uploads to their immutable school key.
func SavePublicMaterial(ctx context.Context, store publicMaterialStore, ref ObjectRef, tenantID int64, bucket string, maxBytes int64) (string, error) {
	digest, _ := PublicMaterialInput(ref, tenantID, bucket)
	return persistPublicMaterial(ctx, store, ref, tenantID, bucket, maxBytes, digest)
}

func persistPublicMaterial(ctx context.Context, store publicMaterialStore, ref ObjectRef, targetTenantID int64, bucket string, maxBytes int64, digest string) (string, error) {
	if digest == "" || targetTenantID <= 0 || maxBytes <= 0 {
		return "", ErrObjectRefInvalid
	}
	key, err := ObjectKey(targetTenantID, "sandbox", PublicMaterialResource, digest, path.Base(ref.Key))
	if err != nil {
		return "", err
	}
	reader, err := store.Get(ctx, bucket, ref.Key)
	if err != nil {
		return "", err
	}
	data, size, readErr := upload.ReadBounded(reader, maxBytes)
	if err := errors.Join(readErr, reader.Close()); err != nil {
		return "", err
	}
	if size != upload.SizeOK || crypto.SHA256Hex(data) != digest {
		return "", fmt.Errorf("公开材料大小或摘要无效: %w", ErrObjectRefInvalid)
	}
	if key != ref.Key {
		contentType := "application/x-tar"
		if path.Ext(key) == ".zip" {
			contentType = "application/zip"
		}
		if err := store.Put(ctx, bucket, key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
			return "", err
		}
	}
	return ObjectRefString(bucket, key)
}

// CopyBatch 复制对象到独立前缀并去重；来源授权由所属业务模块负责。
// 未知提交结果时不得调用 Discard，部分复制失败仍须补偿。
type CopyBatch struct {
	store    objectCopyStore
	prefix   string
	maxBytes int64
	copied   map[ObjectRef]string
	objects  []ObjectRef
}

// NewCopyBatch 要求调用方提供本次操作独占的目标前缀及单个对象上限。
func NewCopyBatch(store objectCopyStore, prefix string, maxBytes int64) (*CopyBatch, error) {
	if store == nil || !safeObjectRefKey(prefix) || maxBytes <= 0 {
		return nil, fmt.Errorf("对象复制参数无效")
	}
	return &CopyBatch{store: store, prefix: prefix, maxBytes: maxBytes, copied: make(map[ObjectRef]string)}, nil
}

// Copy 保留来源桶，以桶名和完整来源键生成不冲突的目标名，不读取对象到应用内存。
func (b *CopyBatch) Copy(ctx context.Context, ref ObjectRef) (string, error) {
	if target, ok := b.copied[ref]; ok {
		return target, nil
	}
	name := crypto.SHA256Hex([]byte(ref.Bucket + "/" + ref.Key))[:16] + "-" + path.Base(ref.Key)
	target := ObjectRef{Bucket: ref.Bucket, Key: b.prefix + "/" + name}
	out, err := ObjectRefString(target.Bucket, target.Key)
	if err != nil {
		return "", err
	}
	b.objects = append(b.objects, target)
	size, err := b.store.CopyObject(ctx, ref.Bucket, ref.Key, target.Bucket, target.Key)
	if err != nil {
		return "", err
	}
	if size <= 0 || size > b.maxBytes {
		return "", fmt.Errorf("对象复制大小超出范围: %d", size)
	}
	b.copied[ref] = out
	return out, nil
}

// Discard 只删除该批次产生的目标，不修改来源对象。
func (b *CopyBatch) Discard(ctx context.Context) error {
	var errs []error
	for _, object := range b.objects {
		if err := b.store.Delete(ctx, object.Bucket, object.Key); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
