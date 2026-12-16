// contest events 文件负责订阅跨模块事件、解码载荷并转交 service 处理。
package contest

import (
	"context"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/eventbus"
)

const contestEventQueue = "contest-workers"

// SubscribeEvents 注册竞赛模块需要消费的跨模块事件。
func SubscribeEvents(bus eventbus.Bus, svc *Service) error {
	if bus == nil {
		return apperr.ErrEventBusMissing
	}
	if svc == nil {
		return apperr.ErrEventServiceMissing
	}
	if err := bus.Subscribe(contracts.SubjectJudgeCompleted, contestEventQueue, handleJudgeCompletedEvent(svc)); err != nil {
		return apperr.ErrContestEventSubscribeFailed.WithCause(err)
	}
	if err := bus.Subscribe(contracts.SubjectJudgeFailed, contestEventQueue, handleJudgeFailedEvent(svc)); err != nil {
		return apperr.ErrContestEventSubscribeFailed.WithCause(err)
	}
	if err := bus.Subscribe(contracts.SubjectSandboxImageRevoked, contestEventQueue, handleSandboxImageRevokedEvent(svc)); err != nil {
		return apperr.ErrContestEventSubscribeFailed.WithCause(err)
	}
	if err := bus.SubscribeFanout(contracts.SubjectContestSandboxSessionsRevoked, handleContestSandboxSessionsRevoked(svc)); err != nil {
		return apperr.ErrContestEventSubscribeFailed.WithCause(err)
	}
	return nil
}

// handleSandboxImageRevokedEvent pauses affected contests before resource cleanup finishes.
func handleSandboxImageRevokedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.SandboxImageRevokedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrContestEventPayloadInvalid); err != nil {
			return err
		}
		return svc.HandleSandboxImageRevoked(ctx, event)
	}
}

// handleContestSandboxSessionsRevoked 关闭当前副本上绑定到撤销授权的连接。
func handleContestSandboxSessionsRevoked(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		if svc == nil || svc.sessions == nil {
			return apperr.ErrSandboxToolProxyUnavailable
		}
		var event contracts.ContestSandboxSessionsRevokedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrContestEventPayloadInvalid); err != nil {
			return err
		}
		if event.TenantID <= 0 || len(event.Sessions) == 0 {
			return apperr.ErrContestEventPayloadInvalid
		}
		return closeContestSandboxSessions(svc.sessions, event.Sessions)
	}
}

// handleJudgeCompletedEvent 解码 M3 判题完成事件。
func handleJudgeCompletedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.JudgeCompletedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrContestEventPayloadInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrContestEventPayloadInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), "contest:") {
			return nil
		}
		if strings.Contains(event.SourceRef, ":submission:") {
			return svc.HandleSolveJudgeCompleted(ctx, event)
		}
		if strings.Contains(event.SourceRef, ":battle:") {
			return svc.HandleBattleJudgeCompleted(ctx, event)
		}
		return apperr.ErrContestEventSourceMismatch
	}
}

// handleJudgeFailedEvent 解码 M3 判题失败事件。
func handleJudgeFailedEvent(svc *Service) eventbus.Handler {
	return func(ctx context.Context, data []byte) error {
		var event contracts.JudgeFailedEvent
		if err := eventbus.Decode(data, &event, apperr.ErrContestEventPayloadInvalid); err != nil {
			return err
		}
		if !auth.ValidSourceRef(event.SourceRef) {
			return apperr.ErrContestEventPayloadInvalid
		}
		if !strings.HasPrefix(strings.TrimSpace(event.SourceRef), "contest:") {
			return nil
		}
		if strings.Contains(event.SourceRef, ":submission:") {
			return svc.HandleSolveJudgeFailed(ctx, event)
		}
		if strings.Contains(event.SourceRef, ":battle:") {
			return svc.HandleBattleJudgeFailed(ctx, event)
		}
		return apperr.ErrContestEventSourceMismatch
	}
}
