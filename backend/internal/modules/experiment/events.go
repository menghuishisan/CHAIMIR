// experiment events 文件负责订阅跨模块事件、解码载荷并转交 service 处理。
package experiment

import (
	"context"
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/eventbus"
)

const experimentEventQueue = "experiment-workers"

// SubscribeEvents 注册实验模块需要消费的跨模块事件。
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
		{contracts.SubjectJudgeCompleted, handleJudgeCompletedEvent(svc)},
		{contracts.SubjectJudgeFailed, handleJudgeFailedEvent(svc)},
		{contracts.SubjectSandboxRecycled, handleSandboxRecycledEvent(svc)},
		{contracts.SubjectSandboxFailed, handleSandboxFailedEvent(svc)},
		{contracts.SubjectTeachingCourseEnded, handleCourseEndedEvent(svc)},
	} {
		if err := bus.Subscribe(event.subject, experimentEventQueue, event.handle); err != nil {
			return fmt.Errorf("订阅 experiment 事件 %s 失败: %w", event.subject, err)
		}
	}
	return nil
}

// handleSandboxFailedEvent 解码 M2 启动或个性化初始化失败事件。
func handleSandboxFailedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.SandboxFailedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrExperimentInstanceInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrExperimentSourceRefInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), "experiment:") {
			return nil
		}
		return svc.HandleSandboxFailed(ctx, event)
	}
}

// handleJudgeCompletedEvent 解码 M3 判题完成事件。
func handleJudgeCompletedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.JudgeCompletedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrExperimentCheckpointInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrExperimentCheckpointInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), contracts.JudgeSourceScopeExperiment+":") {
			return nil
		}
		return svc.HandleJudgeCompleted(ctx, event)
	}
}

// handleJudgeFailedEvent 解码 M3 判题失败事件。
func handleJudgeFailedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.JudgeFailedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrExperimentCheckpointInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrExperimentCheckpointInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), contracts.JudgeSourceScopeExperiment+":") {
			return nil
		}
		return svc.HandleJudgeFailed(ctx, event)
	}
}

// handleSandboxRecycledEvent 解码 M2 沙箱回收事件。
func handleSandboxRecycledEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.SandboxRecycledEvent
		if err := eventbus.Decode(data, &event, apperr.ErrExperimentInstanceInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrExperimentSourceRefInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), "experiment:") {
			return nil
		}
		return svc.HandleSandboxRecycled(ctx, event)
	}
}

// handleCourseEndedEvent 解码 M6 课程结束事件。
func handleCourseEndedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.TeachingCourseEndedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrExperimentInstanceInvalid); err != nil {
			return err
		}
		return svc.HandleCourseEnded(ctx, event)
	}
}
