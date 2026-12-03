package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/apperr"
	"chaimir/pkg/snowflake"

	"github.com/google/uuid"
)

var errTaskNotClaimable = errors.New("导入导出任务当前不可领取")

// Service 是统一导入导出中心对模块和 HTTP 层暴露的生产服务。
type Service struct {
	store          Store
	ids            snowflake.Generator
	manager        Manager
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
	Store          Store
	IDs            snowflake.Generator
	Manager        Manager
	Files          fileService
	Storage        exportObjects
	CleanupTimeout time.Duration
}

// TaskListQuery 描述 HTTP/API 查询任务列表的条件。
type TaskListQuery struct {
	TenantID  int64
	AccountID int64
	Channel   Channel
	Status    Status
	Page      int
	Size      int
}

// DownloadGrantDTO 是签发给前端的统一下载授权响应。
type DownloadGrantDTO struct {
	Token     string  `json:"token"`
	Task      TaskDTO `json:"task"`
	ExpiresAt string  `json:"expires_at"`
}

// TaskDTO 是统一导入导出任务的用户向快照。
type TaskDTO struct {
	TaskID              string `json:"task_id"`
	Channel             string `json:"channel"`
	Subject             string `json:"subject"`
	Status              string `json:"status"`
	ContentType         string `json:"content_type,omitempty"`
	FileName            string `json:"file_name"`
	AttemptCount        int    `json:"attempt_count"`
	MaxAttempts         int    `json:"max_attempts"`
	ArtifactSize        int64  `json:"artifact_size,omitempty"`
	ArtifactContentType string `json:"artifact_content_type,omitempty"`
	ArtifactFileName    string `json:"artifact_file_name,omitempty"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
	CompletedAt         string `json:"completed_at,omitempty"`
	NextAttemptAfter    string `json:"next_attempt_after,omitempty"`
}

// NewService 构造统一导入导出中心服务。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Store == nil {
		return nil, fmt.Errorf("transfer service 缺少 store")
	}
	if deps.IDs == nil {
		return nil, fmt.Errorf("transfer service 缺少 ID 生成器")
	}
	if err := deps.Manager.validateConfig(); err != nil {
		return nil, err
	}
	if deps.Files == nil || deps.Storage == nil || deps.CleanupTimeout <= 0 {
		return nil, fmt.Errorf("transfer service 缺少文件服务、对象存储或有效的清理超时")
	}
	return &Service{store: deps.Store, ids: deps.IDs, manager: deps.Manager, files: deps.Files, objects: deps.Storage, cleanupTimeout: deps.CleanupTimeout}, nil
}

// CreateTask 在调用方同作用域的业务事务中持久化导入导出任务。
func (s *Service) CreateTask(ctx context.Context, req NewTaskRequest) (Task, error) {
	if req.TaskID == 0 {
		req.TaskID = s.ids.Generate()
	}
	task, err := s.manager.NewTask(req)
	if err != nil {
		return Task{}, apperr.ErrTransferTaskInvalid.WithCause(err)
	}
	created, err := s.store.CreateTask(ctx, task)
	if err != nil {
		return Task{}, err
	}
	return created, nil
}

// GetTask 读取单个任务。
func (s *Service) GetTask(ctx context.Context, tenantID, taskID int64) (Task, error) {
	if tenantID < 0 || taskID <= 0 {
		return Task{}, apperr.ErrTransferTaskInvalid
	}
	return s.store.GetTask(ctx, tenantID, taskID)
}

// ListTasks 查询当前账号的导入导出任务,返回当前页、总记录数与规范化后的分页参数。
func (s *Service) ListTasks(ctx context.Context, query TaskListQuery) ([]Task, int64, int, int, pagex.Facets, error) {
	if query.TenantID < 0 || query.AccountID <= 0 {
		return nil, 0, 0, 0, nil, apperr.ErrTransferTaskInvalid
	}
	if query.Channel != "" {
		if err := validateChannel(query.Channel); err != nil {
			return nil, 0, 0, 0, nil, apperr.ErrTransferTaskInvalid.WithCause(err)
		}
	}
	if query.Status != "" && !validStatus(query.Status) {
		return nil, 0, 0, 0, nil, apperr.ErrTransferTaskInvalid
	}
	page, size := pagex.Normalize(query.Page, query.Size)
	limit, offset := pagex.LimitOffset(page, size)
	items, total, byChannel, err := s.store.ListTasks(ctx, ListTasksQuery{
		TenantID:  query.TenantID,
		AccountID: query.AccountID,
		Channel:   query.Channel,
		Status:    query.Status,
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		return nil, 0, 0, 0, nil, err
	}
	return items, total, page, size, pagex.Facets{"channel": byChannel}, nil
}

// ExportSchedule 指示调用方结束请求，或在指定时刻（零值为常规轮询）复查。
type ExportSchedule struct {
	Finished  bool
	NextCheck time.Time
}

// ProcessExport 处理一次导出请求；即使失败也返回调用方应采取的调度决定。
func (s *Service) ProcessExport(ctx context.Context, tenantID, taskID int64, build func(context.Context) ([]byte, error)) (ExportSchedule, error) {
	if tenantID < 0 || taskID <= 0 || build == nil {
		return ExportSchedule{}, apperr.ErrTransferTaskInvalid
	}
	task, err := s.store.ClaimTask(ctx, tenantID, taskID, uuid.NewString(), s.manager.Config.LeaseDuration)
	if errors.Is(err, errTaskNotClaimable) {
		return s.exportSchedule(ctx, tenantID, taskID)
	}
	if err != nil {
		return ExportSchedule{}, err
	}
	if err := s.runExport(ctx, task, build); err != nil {
		failed, writeErr := s.store.FailTask(ctx, task, strings.TrimSpace(err.Error()), s.manager.Config.RetryDelay)
		if writeErr != nil {
			return ExportSchedule{}, errors.Join(err, writeErr)
		}
		if failed.Status == StatusFailed {
			return ExportSchedule{Finished: true}, err
		}
		return ExportSchedule{NextCheck: failed.NextAttemptAfter}, err
	}
	return ExportSchedule{Finished: true}, nil
}

func (s *Service) exportSchedule(ctx context.Context, tenantID, taskID int64) (ExportSchedule, error) {
	task, err := s.store.GetTask(ctx, tenantID, taskID)
	if errors.Is(err, apperr.ErrTransferTaskNotFound) {
		return ExportSchedule{Finished: true}, nil
	}
	if err != nil {
		return ExportSchedule{}, err
	}
	switch task.Status {
	case StatusSucceeded, StatusFailed:
		return ExportSchedule{Finished: true}, nil
	case StatusRetrying:
		return ExportSchedule{NextCheck: task.NextAttemptAfter}, nil
	case StatusRunning:
		return ExportSchedule{NextCheck: task.LeaseUntil}, nil
	default:
		return ExportSchedule{}, nil
	}
}

func (s *Service) runWithLease(ctx context.Context, task Task, run func(context.Context) error) error {
	if task.TenantID < 0 || task.TaskID <= 0 || task.Status != StatusRunning || strings.TrimSpace(task.LeaseToken) == "" || run == nil {
		return apperr.ErrTransferTaskInvalid
	}
	leaseDuration := s.manager.Config.LeaseDuration
	if leaseDuration < 3*time.Second {
		return apperr.ErrTransferTaskInvalid
	}
	started, lost, err := background.WithRenewal(ctx, leaseDuration, func(ctx context.Context) (bool, error) {
		return s.store.RenewTaskLease(ctx, task.TenantID, task.TaskID, task.LeaseToken, leaseDuration)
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

func (s *Service) runExport(ctx context.Context, task Task, build func(context.Context) ([]byte, error)) error {
	if task.AccountID <= 0 || task.Channel != ChannelExport {
		return apperr.ErrTransferTaskInvalid
	}
	var plan storage.UploadPlan
	err := s.runWithLease(ctx, task, func(workCtx context.Context) error {
		data, err := build(workCtx)
		if err != nil {
			return err
		}
		name, err := leaseArtifactFileName(task.FileName, task.LeaseToken)
		if err != nil {
			return err
		}
		req := storage.PlanUploadRequest{
			TenantID: task.TenantID, AccountID: task.AccountID, AllowPlatformScope: task.TenantID == 0,
			Module: "transfer", ResourceType: string(ChannelExport), ResourceID: ids.Format(task.TaskID),
			FileName: name, ContentType: task.ContentType, ExpectedBucket: s.objects.BucketReport(), AllowedFileName: true, Content: data,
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
		_, err = s.store.completeTask(ctx, task, Artifact{ObjectRef: plan.ObjectRef, Size: plan.Size, ContentType: task.ContentType, FileName: task.FileName})
		registrationUncertain = errors.Is(err, db.ErrCommitOutcomeUnknown)
	}
	if err == nil || plan.Key == "" {
		return err
	}
	return storage.CompensateUpload(ctx, s.cleanupTimeout, err, registrationUncertain, func(ctx context.Context) error {
		return s.objects.Delete(ctx, plan.Bucket, plan.Key)
	})
}

// BuildDownloadGrant 校验任务归属，并把下载授权绑定到申请账号。
func (s *Service) BuildDownloadGrant(ctx context.Context, tenantID, taskID, accountID int64, tenantAdmin bool) (DownloadGrantDTO, error) {
	task, err := s.GetTask(ctx, tenantID, taskID)
	if err != nil {
		return DownloadGrantDTO{}, err
	}
	if err := EnsureTaskOwner(task, tenantID, accountID, tenantAdmin); err != nil {
		return DownloadGrantDTO{}, err
	}
	if task.Status != StatusSucceeded || strings.TrimSpace(task.Artifact.ObjectRef) == "" {
		return DownloadGrantDTO{}, apperr.ErrTransferTaskNotDownloadable
	}
	token, grant, err := s.files.IssueDownloadGrant(storage.IssueDownloadGrantRequest{
		TenantID:           task.TenantID,
		ResourceTenantID:   task.TenantID,
		AccountID:          accountID,
		AllowPlatformScope: task.TenantID == 0,
		ObjectRef:          task.Artifact.ObjectRef,
		Module:             "transfer",
		ResourceType:       string(task.Channel),
		ResourceID:         ids.Format(task.TaskID),
	})
	if err != nil {
		return DownloadGrantDTO{}, apperr.AsAppError(err)
	}
	return DownloadGrantDTO{Token: token, Task: TaskToDTO(task), ExpiresAt: timex.RFC3339OrEmpty(grant.ExpiresAt)}, nil
}

// EnsureTaskOwner 校验任务访问者必须在同租户内,且只能读本人任务或由租户管理员读取。
func EnsureTaskOwner(task Task, tenantID, accountID int64, tenantAdmin bool) error {
	if task.TenantID != tenantID {
		return apperr.ErrTransferTaskForbidden
	}
	if task.AccountID != accountID && !tenantAdmin {
		return apperr.ErrTransferTaskForbidden
	}
	return nil
}

// TaskToDTO 把基础层任务快照转换成外部 JSON 安全 ID。
func TaskToDTO(task Task) TaskDTO {
	return TaskDTO{
		TaskID:              ids.Format(task.TaskID),
		Channel:             string(task.Channel),
		Subject:             task.Subject,
		Status:              string(task.Status),
		ContentType:         task.ContentType,
		FileName:            task.FileName,
		AttemptCount:        task.AttemptCount,
		MaxAttempts:         task.MaxAttempts,
		ArtifactSize:        task.Artifact.Size,
		ArtifactContentType: task.Artifact.ContentType,
		ArtifactFileName:    task.Artifact.FileName,
		CreatedAt:           timex.RFC3339OrEmpty(task.CreatedAt),
		UpdatedAt:           timex.RFC3339OrEmpty(task.UpdatedAt),
		CompletedAt:         timex.RFC3339OrEmpty(task.CompletedAt),
		NextAttemptAfter:    timex.RFC3339OrEmpty(task.NextAttemptAfter),
	}
}

// TasksToDTO 批量转换任务快照。
func TasksToDTO(tasks []Task) []TaskDTO {
	out := make([]TaskDTO, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, TaskToDTO(task))
	}
	return out
}

// validStatus 限制统一导入导出任务的公开过滤状态。
func validStatus(status Status) bool {
	switch status {
	case StatusPending, StatusRunning, StatusRetrying, StatusSucceeded, StatusFailed:
		return true
	default:
		return false
	}
}

// AlertMetrics 为运维告警读取导入导出最终失败数量。
func (s *Service) AlertMetrics(ctx context.Context, q contracts.AlertMetricQuery) (map[string]float64, error) {
	n, err := s.store.CountFailures(ctx, q)
	if err != nil {
		return nil, err
	}
	return map[string]float64{"transfer.failed_count": float64(n)}, nil
}
