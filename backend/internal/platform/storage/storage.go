// storage 封装 S3 兼容对象存储客户端与统一对象键规则,供代码、附件、报告和备份复用。
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"chaimir/internal/platform/config"
	"chaimir/internal/platform/ids"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"
)

// ErrObjectRefInvalid 表示对象引用不是受支持的 s3://bucket/key 格式。
var ErrObjectRefInvalid = errors.New("对象存储引用格式非法")

// Storage 封装 S3 兼容客户端与平台约定桶名。
type Storage struct {
	client                 *minio.Client
	bucketCode             string
	bucketAttach           string
	bucketReport           string
	bucketBackup           string
	temporaryRetentionDays int
}

const temporaryObjectTag = "chaimir-upload-state"

// ObjectInfo 是统一对象存储对外暴露的安全对象摘要。
type ObjectInfo struct {
	Bucket string
	Key    string
	Size   int64
}

// ReadSeekCloser 是统一下载入口进行 Range 投放所需的对象读取能力。
type ReadSeekCloser interface {
	io.Reader
	io.Seeker
	io.Closer
}

// New 创建 S3 兼容客户端并执行启动期连通性检查。
func New(ctx context.Context, cfg config.ObjectStorageConfig) (*Storage, error) {
	for _, bucket := range []string{cfg.BucketCode, cfg.BucketAttach, cfg.BucketReport, cfg.BucketBackup} {
		if !safeObjectRefBucket(bucket) {
			return nil, fmt.Errorf("对象存储桶名非法: %s", bucket)
		}
	}
	if cfg.PingTimeoutSeconds <= 0 {
		return nil, fmt.Errorf("OBJECT_STORAGE_PING_TIMEOUT_SECONDS 必须大于 0")
	}
	if cfg.CourseCoverStageRetentionDays <= 0 {
		return nil, fmt.Errorf("UPLOAD_COURSE_COVER_STAGE_RETENTION_DAYS 必须大于 0")
	}
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.Secure,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("创建对象存储客户端失败: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PingTimeoutSeconds)*time.Second)
	defer cancel()
	if _, err := client.ListBuckets(pingCtx); err != nil {
		return nil, fmt.Errorf("对象存储连通性检查失败: %w", err)
	}
	return &Storage{
		client:                 client,
		bucketCode:             cfg.BucketCode,
		bucketAttach:           cfg.BucketAttach,
		bucketReport:           cfg.BucketReport,
		bucketBackup:           cfg.BucketBackup,
		temporaryRetentionDays: cfg.CourseCoverStageRetentionDays,
	}, nil
}

// EnsureBuckets 幂等确保平台所需桶存在。
func (s *Storage) EnsureBuckets(ctx context.Context) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("对象存储客户端未初始化")
	}
	for _, bucket := range []string{s.bucketCode, s.bucketAttach, s.bucketReport, s.bucketBackup} {
		if !safeObjectRefBucket(bucket) {
			return ErrObjectRefInvalid
		}
		exists, err := s.client.BucketExists(ctx, bucket)
		if err != nil {
			return fmt.Errorf("检查桶 %s 失败: %w", bucket, err)
		}
		if !exists {
			if err := s.client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
				return fmt.Errorf("创建桶 %s 失败: %w", bucket, err)
			}
		}
	}
	if s.temporaryRetentionDays <= 0 {
		return fmt.Errorf("临时对象保留天数必须大于 0")
	}
	// 仅维护平台自己的标签规则，保留桶上其他规则；不支持生命周期时拒绝启动。
	current, err := s.client.GetBucketLifecycle(ctx, s.bucketAttach)
	if err != nil {
		if minio.ToErrorResponse(err).Code != "NoSuchLifecycleConfiguration" {
			return fmt.Errorf("读取附件桶临时对象生命周期失败: %w", err)
		}
		current = lifecycle.NewConfiguration()
	}
	wanted := lifecycle.Rule{ID: "chaimir-temporary-upload", Status: "Enabled",
		RuleFilter: lifecycle.Filter{Tag: lifecycle.Tag{Key: temporaryObjectTag, Value: "temporary"}},
		Expiration: lifecycle.Expiration{Days: lifecycle.ExpirationDays(s.temporaryRetentionDays)}}
	for i, rule := range current.Rules {
		if rule.ID != wanted.ID {
			continue
		}
		current.Rules = append(current.Rules[:i], current.Rules[i+1:]...)
		break
	}
	current.Rules = append(current.Rules, wanted)
	if err := s.client.SetBucketLifecycle(ctx, s.bucketAttach, current); err != nil {
		return fmt.Errorf("配置附件桶临时对象生命周期失败: %w", err)
	}
	return nil
}

