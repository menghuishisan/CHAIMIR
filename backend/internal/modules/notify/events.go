// notify events 文件负责把统一事件总线接入 M10 通知发送和实时推送。
package notify

import (
	"context"
	"fmt"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/ids"
	"chaimir/pkg/apperr"
)

// SubscribeEvents registers M10 consumers, which the managed bus closes on shutdown.
func (s *Service) SubscribeEvents() error {
	if _, err := s.bus.SubscribeFanout(contracts.SubjectNotifyPushRequested, func(_ context.Context, data []byte) error {
		var evt contracts.NotifyPushRequestedEvent
		if err := eventbus.Decode(data, &evt, apperr.ErrNotifySubscribeInvalid); err != nil {
			return err
		}
		return s.deliverPush(evt)
	}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	if _, err := s.bus.Subscribe(contracts.SubjectIdentitySessionRevoked, "notify-session", func(ctx context.Context, data []byte) error {
		var evt contracts.IdentitySessionRevokedEvent
		if err := eventbus.Decode(data, &evt, apperr.ErrNotifySubscribeInvalid); err != nil {
			return err
		}
		return s.CloseSession(ctx, evt.TenantID, evt.AccountID)
	}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	if _, err := s.bus.Subscribe(contracts.SubjectNotifySendRequested, "notify-send", func(ctx context.Context, data []byte) error {
		var evt contracts.NotifySendRequestedEvent
		if err := eventbus.Decode(data, &evt, apperr.ErrNotifyRequestInvalid); err != nil {
			return err
		}
		return s.Send(ctx, contracts.NotifySendRequest{RequestID: evt.RequestID, TenantID: evt.TenantID, Type: evt.Type, Receivers: evt.Receivers, Params: evt.Params, Link: evt.Link})
	}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	if _, err := s.bus.Subscribe(contracts.SubjectExperimentScored, "notify-experiment-score", func(ctx context.Context, data []byte) error {
		var evt contracts.ExperimentScoredEvent
		if err := eventbus.Decode(data, &evt, apperr.ErrNotifyRequestInvalid); err != nil {
			return err
		}
		if _, ok := ids.Parse(strings.TrimSpace(evt.EventID)); !ok || evt.TenantID <= 0 || evt.ExperimentID <= 0 || strings.TrimSpace(evt.ExperimentName) == "" || evt.StudentID <= 0 || evt.ScoredAt.IsZero() {
			return apperr.ErrNotifyRequestInvalid
		}
		requestID := fmt.Sprintf("experiment:%04d:score:%s", evt.ScoredAt.Year(), evt.EventID)
		return s.Send(ctx, contracts.NotifySendRequest{RequestID: requestID, TenantID: evt.TenantID, Type: "experiment.completed", Receivers: []int64{evt.StudentID}, Params: map[string]string{"experiment": evt.ExperimentName}, Link: "/student/experiments/" + ids.Format(evt.ExperimentID)})
	}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	return nil
}
