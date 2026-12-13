// transfer row_convert 文件负责统一导入导出任务的 sqlc 行模型转换。
package transfer

import (
	"fmt"

	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/transfer/internal/sqlcgen"
)

// taskFromRow 把 transfer_task 数据库行转换为基础层任务快照。
func taskFromRow(row sqlcgen.TransferTask) (Task, error) {
	status, err := statusFromCode(row.Status)
	if err != nil {
		return Task{}, err
	}
	artifact := Artifact{ObjectRef: row.ArtifactRef, Size: row.ArtifactSize}
	if row.ArtifactRef != "" {
		artifact.ContentType, artifact.FileName = row.ContentType, row.FileName
	}
	return Task{
		TaskID:           row.ID,
		Input:            row.Input,
		TenantID:         pgtypex.Int8Value(row.TenantID),
		AccountID:        row.AccountID,
		Subject:          row.Subject,
		Status:           status,
		ContentType:      row.ContentType,
		FileName:         row.FileName,
		AttemptCount:     int(row.AttemptCount),
		MaxAttempts:      int(row.MaxAttempts),
		LastError:        row.LastError,
		Artifact:         artifact,
		CreatedAt:        timex.FromTimestamptz(row.CreatedAt),
		CompletedAt:      timex.FromTimestamptz(row.CompletedAt),
		NextAttemptAfter: timex.FromTimestamptz(row.NextAttemptAfter),
		LeaseToken:       row.LeaseToken,
		LeaseUntil:       timex.FromTimestamptz(row.LeaseUntil),
	}, nil
}

// tasksFromRows 批量转换 transfer_task 行结果。
func tasksFromRows(rows []sqlcgen.TransferTask) ([]Task, error) {
	out := make([]Task, 0, len(rows))
	for _, row := range rows {
		item, err := taskFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func statusCode(status Status) int16 {
	switch status {
	case StatusPending:
		return 1
	case StatusRunning:
		return 2
	case StatusRetrying:
		return 3
	case StatusSucceeded:
		return 4
	case StatusFailed:
		return 5
	default:
		return 0
	}
}

func statusFromCode(code int16) (Status, error) {
	switch code {
	case 1:
		return StatusPending, nil
	case 2:
		return StatusRunning, nil
	case 3:
		return StatusRetrying, nil
	case 4:
		return StatusSucceeded, nil
	case 5:
		return StatusFailed, nil
	default:
		return "", fmt.Errorf("unknown transfer status code %d", code)
	}
}
