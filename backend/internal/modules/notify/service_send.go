// 按模板、接收偏好和幂等标识投递站内信。
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/pkg/logging"
)

// Send 渲染模板并按接收人偏好写入站内信。
func (s *Service) Send(ctx context.Context, req contracts.NotifySendRequest) error {
	input, err := validateSendRequest(req)
	if err != nil {
		return err
	}
	template, ok := notificationTemplateForType(input.Type)
	if !ok {
		return apperr.ErrNotifyTemplateUnavailable
	}
	delivered := make([]int64, 0, len(input.Receivers))
	err = s.store.TenantTx(ctx, input.TenantID, func(ctx context.Context, tx TxStore) error {
		persisted, err := tx.ListNotificationReceiversBySource(ctx, input.TenantID, input.RequestID, input.Receivers)
		if err != nil {
			return apperr.ErrNotifySendFailed.WithCause(err)
		}
		delivered = append(delivered, persisted...)
		if len(persisted) == len(input.Receivers) {
			return nil
		}
		persistedSet := make(map[int64]struct{}, len(persisted))
		for _, receiverID := range persisted {
			persistedSet[receiverID] = struct{}{}
		}
		title, content, err := renderNotificationTemplate(template, input.Params)
		if err != nil {
			return err
		}
		rows := make([]notificationRecord, 0, len(input.Receivers))
		for _, receiverID := range input.Receivers {
			if _, exists := persistedSet[receiverID]; exists {
				continue
			}
			enabled := true
			if !template.Force {
				enabled, err = tx.PreferenceEnabled(ctx, input.TenantID, receiverID, input.Type)
				if err != nil {
					return apperr.ErrNotifySendFailed.WithCause(err)
				}
			}
			if !enabled {
				continue
			}
			rows = append(rows, notificationRecord{ID: s.ids.Generate(), TenantID: input.TenantID, ReceiverID: receiverID, Type: input.Type, Title: title, Content: content, Link: input.Link, SourceRef: input.RequestID})
			delivered = append(delivered, receiverID)
		}
		if len(rows) == 0 {
			return nil
		}
		inserted, err := tx.CreateNotifications(ctx, rows)
		if err != nil {
			return apperr.ErrNotifySendFailed.WithCause(err)
		}
		if inserted == 0 {
			return nil
		}
		return s.checkRateLimit(ctx, input.TenantID, input.Type)
	})
	if err != nil {
		return err
	}
	for _, receiverID := range delivered {
		if err := s.publishUnreadHint(ctx, input.TenantID, receiverID); err != nil {
			logging.ErrorContext(ctx, "发布通知刷新提示失败", err, slog.Int64("tenant_id", input.TenantID), slog.Int64("receiver_id", receiverID))
		}
	}
	return nil
}

// checkRateLimit 使用 Redis 窗口计数限制通知发送频率。
func (s *Service) checkRateLimit(ctx context.Context, tenantID int64, typ string) error {
	key := fmt.Sprintf("tenant:%s:notify:send:%s", ids.Format(tenantID), strings.ToLower(strings.TrimSpace(typ)))
	count, err := s.redis.IncrWithTTL(ctx, key, time.Duration(s.cfg.SendRateWindowSeconds)*time.Second)
	if err != nil {
		return apperr.ErrNotifySendFailed.WithCause(err)
	}
	if count > int64(s.cfg.SendRateMax) {
		return apperr.ErrNotifyRateLimited
	}
	return nil
}
