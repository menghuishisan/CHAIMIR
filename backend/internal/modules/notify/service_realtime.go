// 校验实时订阅并转发业务负载。
package notify

import (
	"context"
	"encoding/json"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/apperr"
	"chaimir/pkg/logging"
)

// HandleSubscribe 处理交互式 WebSocket 订阅。
func (s *Service) HandleSubscribe(ctx context.Context, conn *ws.Conn, sessionID int64) error {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return err
	}
	loginID, err := s.logins.ResolveRealtimeLogin(ctx, id.TenantID, id.AccountID, sessionID)
	if err != nil {
		return err
	}
	if err := conn.BindAuthorizedSession(ws.SessionKey{TenantID: id.TenantID, AccountID: id.AccountID, LoginID: loginID}, func(ctx context.Context) error {
		return s.logins.ValidateRealtimeLogin(ctx, id.TenantID, id.AccountID, loginID)
	}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	inboxTopic := personalNotifyTopic(id.TenantID, id.AccountID)
	if err := s.hub.Subscribe(conn, inboxTopic); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	if err := conn.SendJSON(map[string]string{"type": "ready", "inbox_topic": inboxTopic}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	for {
		var msg SubscribeMessage
		if err := conn.ReadJSON(&msg); err != nil {
			return err
		}
		if strings.TrimSpace(msg.Action) != "subscribe" || len(msg.Topics) == 0 {
			return apperr.ErrNotifySubscribeInvalid
		}
		for _, topic := range msg.Topics {
			if err := s.authorizeTopic(ctx, id, topic); err != nil {
				return err
			}
			if err := s.hub.Subscribe(conn, strings.TrimSpace(topic)); err != nil {
				return apperr.ErrNotifyChannelUnavailable.WithCause(err)
			}
		}
		if err := conn.SendJSON(map[string]any{"type": "subscribed", "topics": msg.Topics}); err != nil {
			return apperr.ErrNotifyChannelUnavailable.WithCause(err)
		}
	}
}

// authorizeTopic 经业务契约复核榜单和实验进度权限，其余主题保持租户边界。
func (s *Service) authorizeTopic(ctx context.Context, id tenant.Identity, topic string) error {
	topic = strings.TrimSpace(topic)
	if matches := businessTopicPattern.FindStringSubmatch(topic); len(matches) == 5 && matches[2] == "experiment" && matches[4] == "progress" {
		tenantID, validTenant := ids.Parse(matches[1])
		instanceID, validInstance := ids.Parse(matches[3])
		if !validTenant || !validInstance || tenantID != id.TenantID || s.experiments == nil {
			return apperr.ErrNotifyTopicForbidden
		}
		if err := s.experiments.AuthorizeProgressSubscription(ctx, tenantID, instanceID); err != nil {
			return apperr.ErrNotifyTopicForbidden.WithCause(err)
		}
		return nil
	}
	if matches := businessTopicPattern.FindStringSubmatch(topic); len(matches) == 5 && matches[2] == "contest" && matches[4] == "leaderboard" {
		organizerID, validOrganizer := ids.Parse(matches[1])
		contestID, validContest := ids.Parse(matches[3])
		if !validOrganizer || !validContest {
			return apperr.ErrNotifySubscribeInvalid
		}
		if err := s.contests.AuthorizeLeaderboardSubscription(ctx, organizerID, contestID); err != nil {
			return apperr.ErrNotifyTopicForbidden.WithCause(err)
		}
		return nil
	}
	return authorizeTenantTopic(id.TenantID, id.AccountID, topic)
}

func (s *Service) publishPush(ctx context.Context, tenantID int64, topic string, payload any) error {
	data, err := jsonx.AnyBytes(payload, apperr.ErrNotifyPushFailed)
	if err != nil {
		return err
	}
	return s.bus.Publish(ctx, contracts.SubjectNotifyPushRequested, contracts.NotifyPushRequestedEvent{
		TenantID: tenantID, TraceID: logging.TraceFromContext(ctx), Topic: topic, Payload: data,
	})
}

func (s *Service) deliverPush(evt contracts.NotifyPushRequestedEvent) error {
	topic := strings.TrimSpace(evt.Topic)
	if evt.TenantID <= 0 || topic == "" || !json.Valid(evt.Payload) {
		return apperr.ErrNotifyPushFailed
	}
	if err := ValidatePushTopic(evt.TenantID, topic); err != nil {
		return err
	}
	data, err := encodePushEnvelope(topic, evt.Payload)
	if err != nil {
		return err
	}
	s.hub.Broadcast(topic, data)
	return nil
}

// encodePushEnvelope 保持业务模块已经序列化的负载字节不变,只补充 M10 统一 topic 信封。
func encodePushEnvelope(topic string, payload json.RawMessage) ([]byte, error) {
	return jsonx.AnyBytes(struct {
		Topic   string          `json:"topic"`
		Payload json.RawMessage `json:"payload"`
	}{Topic: topic, Payload: payload}, apperr.ErrNotifyPushFailed)
}
