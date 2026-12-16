package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/upload"
	pkgcrypto "chaimir/pkg/crypto"
)

const (
	publicMaterialResource       = "public-material"
	publicMaterialUploadResource = "public-material-upload"
)

// PublicMaterialKeyPrefix returns the immutable material prefix for maintenance tooling.
func PublicMaterialKeyPrefix(tenantID int64) (string, error) {
	return storage.ObjectKey(tenantID, "sandbox", publicMaterialResource)
}

// PublicMaterialDigest identifies a valid immutable sandbox material reference.
func PublicMaterialDigest(ref storage.ObjectRef, tenantID int64, bucket string) string {
	return publicMaterialDigest(ref, tenantID, bucket, publicMaterialResource)
}

func publicMaterialInput(ref storage.ObjectRef, tenantID int64, bucket string) (string, bool) {
	parts := strings.SplitN(ref.Key, "/", 4)
	if len(parts) < 3 || parts[1] != "sandbox" || (parts[2] != publicMaterialResource && parts[2] != publicMaterialUploadResource) {
		return "", false
	}
	return publicMaterialDigest(ref, tenantID, bucket, parts[2]), true
}

func publicMaterialDigest(ref storage.ObjectRef, tenantID int64, bucket, resource string) string {
	parts := strings.Split(ref.Key, "/")
	if tenantID <= 0 || ref.Bucket != bucket || len(parts) != 5 || parts[0] != ids.Format(tenantID) || parts[1] != "sandbox" || parts[2] != resource || !pkgcrypto.ValidSHA256Hex(parts[3]) || (parts[4] != "archive.tar" && parts[4] != "archive.zip") {
		return ""
	}
	return parts[3]
}

func (s *Service) PrepareSandboxPublicMaterials(ctx context.Context, sourceTenantID, targetTenantID int64, refs []string) (map[string]string, error) {
	id, ok := tenant.FromContext(ctx)
	if !ok || sourceTenantID <= 0 || targetTenantID <= 0 || id.TenantID != targetTenantID || (!id.IsSystem && id.AccountID <= 0) || id.IsPlatform {
		return nil, apperr.ErrUnauthorized
	}
	out := make(map[string]string, len(refs))
	for _, source := range refs {
		if _, exists := out[source]; exists {
			continue
		}
		ref, err := storage.ParseObjectRef(source)
		if err != nil {
			return nil, err
		}
		digest, managed := publicMaterialInput(ref, sourceTenantID, s.objectStorage.BucketAttach())
		if !managed {
			continue
		}
		if digest == "" {
			return nil, apperr.ErrSandboxInitObjectRefInvalid
		}
		dest, err := s.persistPublicMaterial(ctx, ref, targetTenantID, digest)
		if err != nil {
			return nil, err
		}
		out[source] = dest
	}
	return out, nil
}

func (s *Service) persistPublicMaterial(ctx context.Context, ref storage.ObjectRef, targetTenantID int64, digest string) (string, error) {
	if digest == "" || targetTenantID <= 0 || s.cfg.InitArchiveMaxBytes <= 0 {
		return "", storage.ErrObjectRefInvalid
	}
	key, err := storage.ObjectKey(targetTenantID, "sandbox", publicMaterialResource, digest, path.Base(ref.Key))
	if err != nil {
		return "", err
	}
	reader, err := s.objectStorage.Get(ctx, s.objectStorage.BucketAttach(), ref.Key)
	if err != nil {
		return "", err
	}
	data, size, readErr := upload.ReadBounded(reader, s.cfg.InitArchiveMaxBytes)
	if err := errors.Join(readErr, reader.Close()); err != nil {
		return "", err
	}
	if size != upload.SizeOK || pkgcrypto.SHA256Hex(data) != digest {
		return "", fmt.Errorf("公开材料大小或摘要无效: %w", storage.ErrObjectRefInvalid)
	}
	if key != ref.Key {
		contentType := "application/x-tar"
		if path.Ext(key) == ".zip" {
			contentType = "application/zip"
		}
		if err := s.objectStorage.Put(ctx, s.objectStorage.BucketAttach(), key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
			return "", err
		}
	}
	return storage.ObjectRefString(s.objectStorage.BucketAttach(), key)
}

func (s *Service) savePublicMaterial(ctx context.Context, ref storage.ObjectRef, tenantID int64) (string, error) {
	digest, _ := publicMaterialInput(ref, tenantID, s.objectStorage.BucketAttach())
	return s.persistPublicMaterial(ctx, ref, tenantID, digest)
}

func (s *Service) copyPublicMaterial(ctx context.Context, ref storage.ObjectRef, sourceTenantID, targetTenantID int64) (string, error) {
	digest := PublicMaterialDigest(ref, sourceTenantID, s.objectStorage.BucketAttach())
	return s.persistPublicMaterial(ctx, ref, targetTenantID, digest)
}

var _ contracts.SandboxPublicMaterialService = (*Service)(nil)
