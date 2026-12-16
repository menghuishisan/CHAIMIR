// 访问通知模板、个人消息和接收偏好。
package notify

import (
	"context"
	"strings"
	"time"

	"chaimir/internal/modules/notify/internal/sqlcgen"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
)

func (t *txStore) ListNotificationReceiversBySource(ctx context.Context, tenantID int64, sourceRef string, receiverIDs []int64) ([]int64, error) {
	return t.q.ListNotificationReceiversBySource(ctx, sqlcgen.ListNotificationReceiversBySourceParams{
		TenantID:    tenantID,
		SourceRef:   sourceRef,
		ReceiverIds: receiverIDs,
	})
}

// CreateNotifications 返回实际新增数；并发重投由唯一约束串行化。
func (t *txStore) CreateNotifications(ctx context.Context, records []notificationRecord) (int64, error) {
	now := timex.Now()
	var inserted int64
	for _, item := range records {
		count, err := t.q.CreateNotification(ctx, sqlcgen.CreateNotificationParams{
			ID:         item.ID,
			TenantID:   item.TenantID,
			ReceiverID: item.ReceiverID,
			Type:       item.Type,
			Title:      item.Title,
			Content:    item.Content,
			Link:       pgtypex.Text(item.Link),
			SourceRef:  item.SourceRef,

			CreatedAt: pgtypex.RequiredTimestamptz(now),
		})
		if err != nil {
			return 0, err
		}
		inserted += count
	}
	return inserted, nil
}

// CountNotificationsByRead 按已读与否聚合本人收件箱(套用类型筛选,不套用已读筛选)。
func (t *txStore) CountNotificationsByRead(ctx context.Context, accountID int64, typ string) (pagex.FacetGroup, error) {
	rows, err := t.q.CountNotificationsByRead(ctx, sqlcgen.CountNotificationsByReadParams{ReceiverID: accountID, Type: strings.TrimSpace(typ)})
	if err != nil {
		return nil, err
	}
	group := pagex.FacetGroup{}
	for _, row := range rows {
		group.Add(row.IsRead, row.Count)
	}
	return group, nil
}

// ListNotifications 查询站内信分页。
func (t *txStore) ListNotifications(ctx context.Context, accountID int64, isRead *bool, typ string, page, size int) ([]NotificationDTO, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	arg := sqlcgen.ListNotificationsParams{ReceiverID: accountID, IsRead: pgtypex.BoolPtr(isRead), Type: strings.TrimSpace(typ), PageOffset: offset, PageLimit: limit}
	rows, err := t.q.ListNotifications(ctx, arg)
	if err != nil {
		return nil, 0, err
	}
	total, err := t.q.CountNotifications(ctx, sqlcgen.CountNotificationsParams{ReceiverID: accountID, IsRead: pgtypex.BoolPtr(isRead), Type: strings.TrimSpace(typ)})
	if err != nil {
		return nil, 0, err
	}
	out := make([]NotificationDTO, 0, len(rows))
	for _, row := range rows {
		out = append(out, notificationDTO(row))
	}
	return out, total, nil
}

// CountUnread 查询未读数量。
func (t *txStore) CountUnread(ctx context.Context, accountID int64) (int64, error) {
	return t.q.CountUnreadNotifications(ctx, accountID)
}

// MarkNotificationRead 标记单条站内信已读。
func (t *txStore) MarkNotificationRead(ctx context.Context, id, accountID int64) (NotificationDTO, error) {
	row, err := t.q.MarkNotificationRead(ctx, sqlcgen.MarkNotificationReadParams{ID: id, ReceiverID: accountID})
	if err != nil {
		return NotificationDTO{}, err
	}
	return notificationDTO(row), nil
}

// MarkAllNotificationsRead 标记全部站内信已读。
func (t *txStore) MarkAllNotificationsRead(ctx context.Context, accountID int64) error {
	return t.q.MarkAllNotificationsRead(ctx, accountID)
}

// DeleteNotification 删除站内信。
func (t *txStore) DeleteNotification(ctx context.Context, id, accountID int64) (NotificationDTO, error) {
	row, err := t.q.DeleteNotification(ctx, sqlcgen.DeleteNotificationParams{ID: id, ReceiverID: accountID})
	if err != nil {
		return NotificationDTO{}, err
	}
	return notificationDTO(row), nil
}

// DeleteExpiredNotifications 软删除超过保留期的站内信。
func (t *txStore) DeleteExpiredNotifications(ctx context.Context, before time.Time) error {
	return t.q.DeleteExpiredNotifications(ctx, pgtypex.RequiredTimestamptz(before))
}

// ListDisabledPreferenceTypes 查询唯一持久化的用户偏好事实。
func (t *txStore) ListDisabledPreferenceTypes(ctx context.Context, tenantID, accountID int64) ([]string, error) {
	return t.q.ListDisabledPreferenceTypes(ctx, sqlcgen.ListDisabledPreferenceTypesParams{TenantID: tenantID, AccountID: accountID})
}

// PreferenceEnabled 查询某类通知是否允许投递。
func (t *txStore) PreferenceEnabled(ctx context.Context, tenantID, accountID int64, typ string) (bool, error) {
	enabled, err := t.q.PreferenceEnabled(ctx, sqlcgen.PreferenceEnabledParams{TenantID: tenantID, AccountID: accountID, Type: typ})
	return enabled.Bool, err
}

// SetPreference 只持久化相对默认接收状态的关闭关系。
func (t *txStore) SetPreference(ctx context.Context, tenantID, accountID int64, typ string, enabled bool) error {
	if enabled {
		return t.q.EnablePreference(ctx, sqlcgen.EnablePreferenceParams{TenantID: tenantID, AccountID: accountID, Type: typ})
	}
	return t.q.DisablePreference(ctx, sqlcgen.DisablePreferenceParams{TenantID: tenantID, AccountID: accountID, Type: typ})
}
