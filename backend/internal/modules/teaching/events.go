// teaching events 文件负责订阅跨模块事件、解码载荷并转交 service 处理。
package teaching

import (
	"context"
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/eventbus"
)

const teachingEventQueue = "teaching-workers"

// SubscribeEvents 注册教学模块需要消费的跨模块事件。
func SubscribeEvents(bus eventbus.Bus, svc *Service) error {
	if bus == nil {
		return apperr.ErrEventBusMissing
	}
	if svc == nil {
		return apperr.ErrEventServiceMissing
	}
	for _, event := range []struct {
		subject string
		handle  eventbus.Handler
	}{
		{contracts.SubjectExperimentCourseSourceChanged, handleExperimentSourceChangedEvent(svc)},
		{contracts.SubjectExperimentScored, handleExperimentScoredEvent(svc)},
		{contracts.SubjectJudgeCompleted, handleJudgeCompletedEvent(svc)},
		{contracts.SubjectJudgeFailed, handleJudgeFailedEvent(svc)},
		{contracts.SubjectGradeReviewLockChanged, handleGradeLockChangedEvent(svc)},
	} {
		if err := bus.Subscribe(event.subject, teachingEventQueue, event.handle); err != nil {
			return fmt.Errorf("订阅 teaching 事件 %s 失败: %w", event.subject, err)
		}
	}
	return nil
}

// handleExperimentSourceChangedEvent 解码 M7 的课程来源快照。
func handleExperimentSourceChangedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.ExperimentCourseSourceChangedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrTeachingGradeInvalid); err != nil {
			return err
		}
		return svc.HandleExperimentSourceChanged(ctx, event)
	}
}

// handleExperimentScoredEvent 解码 M7 的实际成员得分快照。
func handleExperimentScoredEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.ExperimentScoredEvent
		if err := eventbus.Decode(data, &event, apperr.ErrTeachingGradeInvalid); err != nil {
			return err
		}
		return svc.HandleExperimentScored(ctx, event)
	}
}

// handleJudgeCompletedEvent 解码 M3 判题完成事件。
func handleJudgeCompletedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.JudgeCompletedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrTeachingSubmissionInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrTeachingSubmissionInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), "teaching:") {
			return nil
		}
		return svc.HandleJudgeCompleted(ctx, event)
	}
}

// handleJudgeFailedEvent 解码 M3 判题失败事件。
func handleJudgeFailedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.JudgeFailedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrTeachingSubmissionInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrTeachingSubmissionInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), "teaching:") {
			return nil
		}
		return svc.HandleJudgeFailed(ctx, event)
	}
}

// handleGradeLockChangedEvent 解码 M11 成绩锁变化事件。
func handleGradeLockChangedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.GradeReviewLockChangedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrTeachingGradeInvalid); err != nil {
			return err
		}
		return svc.HandleGradeLockChanged(ctx, event)
	}
}
