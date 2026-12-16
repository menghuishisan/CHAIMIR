// 校验实时订阅并转发业务负载。
package notify

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/logging"
)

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
	if evt.TenantID <= 0 || topic == "" || !jsontext.Value(evt.Payload).IsValid() {
		return apperr.ErrNotifyPushFailed
	}
	if err := ValidatePushTopic(evt.TenantID, topic); err != nil {
		return err
	}
	data, err := jsonx.MarshalDeterministic(ws.TopicMessage[json.RawMessage]{Topic: topic, Payload: evt.Payload})
	if err != nil {
		return apperr.ErrNotifyPushFailed.WithCause(err)
	}
	s.broadcast(topic, data)
	return nil
}
