package transfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/logging"
	"chaimir/pkg/snowflake"
)

var errTaskNotClaimable = errors.New("导入导出任务当前不可领取")

// Service 是统一导入导出中心对模块和 HTTP 层暴露的生产服务。
type Service struct {
	store          *store
	ids            snowflake.Generator
	config         Config
	files          fileService
	objects        exportObjects
	cleanupTimeout time.Duration
}

type fileService interface {
	PlanUpload(context.Context, storage.PlanUploadRequest) (storage.UploadPlan, error)
	IssueDownloadGrant(storage.IssueDownloadGrantRequest) (string, storage.DownloadGrant, error)
}

type exportObjects interface {
	BucketReport() string
	Put(context.Context, string, string, io.Reader, int64, string) error
	Delete(context.Context, string, string) error
}

// ServiceDeps 描述统一导入导出中心服务的装配依赖。
type ServiceDeps struct {
	Store          *store
	IDs            snowflake.Generator
	Config         Config
	Files          fileService
	Storage        exportObjects
	CleanupTimeout time.Duration
}

// downloadGrantDTO 是签发给前端的统一下载授权响应。
type downloadGrantDTO struct {
	Token     string  `json:"token"`
	Task      TaskDTO `json:"task"`
	ExpiresAt string  `json:"expires_at"`
}

// TaskDTO 是统一导入导出任务的用户向快照。
type TaskDTO struct {
	TaskID              ids.ID `json:"task_id"`
	Subject             string `json:"subject"`
	Status              Status `json:"status"`
	ContentType         string `json:"content_type,omitempty"`
	FileName            string `json:"file_name"`
	AttemptCount        int    `json:"attempt_count"`
	MaxAttempts         int    `json:"max_attempts"`
	ArtifactSize        int64  `json:"artifact_size,omitempty"`
	ArtifactContentType string `json:"artifact_content_type,omitempty"`
	ArtifactFileName    string `json:"artifact_file_name,omitempty"`
	CreatedAt           string `json:"created_at"`
	CompletedAt         string `json:"completed_at,omitempty"`
	NextAttemptAfter    string `json:"next_attempt_after,omitempty"`
}

// NewService 构造统一导入导出中心服务。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Store == nil {
		return nil, fmt.Errorf("transfer service 缺少任务仓储")
	}
	if deps.IDs == nil {
		return nil, fmt.Errorf("transfer service 缺少 ID 生成器")
	}
	if err := deps.Config.validate(); err != nil {
		return nil, err
	}
	if deps.Files == nil || deps.Storage == nil || deps.CleanupTimeout <= 0 {
		return nil, fmt.Errorf("transfer service 缺少文件服务、对象存储或有效的清理超时")
	}
	return &Service{store: deps.Store, ids: deps.IDs, config: deps.Config, files: deps.Files, objects: deps.Storage, cleanupTimeout: deps.CleanupTimeout}, nil
}

// CreateTask 在调用方同作用域的业务事务中创建任务，只返回公开快照。
func (s *Service) CreateTask(ctx context.Context, req NewTaskRequest) (TaskDTO, error) {
	id, err := taskIdentity(ctx)
	if err != nil {
		return TaskDTO{}, err
	}
	if strings.TrimSpace(req.Subject) == "" {
		return TaskDTO{}, apperr.ErrTransferTaskInvalid.WithCause(fmt.Errorf("导入导出任务缺少 subject"))
	}
	fileName, err := storage.UploadFileName(req.FileName)
	if err != nil {
		return TaskDTO{}, apperr.ErrTransferTaskInvalid.WithCause(err)
	}
	input := bytes.TrimSpace(req.Input)
	if len(input) == 0 || input[0] != '{' || !jsontext.Value(input).IsValid() {
		return TaskDTO{}, apperr.ErrTransferTaskInvalid.WithCause(fmt.Errorf("导入导出任务输入必须为 JSON 对象"))
	}

	task, err := s.store.createTask(ctx, taskSnapshot{
		Input:       input,
		TaskID:      s.ids.Generate(),
		TenantID:    id.TenantID,
		AccountID:   id.AccountID,
		Subject:     strings.TrimSpace(req.Subject),
		Status:      StatusPending,
		ContentType: strings.TrimSpace(req.ContentType),
		FileName:    fileName,
		MaxAttempts: s.config.MaxAttempts,
	})
	if err != nil {
		return TaskDTO{}, err
	}
	return task.dto(), nil
}