// ObjectKey 按统一约定生成对象 key:{tenant_id}/{module}/{resourceType}/{parts...}。
func ObjectKey(tenantID int64, module, resourceType string, parts ...string) (string, error) {
	if tenantID < 0 {
		return "", fmt.Errorf("对象 key 缺少租户或平台作用域")
	}
	segs := append([]string{ids.Format(tenantID), module, resourceType}, parts...)
	for _, seg := range segs {
		if seg != strings.TrimSpace(seg) || seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "/") || strings.Contains(seg, "\\") {
			return "", fmt.Errorf("对象 key 段不安全: %q", seg)
		}
	}
	return strings.Join(segs, "/"), nil
}

// Put 上传对象到指定 bucket/key。
func (s *Storage) Put(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) error {
	return s.put(ctx, bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType})
}

// PutTemporary 写入受附件桶生命周期管理的暂存对象；正式复制不会继承临时标签。
func (s *Storage) PutTemporary(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) error {
	if s == nil || bucket != s.bucketAttach {
		return fmt.Errorf("临时上传只允许使用已配置生命周期的附件桶")
	}
	return s.put(ctx, bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType, UserTags: map[string]string{temporaryObjectTag: "temporary"}})
}

func (s *Storage) put(ctx context.Context, bucket, key string, r io.Reader, size int64, options minio.PutObjectOptions) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("对象存储客户端未初始化")
	}
	if r == nil || size <= 0 {
		return fmt.Errorf("上传对象内容不能为空")
	}
	if !safeObjectRefBucket(bucket) || !safeObjectRefKey(key) {
		return ErrObjectRefInvalid
	}
	if _, err := s.client.PutObject(ctx, bucket, key, r, size, options); err != nil {
		return fmt.Errorf("上传对象 %s/%s 失败: %w", bucket, key, err)
	}
	return nil
}

// Get 打开对象读取流。
func (s *Storage) Get(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf("对象存储客户端未初始化")
	}
	if !safeObjectRefBucket(bucket) || !safeObjectRefKey(key) {
		return nil, ErrObjectRefInvalid
	}
	obj, err := s.client.GetObject(ctx, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("下载对象 %s/%s 失败: %w", bucket, key, err)
	}
	return obj, nil
}

// OpenDownload 打开下载对象并读取可信长度和内容类型,供统一下载入口流式响应。
func (s *Storage) OpenDownload(ctx context.Context, bucket, key string) (ReadSeekCloser, int64, string, error) {
	if s == nil || s.client == nil {
		return nil, 0, "", fmt.Errorf("对象存储客户端未初始化")
	}
	if !safeObjectRefBucket(bucket) || !safeObjectRefKey(key) {
		return nil, 0, "", ErrObjectRefInvalid
	}
	obj, err := s.client.GetObject(ctx, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, "", fmt.Errorf("打开下载对象 %s/%s 失败: %w", bucket, key, err)
	}
	info, err := obj.Stat()
	if err != nil {
		if closeErr := obj.Close(); closeErr != nil {
			return nil, 0, "", fmt.Errorf("读取下载对象 %s/%s 信息失败: %w; 关闭对象失败: %w", bucket, key, err, closeErr)
		}
		return nil, 0, "", fmt.Errorf("读取下载对象 %s/%s 信息失败: %w", bucket, key, err)
	}
	return obj, info.Size, info.ContentType, nil
}

