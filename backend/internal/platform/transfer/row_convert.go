package transfer

import (
	"fmt"
	"slices"

	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/timex"
)

var taskStatuses = [...]Status{"", StatusPending, StatusRunning, StatusRetrying, StatusSucceeded, StatusFailed}

func statusFromCode(code int16) (Status, error) {
	if code <= 0 || int(code) >= len(taskStatuses) {
		return "", fmt.Errorf("unknown transfer status code %d", code)
	}
	return taskStatuses[code], nil
}

func statusCode(status Status) int16 { return int16(slices.Index(taskStatuses[:], status)) }

func (task taskSnapshot) dto() TaskDTO {
	out := TaskDTO{
		TaskID:           ids.ID(task.TaskID),
		Subject:          task.Subject,
		Status:           task.Status,
		ContentType:      task.ContentType,
		FileName:         task.FileName,
		AttemptCount:     task.AttemptCount,
		MaxAttempts:      task.MaxAttempts,
		ArtifactSize:     task.ArtifactSize,
		CreatedAt:        timex.RFC3339OrEmpty(task.CreatedAt),
		CompletedAt:      timex.RFC3339OrEmpty(task.CompletedAt),
		NextAttemptAfter: timex.RFC3339OrEmpty(task.NextAttemptAfter),
	}
	if task.Status == StatusSucceeded {
		out.ArtifactContentType = task.ContentType
		out.ArtifactFileName = task.FileName
	}
	return out
}