func (s *Service) listTasks(ctx context.Context, status Status, page, size int) ([]TaskDTO, int64, error) {
	id, err := taskIdentity(ctx)
	if err != nil {
		return nil, 0, err
	}
	limit, offset := pagex.LimitOffset(page, size)
	return s.store.listTasks(ctx, id.TenantID, id.AccountID, status, limit, offset)
}

// RunDueExports 只扫描本类到期任务，单项失败不阻断本轮后续任务。
func (s *Service) RunDueExports(ctx context.Context, subject string, batchSize int, build func(context.Context, ExportInput) ([]byte, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	limit, ok := intx.Int32(batchSize)
	subject = strings.TrimSpace(subject)
	if !ok || limit <= 0 || subject == "" || build == nil {
		return apperr.ErrTransferTaskInvalid
	}
	keys, err := s.store.listDueExports(ctx, subject, limit)
	if err != nil {
		return errors.Join(err, ctx.Err())
	}
	var failures error
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		if err := s.processExport(ctx, subject, key, build); err != nil {
			failures = errors.Join(failures, fmt.Errorf("导出失败 subject=%s tenant_id=%d task_id=%d: %w", subject, key.TenantID, key.TaskID, err))
		}
	}
	return errors.Join(failures, ctx.Err())
}

func (s *Service) processExport(ctx context.Context, subject string, key taskKey, build func(context.Context, ExportInput) ([]byte, error)) error {
	task, err := s.store.claimTask(ctx, subject, key, rand.Text(), s.config.LeaseDuration)
	if errors.Is(err, errTaskNotClaimable) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.runExport(ctx, task, build); err != nil {
		writeErr := s.store.failTask(ctx, task, logging.ErrorText(err), s.config.RetryDelay)
		return errors.Join(err, writeErr)
	}
	return nil
}

func (s *Service) runWithLease(ctx context.Context, task taskSnapshot, run func(context.Context) error) error {
	if task.TenantID < 0 || task.TaskID <= 0 || task.Status != StatusRunning || strings.TrimSpace(task.leaseToken) == "" || run == nil {
		return apperr.ErrTransferTaskInvalid
	}
	leaseDuration := s.config.LeaseDuration
	if leaseDuration < 3*time.Second {
		return apperr.ErrTransferTaskInvalid
	}
	started, lost, err := background.WithRenewal(ctx, leaseDuration, func(ctx context.Context) (bool, error) {
		return s.store.renewTaskLease(ctx, task.TenantID, task.TaskID, task.leaseToken, leaseDuration)
	}, run)
	if !started {
		if err != nil {
			return fmt.Errorf("确认导入导出任务租约失败: %w", err)
		}
		return fmt.Errorf("导入导出任务租约已失效")
	}
	if lost {
		return fmt.Errorf("续租导入导出任务失败: %w", err)
	}
	return err
}

