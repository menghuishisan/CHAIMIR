// transfer 提供统一导入导出中心的通用任务模型、重试语义和下载中心边界。
package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"chaimir/internal/platform/storage"
)

// leaseArtifactFileName 为每次任务租约生成稳定且不暴露租约值的内部产物文件名。
// 任务资源前缀仍保持 taskID,因此下载授权契约不变;租约摘要避免过期 worker 与新 worker 竞写同一对象。
func leaseArtifactFileName(fileName, leaseToken string) (string, error) {
	fileName, err := storage.UploadFileName(fileName)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(leaseToken) == "" {
		return "", fmt.Errorf("导出任务缺少执行租约")
	}
	digest := sha256.Sum256([]byte(leaseToken))
	ext := filepath.Ext(fileName)
	stem := strings.TrimSuffix(fileName, ext)
	return stem + "." + hex.EncodeToString(digest[:8]) + ext, nil
}

// Status 表示统一导入导出任务的生命周期状态。
type Status string

const (
	// StatusPending 表示任务已创建但尚未执行。
	StatusPending Status = "pending"
	// StatusRunning 表示任务正在执行。
	StatusRunning Status = "running"
	// StatusRetrying 表示任务失败后等待下一次重试。
	StatusRetrying Status = "retrying"
	// StatusSucceeded 表示任务成功完成并产生可下载产物。
	StatusSucceeded Status = "succeeded"
	// StatusFailed 表示任务已重试耗尽并进入最终失败态。
	StatusFailed Status = "failed"
)

// Config 描述统一导入导出中心的重试边界。
type Config struct {
	MaxAttempts   int
	RetryDelay    time.Duration
	LeaseDuration time.Duration
}

// Exporter 供模块在授权事务中创建任务并按自身计划运行一批导出。
type Exporter interface {
	CreateTask(context.Context, NewTaskRequest) (TaskDTO, error)
	RunDueExports(context.Context, string, int, func(context.Context, ExportInput) ([]byte, error)) error
}

// ExportInput 仅向生成函数提供已领取任务的发起身份和输入。
type ExportInput struct {
	TenantID, AccountID int64
	Input               []byte
}

type taskKey struct{ TenantID, TaskID int64 }

type taskSnapshot struct {
	Input            []byte
	TaskID           int64
	TenantID         int64
	AccountID        int64
	Subject          string
	Status           Status
	ContentType      string
	FileName         string
	AttemptCount     int
	MaxAttempts      int
	artifactRef      string
	ArtifactSize     int64
	CreatedAt        time.Time
	CompletedAt      time.Time
	NextAttemptAfter time.Time
	leaseToken       string
}

// NewTaskRequest 描述创建统一导入导出任务所需的通用字段。
type NewTaskRequest struct {
	Input       []byte
	Subject     string
	FileName    string
	ContentType string
}

func (c Config) validate() error {
	if c.MaxAttempts <= 0 || c.MaxAttempts > math.MaxInt32 {
		return fmt.Errorf("统一导入导出中心最大尝试次数必须为正 int32")
	}
	if c.RetryDelay < time.Millisecond {
		return fmt.Errorf("统一导入导出中心重试间隔必须至少为 1 毫秒")
	}
	if c.LeaseDuration < 3*time.Second {
		return fmt.Errorf("统一导入导出中心任务租约时长必须至少为 3 秒")
	}
	return nil
}
