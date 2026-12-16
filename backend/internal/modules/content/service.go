package content

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/snowflake"
)

const (
	contentModuleName             = "content"
	contentAttachmentResourceType = "attachment"
)

type objectStorage interface {
	Get(context.Context, string, string) (io.ReadCloser, error)
	Delete(ctx context.Context, bucket, key string) error
	CopyObject(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) (int64, error)
	Put(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) error
	BucketAttach() string
}

type fileService interface {
	PlanUpload(ctx context.Context, req storage.PlanUploadRequest) (storage.UploadPlan, error)
	IssueDownloadGrant(req storage.IssueDownloadGrantRequest) (string, storage.DownloadGrant, error)
}

// Service 承载 content 模块业务编排,依赖 repo 接口和平台横切能力。
type Service struct {
	cleanupTimeout            time.Duration
	store                     Store
	accounts                  contracts.AccountReader
	ids                       snowflake.Generator
	audit                     audit.Writer
	storage                   objectStorage
	codeBucket                string
	files                     fileService
	sandboxMaterials          contracts.SandboxPublicMaterialService
	contentAttachmentMaxBytes int64
	attachmentScanPolicy      upload.ScanPolicy
}

// ServiceDeps 是 content service 的装配依赖集合。
type ServiceDeps struct {
	CleanupTimeout            time.Duration
	Store                     Store
	Accounts                  contracts.AccountReader
	IDs                       snowflake.Generator
	Audit                     audit.Writer
	Storage                   *storage.Storage
	FileService               fileService
	SandboxMaterials          contracts.SandboxPublicMaterialService
	ContentAttachmentMaxBytes int64
	AttachmentScanPolicy      upload.ScanPolicy
}

// NewService 构造 content 服务,不接收数据库连接,由装配层传入 Store。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.CleanupTimeout <= 0 {
		return nil, fmt.Errorf("上传清理超时必须大于 0")
	}
	if deps.Accounts == nil {
		return nil, fmt.Errorf("content service 缺少账号读取能力")
	}
	if deps.Store == nil {
		return nil, fmt.Errorf("content service 缺少 store")
	}
	if deps.IDs == nil {
		return nil, fmt.Errorf("content service 缺少 ID 生成器")
	}
	if deps.Audit == nil {
		return nil, fmt.Errorf("content service 缺少审计写入器")
	}
	if deps.Storage == nil {
		return nil, fmt.Errorf("content service 缺少统一对象存储")
	}
	if deps.FileService == nil {
		return nil, fmt.Errorf("content service 缺少统一文件服务")
	}
	if deps.SandboxMaterials == nil {
		return nil, fmt.Errorf("content service 缺少沙箱公共材料能力")
	}
	if deps.ContentAttachmentMaxBytes <= 0 {
		return nil, fmt.Errorf("content service 缺少附件大小配置")
	}
	return &Service{sandboxMaterials: deps.SandboxMaterials, cleanupTimeout: deps.CleanupTimeout, store: deps.Store, accounts: deps.Accounts, ids: deps.IDs, audit: deps.Audit, storage: deps.Storage, codeBucket: deps.Storage.BucketCode(), files: deps.FileService, contentAttachmentMaxBytes: deps.ContentAttachmentMaxBytes, attachmentScanPolicy: deps.AttachmentScanPolicy}, nil
}

func (s *Service) prepareContentBody(ctx context.Context, body map[string]any, tenantID int64) (map[string]any, error) {
	prepared, err := s.prepareObjectBody(ctx, body, tenantID, tenantID)
	if err != nil {
		return nil, apperr.ErrContentBodyInvalid.WithCause(err)
	}
	return prepared, nil
}

// mapContentReadError 将数据库未命中归一为内容不存在。
func mapContentReadError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*apperr.Error](err); ok {
		return err
	}
	if storeerr.IsMissing(err) {
		return apperr.ErrContentNotFound
	}
	return apperr.AsAppError(err)
}

// mapContentMutationError 将状态不匹配导致的未命中归一为状态错误。
func mapContentMutationError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*apperr.Error](err); ok {
		return err
	}
	if storeerr.IsMissing(err) {
		return apperr.ErrContentStateInvalid
	}
	return apperr.AsAppError(err)
}

// mapPaperError 将试卷读取错误归一。
func mapPaperError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*apperr.Error](err); ok {
		return err
	}
	if storeerr.IsMissing(err) {
		return apperr.ErrPaperNotFound
	}
	return apperr.AsAppError(err)
}

// toContractImport 转换内部系统导入 contract 请求。
func toContractImport(req contracts.ContentSystemImportRequest) SystemImportRequest {
	return SystemImportRequest{
		Code:             req.Code,
		Version:          req.Version,
		Type:             req.Type,
		Title:            req.Title,
		CategoryID:       ids.ID(req.CategoryID),
		Difficulty:       req.Difficulty,
		Tags:             req.Tags,
		KnowledgePoints:  req.KnowledgePoints,
		AuthorID:         ids.ID(req.AuthorID),
		AuthorType:       req.AuthorType,
		Visibility:       req.Visibility,
		Body:             req.Body,
		SensitiveFields:  req.SensitiveFields,
		AutoPublish:      req.AutoPublish,
		SystemImportNote: req.SystemImportNote,
	}
}