func (s *Service) runExport(ctx context.Context, task taskSnapshot, build func(context.Context, ExportInput) ([]byte, error)) error {
	if task.AccountID <= 0 {
		return apperr.ErrTransferTaskInvalid
	}
	var plan storage.UploadPlan
	err := s.runWithLease(ctx, task, func(workCtx context.Context) error {
		data, err := build(workCtx, ExportInput{TenantID: task.TenantID, AccountID: task.AccountID, Input: task.Input})
		if err != nil {
			return err
		}
		name, err := leaseArtifactFileName(task.FileName, task.leaseToken)
		if err != nil {
			return err
		}
		req := storage.PlanUploadRequest{
			TenantID: task.TenantID, AccountID: task.AccountID, AllowPlatformScope: task.TenantID == 0,
			Module: "transfer", ResourceType: "export", ResourceID: ids.Format(task.TaskID),
			FileName: name, ContentType: task.ContentType, ExpectedBucket: s.objects.BucketReport(), Content: data,
		}
		if task.ContentType == upload.XLSXContentType {
			req.KindValidator = func(name, contentType string, data []byte) bool {
				return upload.CSVOrXLSXKind(name, contentType, data) == upload.KindXLSX
			}
		}
		plan, err = s.files.PlanUpload(workCtx, req)
		if err != nil {
			return err
		}
		return s.objects.Put(workCtx, plan.Bucket, plan.Key, bytes.NewReader(data), plan.Size, plan.ContentType)
	})
	registrationUncertain := false
	if err == nil {
		err = s.store.completeTask(ctx, task, plan.ObjectRef, plan.Size)
		registrationUncertain = errors.Is(err, storeerr.ErrCommitOutcomeUnknown)
	}
	if err == nil || plan.Key == "" {
		return err
	}
	return storage.CompensateUpload(ctx, s.cleanupTimeout, err, registrationUncertain, func(ctx context.Context) error {
		return s.objects.Delete(ctx, plan.Bucket, plan.Key)
	})
}

func taskIdentity(ctx context.Context) (tenant.Identity, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil {
		return tenant.Identity{}, err
	}
	if id.IsSystem || (!id.IsPlatform && id.TenantID <= 0) {
		return tenant.Identity{}, apperr.ErrUnauthorized
	}
	if id.IsPlatform {
		id.TenantID = 0
	}
	return id, nil
}

func (s *Service) accessibleTask(ctx context.Context, taskID int64) (taskSnapshot, int64, error) {
	id, err := taskIdentity(ctx)
	if err != nil {
		return taskSnapshot{}, 0, err
	}
	if taskID <= 0 {
		return taskSnapshot{}, 0, apperr.ErrTransferTaskInvalid
	}
	task, err := s.store.getTask(ctx, id.TenantID, taskID)
	if err != nil {
		return taskSnapshot{}, 0, err
	}
	if task.AccountID != id.AccountID && !auth.IsSchoolAdmin(ctx) {
		return taskSnapshot{}, 0, apperr.ErrTransferTaskForbidden
	}
	return task, id.AccountID, nil
}

func (s *Service) downloadGrant(ctx context.Context, taskID int64) (downloadGrantDTO, error) {
	task, viewerID, err := s.accessibleTask(ctx, taskID)
	if err != nil {
		return downloadGrantDTO{}, err
	}

	if task.Status != StatusSucceeded || strings.TrimSpace(task.artifactRef) == "" {
		return downloadGrantDTO{}, apperr.ErrTransferTaskNotDownloadable
	}
	token, grant, err := s.files.IssueDownloadGrant(storage.IssueDownloadGrantRequest{
		TenantID:           task.TenantID,
		ResourceTenantID:   task.TenantID,
		AccountID:          viewerID,
		AllowPlatformScope: task.TenantID == 0,
		ObjectRef:          task.artifactRef,
		Module:             "transfer",
		ResourceType:       "export",
		ResourceID:         ids.Format(task.TaskID),
	})
	if err != nil {
		return downloadGrantDTO{}, apperr.AsAppError(err)
	}
	return downloadGrantDTO{Token: token, Task: task.dto(), ExpiresAt: timex.RFC3339OrEmpty(grant.ExpiresAt)}, nil
}

// AlertMetrics 为运维告警读取导入导出最终失败数量。
func (s *Service) AlertMetrics(ctx context.Context, q contracts.AlertMetricQuery) (map[string]float64, error) {
	n, err := s.store.countFailures(ctx, q)
	if err != nil {
		return nil, err
	}
	return map[string]float64{"transfer.failed_count": float64(n)}, nil
}
