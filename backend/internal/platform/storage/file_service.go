// storage 提供统一文件服务唯一对外入口,收敛上传规划、下载授权与对象引用约束。
package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"chaimir/internal/platform/config"
	"chaimir/internal/platform/upload"
)

// Service 收敛统一文件服务的上传规划和下载授权能力,避免模块各自拼装第二套链路。
type Service struct {
	Scanner           upload.Scanner
	signingKey        string
	downloadGrantTTL  time.Duration
	streamGrantTTL    time.Duration
	VirusScanMaxBytes int64
}

// PlanUploadRequest 描述统一文件服务生成对象引用前需要确认的资源边界和安全校验参数。
type PlanUploadRequest struct {
	TenantID           int64
	AccountID          int64
	AllowPlatformScope bool
	Module             string
	ResourceType       string
	ResourceID         string
	NestedResourceIDs  []string
	FileName           string
	ContentType        string
	MaxBytes           int64
	ExpectedBucket     string
	Content            []byte
	KindValidator      func(fileName, contentType string, content []byte) bool
	ScanPolicy         upload.ScanPolicy
}

// UploadPlan 表示统一文件服务规划出的受控对象路径和写入所需元数据。
type UploadPlan struct {
	FileName    string
	ContentType string
	Bucket      string
	Key         string
	ObjectRef   string
	Size        int64
}

// IssueDownloadGrantRequest 描述统一文件服务为某个对象引用签发短时下载授权所需参数。
type IssueDownloadGrantRequest struct {
	// TenantID 是当前下载者租户;消费时与会话身份严格一致。
	TenantID int64
	// ResourceTenantID 是对象归属租户,用于验证对象键前缀。
	ResourceTenantID   int64
	AccountID          int64
	AllowPlatformScope bool
	ObjectRef          string
	Module             string
	ResourceType       string
	ResourceID         string
	Mode               string
}

// NewServiceFromConfig 根据统一配置构造文件服务,收敛下载授权和上传安全扫描装配。
func NewServiceFromConfig(authCfg config.AuthConfig, objectStorageCfg config.ObjectStorageConfig, uploadCfg config.UploadConfig) (Service, error) {
	scanner, err := upload.NewScannerFromConfig(uploadCfg)
	if err != nil {
		return Service{}, err
	}
	if strings.TrimSpace(authCfg.HMACKey) == "" {
		return Service{}, fmt.Errorf("统一文件服务签名密钥不能为空")
	}
	if objectStorageCfg.DownloadGrantTTLSeconds <= 0 {
		return Service{}, fmt.Errorf("统一文件服务下载授权 TTL 必须大于 0")
	}
	if objectStorageCfg.StreamGrantTTLSeconds <= 0 || objectStorageCfg.StreamGrantTTLSeconds >= objectStorageCfg.DownloadGrantTTLSeconds {
		return Service{}, fmt.Errorf("统一文件服务视频流授权 TTL 必须大于 0 且小于普通下载授权 TTL")
	}
	if uploadCfg.VirusScanMaxBytes <= 0 {
		return Service{}, fmt.Errorf("统一文件服务病毒扫描大小上限必须大于 0")
	}
	return Service{
		Scanner:           scanner,
		signingKey:        authCfg.HMACKey,
		downloadGrantTTL:  time.Duration(objectStorageCfg.DownloadGrantTTLSeconds) * time.Second,
		streamGrantTTL:    time.Duration(objectStorageCfg.StreamGrantTTLSeconds) * time.Second,
		VirusScanMaxBytes: uploadCfg.VirusScanMaxBytes,
	}, nil
}

// PlanUpload 在统一入口完成大小、文件名、类型和病毒扫描校验,并生成租户作用域对象引用。
func (s Service) PlanUpload(ctx context.Context, req PlanUploadRequest) (UploadPlan, error) {
	if ctx == nil {
		return UploadPlan{}, fmt.Errorf("上传规划上下文不能为空")
	}
	if req.TenantID < 0 || (req.TenantID == 0 && !req.AllowPlatformScope) {
		return UploadPlan{}, fmt.Errorf("上传规划缺少 tenant_id")
	}
	if req.AccountID <= 0 {
		return UploadPlan{}, fmt.Errorf("上传规划缺少 account_id")
	}
	if strings.TrimSpace(req.ExpectedBucket) == "" {
		return UploadPlan{}, fmt.Errorf("上传规划缺少目标 bucket")
	}
	fileName, err := validateUploadFileName(req.FileName)
	if err != nil {
		return UploadPlan{}, fmt.Errorf("%w: %w", upload.ErrInvalidFile, err)
	}
	size := int64(len(req.Content))
	switch upload.CheckSize(size, req.MaxBytes) {
	case upload.SizeEmpty:
		return UploadPlan{}, fmt.Errorf("%w: 上传文件不能为空", upload.ErrInvalidFile)
	case upload.SizeTooLarge:
		return UploadPlan{}, fmt.Errorf("%w: 上传文件超出大小限制", upload.ErrInvalidFile)
	}
	if req.KindValidator != nil && !req.KindValidator(fileName, req.ContentType, req.Content) {
		return UploadPlan{}, fmt.Errorf("%w: 上传文件类型不符合统一校验规则", upload.ErrInvalidFile)
	}
	if req.ScanPolicy.Required && s.VirusScanMaxBytes <= 0 {
		return UploadPlan{}, fmt.Errorf("上传安全策略要求病毒扫描,但未配置扫描大小上限")
	}
	if req.ScanPolicy.Required && size > s.VirusScanMaxBytes {
		return UploadPlan{}, fmt.Errorf("%w: 上传文件超出病毒扫描大小限制", upload.ErrInvalidFile)
	}
	pathParts := append([]string{req.ResourceID}, req.NestedResourceIDs...)
	pathParts = append(pathParts, fileName)
	key, err := ObjectKey(req.TenantID, req.Module, req.ResourceType, pathParts...)
	if err != nil {
		return UploadPlan{}, err
	}
	bucket := strings.TrimSpace(req.ExpectedBucket)
	objectRef, err := ObjectRefString(bucket, key)
	if err != nil {
		return UploadPlan{}, err
	}
	if err := upload.VerifyScan(ctx, s.Scanner, req.ScanPolicy, upload.ScanRequest{
		FileName: fileName,
		Content:  req.Content,
	}); err != nil {
		return UploadPlan{}, err
	}

	return UploadPlan{
		FileName:    fileName,
		ContentType: strings.TrimSpace(req.ContentType),
		Bucket:      bucket,
		Key:         key,
		ObjectRef:   objectRef,
		Size:        size,
	}, nil
}

// validateUploadFileName 统一校验文件名只能是单段名称,禁止把路径语义留给业务层兜底。
func validateUploadFileName(fileName string) (string, error) {
	clean := strings.TrimSpace(fileName)
	if clean == "" {
		return "", fmt.Errorf("上传文件名不能为空")
	}
	if strings.Contains(clean, "/") || strings.Contains(clean, "\\") || filepath.Base(clean) != clean {
		return "", fmt.Errorf("上传文件名非法")
	}
	if clean == "." || clean == ".." {
		return "", fmt.Errorf("上传文件名非法")
	}
	return clean, nil
}