// Delete 删除指定 bucket/key 对象,供业务在跨资源事务失败时清理已写对象。
func (s *Storage) Delete(ctx context.Context, bucket, key string) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("对象存储客户端未初始化")
	}
	if !safeObjectRefBucket(bucket) || !safeObjectRefKey(key) {
		return ErrObjectRefInvalid
	}
	if err := s.client.RemoveObject(ctx, bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("删除对象 %s/%s 失败: %w", bucket, key, err)
	}
	return nil
}

// WalkObjects 顺序访问指定 bucket 下的安全对象摘要，供受控后台任务生成备份清单。
// visit 返回错误时立即终止并取消底层枚举；回调须响应传入的 context。
func (s *Storage) WalkObjects(ctx context.Context, bucket, prefix string, visit func(context.Context, ObjectInfo) error) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("对象存储客户端未初始化")
	}
	if visit == nil {
		return fmt.Errorf("对象遍历缺少访问回调")
	}
	if !safeObjectRefBucket(bucket) || (prefix != "" && !safeObjectRefKey(strings.TrimSuffix(prefix, "/"))) {
		return ErrObjectRefInvalid
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("枚举对象被取消: %w", err)
	}
	for obj := range s.client.ListObjectsIter(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("枚举对象被取消: %w", err)
		}
		if obj.Err != nil {
			return fmt.Errorf("枚举对象 %s 失败: %w", bucket, obj.Err)
		}
		if obj.Key == "" || !safeObjectRefKey(obj.Key) {
			return ErrObjectRefInvalid
		}
		if err := visit(ctx, ObjectInfo{Bucket: bucket, Key: obj.Key, Size: obj.Size}); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("枚举对象被取消: %w", err)
	}
	return nil
}

// CopyObject 在服务端生成持久副本并返回真实大小；源对象的生命周期标签不继承到副本。
func (s *Storage) CopyObject(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) (int64, error) {
	if s == nil || s.client == nil {
		return 0, fmt.Errorf("对象存储客户端未初始化")
	}
	if !safeObjectRefBucket(srcBucket) || !safeObjectRefBucket(dstBucket) || !safeObjectRefKey(srcKey) || !safeObjectRefKey(dstKey) {
		return 0, ErrObjectRefInvalid
	}
	_, err := s.client.CopyObject(ctx, minio.CopyDestOptions{Bucket: dstBucket, Object: dstKey, ReplaceTags: true}, minio.CopySrcOptions{Bucket: srcBucket, Object: srcKey})
	if err != nil {
		return 0, fmt.Errorf("复制对象 %s/%s 到 %s/%s 失败: %w", srcBucket, srcKey, dstBucket, dstKey, err)
	}
	// S3 服务端复制成功时返回的 CopyObjectInfo.Size 在部分版本中为 0。
	// 备份清单必须记录目标对象的真实大小,因此复制完成后统一读取目标对象元数据。
	info, err := s.client.StatObject(ctx, dstBucket, dstKey, minio.StatObjectOptions{})
	if err != nil {
		return 0, fmt.Errorf("读取复制对象 %s/%s 元数据失败: %w", dstBucket, dstKey, err)
	}
	if info.Size < 0 {
		return 0, fmt.Errorf("复制对象 %s/%s 大小非法: %d", dstBucket, dstKey, info.Size)
	}
	return info.Size, nil
}

// BucketCode 返回代码桶名。
func (s *Storage) BucketCode() string { return s.bucketCode }

// BucketAttach 返回附件桶名。
func (s *Storage) BucketAttach() string { return s.bucketAttach }

// BucketReport 返回报告桶名。
func (s *Storage) BucketReport() string { return s.bucketReport }

// BucketBackup 返回备份桶名。
func (s *Storage) BucketBackup() string { return s.bucketBackup }
