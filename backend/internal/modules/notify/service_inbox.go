// 管理本人消息、偏好和当前未读数。
package notify

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/logging"
)

// Inbox 查询当前用户站内信。
func (s *Service) Inbox(ctx context.Context, isRead *bool, typ string, page, size int) ([]NotificationDTO, int64, pagex.Facets, error) {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return nil, 0, nil, err
	}
	page, size = pagex.Normalize(page, size)
	var out []NotificationDTO
	var total int64
	var byRead pagex.FacetGroup
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		out, total, err = tx.ListNotifications(ctx, id.AccountID, isRead, typ, page, size)
		if err != nil {
			return err
		}
		// 「全部 / 未读」分段计数:不套用已读筛选
		byRead, err = tx.CountNotificationsByRead(ctx, id.AccountID, typ)
		return err
	})
	if err != nil {
		return nil, 0, nil, apperr.ErrNotifyInboxQueryInvalid.WithCause(err)
	}
	return out, total, pagex.Facets{"is_read": byRead}, nil
}

// Unread 查询当前用户未读数。
func (s *Service) Unread(ctx context.Context) (UnreadDTO, error) {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return UnreadDTO{}, err
	}
	n, err := s.countUnread(ctx, id.TenantID, id.AccountID)
	if err != nil {
		return UnreadDTO{}, apperr.ErrNotifyInboxQueryInvalid.WithCause(err)
	}
	return UnreadDTO{Unread: n}, nil
}

// MarkRead 标记单条站内信已读。
func (s *Service) MarkRead(ctx context.Context, notificationID int64) (NotificationDTO, error) {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return NotificationDTO{}, err
	}
	var out NotificationDTO
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.MarkNotificationRead(ctx, notificationID, id.AccountID)
		return err
	})
	if err != nil {
		return NotificationDTO{}, apperr.ErrNotifyInboxNotFound.WithCause(err)
	}
	if err := s.publishUnreadHint(ctx, id.TenantID, id.AccountID); err != nil {
		logging.ErrorContext(ctx, "发布通知刷新提示失败", err, slog.Int64("tenant_id", id.TenantID), slog.Int64("account_id", id.AccountID))
	}
	return out, nil
}

// MarkAllRead 标记当前用户全部站内信已读。
func (s *Service) MarkAllRead(ctx context.Context) error {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return err
	}
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		return tx.MarkAllNotificationsRead(ctx, id.AccountID)
	}); err != nil {
		return apperr.ErrNotifyInboxQueryInvalid.WithCause(err)
	}
	if err := s.publishUnreadHint(ctx, id.TenantID, id.AccountID); err != nil {
		logging.ErrorContext(ctx, "发布通知刷新提示失败", err, slog.Int64("tenant_id", id.TenantID), slog.Int64("account_id", id.AccountID))
	}
	return nil
}

// DeleteNotification 删除当前用户站内信。
func (s *Service) DeleteNotification(ctx context.Context, notificationID int64) (NotificationDTO, error) {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return NotificationDTO{}, err
	}
	var out NotificationDTO
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		out, err = tx.DeleteNotification(ctx, notificationID, id.AccountID)
		return err
	})
	if err != nil {
		return NotificationDTO{}, apperr.ErrNotifyInboxNotFound.WithCause(err)
	}
	if err := s.publishUnreadHint(ctx, id.TenantID, id.AccountID); err != nil {
		logging.ErrorContext(ctx, "发布通知刷新提示失败", err, slog.Int64("tenant_id", id.TenantID), slog.Int64("account_id", id.AccountID))
	}
	return out, nil
}

// ListPreferences 查询当前用户通知偏好。
func (s *Service) ListPreferences(ctx context.Context) ([]PreferenceDTO, error) {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return nil, err
	}
	var out []PreferenceDTO
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		disabled, err := tx.ListDisabledPreferenceTypes(ctx, id.TenantID, id.AccountID)
		if err != nil {
			return err
		}
		disabledTypes := make(map[string]struct{}, len(disabled))
		for _, typ := range disabled {
			disabledTypes[typ] = struct{}{}
		}
		out = make([]PreferenceDTO, 0, len(notificationCatalog))
		for _, typ := range notificationTypes() {
			template := notificationCatalog[typ]
			_, isDisabled := disabledTypes[typ]
			out = append(out, PreferenceDTO{Type: typ, Enabled: template.Force || !isDisabled, Force: template.Force})
		}
		return nil
	})
	return out, err
}

// UpsertPreference 设置当前用户通知偏好。
func (s *Service) UpsertPreference(ctx context.Context, req PreferenceRequest) (PreferenceDTO, error) {
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return PreferenceDTO{}, err
	}
	req.Type = strings.TrimSpace(req.Type)
	template, ok := notificationTemplateForType(req.Type)
	if !ok {
		return PreferenceDTO{}, apperr.ErrNotifyTemplateUnavailable
	}
	var out PreferenceDTO
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if template.Force && !req.Enabled {
			return apperr.ErrNotifyPreferenceLocked
		}
		if err := tx.SetPreference(ctx, id.TenantID, id.AccountID, req.Type, req.Enabled); err != nil {
			return err
		}
		out = PreferenceDTO{Type: req.Type, Enabled: req.Enabled, Force: template.Force}
		return nil
	})
	return out, err
}

// publishUnreadHint 只通知客户端重读权威 HTTP 资源，不附带派生计数。
func (s *Service) publishUnreadHint(ctx context.Context, tenantID, accountID int64) error {
	return s.publishPush(ctx, tenantID, personalNotifyTopic(tenantID, accountID), map[string]string{"type": "unread"})
}

// countUnread 在租户事务中读取用户未读站内信数量。
func (s *Service) countUnread(ctx context.Context, tenantID, accountID int64) (int64, error) {
	var unread int64
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		unread, err = tx.CountUnread(ctx, accountID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return unread, nil
}

// RunCleanupOnce 执行一次站内信过期清理任务。
func (s *Service) RunCleanupOnce(ctx context.Context) error {
	cutoff := timex.Now().Add(-time.Duration(s.cfg.RetentionDays) * 24 * time.Hour)
	return s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		return tx.DeleteExpiredNotifications(ctx, cutoff)
	})
}
