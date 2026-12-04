package sandbox

import (
	"bytes"
	"context"
	"io"
	"path"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"
)

// UploadPublicMaterial returns the staged environment declaration used by both teachers' editors.
func (s *Service) UploadPublicMaterial(ctx context.Context, name string, file io.Reader) (contracts.CompositionInitAsset, error) {
	var asset contracts.CompositionInitAsset
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return asset, err
	}
	name = strings.TrimSpace(name)
	ext := strings.ToLower(path.Ext(name))
	if name == "" || len(name) > 255 || strings.ContainsAny(name, `/\`) || (ext != ".zip" && ext != ".tar") {
		return asset, apperr.ErrSandboxInitArchiveInvalid
	}
	data, size, err := upload.ReadBounded(file, s.cfg.InitArchiveMaxBytes)
	if err != nil {
		return asset, apperr.ErrSandboxInitArchiveInvalid.WithCause(err)
	}
	if size == upload.SizeTooLarge {
		return asset, apperr.ErrSandboxInitArchiveTooLarge
	}
	if size != upload.SizeOK {
		return asset, apperr.ErrSandboxInitArchiveInvalid
	}
	format, err := upload.DetectArchiveFormat(name, data)
	if err != nil || (ext == ".zip" && format != upload.ArchiveFormatZIP) || (ext == ".tar" && format != upload.ArchiveFormatTAR) {
		return asset, apperr.ErrSandboxInitArchiveInvalid
	}
	digest := pkgcrypto.SHA256Hex(data)
	contentType := "application/x-tar"
	if ext == ".zip" {
		contentType = "application/zip"
	}
	plan, err := s.materialFiles.PlanUpload(ctx, storage.PlanUploadRequest{TenantID: id.TenantID, AccountID: id.AccountID, Module: "sandbox", ResourceType: storage.PublicMaterialUploadResource, ResourceID: digest, FileName: "archive" + ext, AllowedFileName: true, MaxBytes: s.cfg.InitArchiveMaxBytes, ExpectedBucket: s.objectStorage.BucketAttach(), ContentType: contentType, Content: data, ScanPolicy: upload.ScanPolicy{Required: s.materialScanRequired}})
	if err != nil {
		return asset, apperr.ErrSandboxInitArchiveInvalid.WithCause(err)
	}
	limits := upload.ArchiveLimits{MaxFiles: s.cfg.InitArchiveMaxFiles, MaxUnpackedBytes: s.cfg.InitArchiveMaxUnpackedBytes}
	files := 0
	if err := upload.WalkArchiveFiles(plan.FileName, data, limits, func(upload.ArchiveFile) error { files++; return nil }); err != nil || files == 0 {
		return asset, apperr.ErrSandboxInitArchiveInvalid.WithCause(err)
	}
	if err := s.objectStorage.PutTemporary(ctx, plan.Bucket, plan.Key, bytes.NewReader(data), plan.Size, plan.ContentType); err != nil {
		return asset, apperr.ErrSandboxFilePersistFailed.WithCause(err)
	}
	return contracts.CompositionInitAsset{Name: name, SourceRef: plan.ObjectRef, TargetDomain: VolumeDomainPublicAssets, ExpectedSHA256: digest}, nil
}
