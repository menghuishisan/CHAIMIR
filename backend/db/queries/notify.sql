-- name: CreateNotification :execrows
INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, link, source_ref, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (tenant_id, receiver_id, source_ref) DO NOTHING;

-- name: ListNotificationReceiversBySource :many
SELECT receiver_id
FROM notification
WHERE tenant_id = $1
  AND source_ref = $2
  AND receiver_id = ANY(sqlc.arg(receiver_ids)::bigint[]);

-- name: ListNotifications :many
SELECT id, tenant_id, receiver_id, type, title, content, link, source_ref, is_read, created_at, is_deleted
FROM notification
WHERE receiver_id = $1
  AND is_deleted = false
  AND (sqlc.narg(is_read)::boolean IS NULL OR is_read = sqlc.narg(is_read)::boolean)
  AND (sqlc.arg(type)::text = '' OR type = sqlc.arg(type)::text)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountNotificationsByRead :many
-- 收件箱「全部 / 未读」分段计数:套用类型筛选,不套用已读筛选。
SELECT is_read, COUNT(*)::bigint AS count
FROM notification
WHERE receiver_id = sqlc.arg(receiver_id)::bigint
  AND is_deleted = false
  AND (sqlc.arg(type)::text = '' OR type = sqlc.arg(type)::text)
GROUP BY is_read;

-- name: CountNotifications :one
SELECT COUNT(*) FROM notification
WHERE receiver_id = $1
  AND is_deleted = false
  AND (sqlc.narg(is_read)::boolean IS NULL OR is_read = sqlc.narg(is_read)::boolean)
  AND (sqlc.arg(type)::text = '' OR type = sqlc.arg(type)::text);

-- name: CountUnreadNotifications :one
SELECT COUNT(*) FROM notification
WHERE receiver_id = $1 AND is_read = FALSE AND is_deleted = false;

-- name: MarkNotificationRead :one
UPDATE notification
SET is_read = TRUE
WHERE id = $1 AND receiver_id = $2 AND is_deleted = false
RETURNING id, tenant_id, receiver_id, type, title, content, link, source_ref, is_read, created_at, is_deleted;

-- name: MarkAllNotificationsRead :exec
UPDATE notification
SET is_read = TRUE
WHERE receiver_id = $1 AND is_read = FALSE AND is_deleted = false;

-- name: DeleteNotification :one
UPDATE notification
SET is_deleted = true
WHERE id = $1 AND receiver_id = $2 AND is_deleted = false
RETURNING id, tenant_id, receiver_id, type, title, content, link, source_ref, is_read, created_at, is_deleted;

-- name: DeleteExpiredNotifications :exec
UPDATE notification
SET is_deleted = true
WHERE is_deleted = false AND created_at < $1;

-- name: ListDisabledPreferenceTypes :many
-- 缺失行表示默认接收，模板目录与强制策略由通知模块静态定义。
SELECT type
FROM notification_preference
WHERE tenant_id = $1 AND account_id = $2
ORDER BY type;

-- name: DisablePreference :exec
INSERT INTO notification_preference (tenant_id, account_id, type)
VALUES ($1, $2, $3)
ON CONFLICT ON CONSTRAINT pk_notification_preference DO NOTHING;

-- name: EnablePreference :exec
DELETE FROM notification_preference
WHERE tenant_id = $1 AND account_id = $2 AND type = $3;

-- name: PreferenceEnabled :one
SELECT NOT EXISTS (
    SELECT 1 FROM notification_preference WHERE tenant_id = $1 AND account_id = $2 AND type = $3
)::boolean;

-- name: CreateAnnouncement :one
INSERT INTO system_announcement (id, tenant_id, title, content, target_roles, publisher_id, published_at, expire_at)
VALUES ($1, $2, $3, $4, $5, $6, now(), $7)
RETURNING id, tenant_id, title, content,
          CASE WHEN tenant_id IS NULL THEN 1 WHEN target_roles IS NULL THEN 2 ELSE 3 END::smallint AS scope,
          target_roles, publisher_id, published_at, expire_at;

-- name: ListAnnouncements :many
SELECT a.id, a.tenant_id, a.title, a.content,
       CASE WHEN a.tenant_id IS NULL THEN 1 WHEN a.target_roles IS NULL THEN 2 ELSE 3 END::smallint AS scope,
       a.target_roles, a.publisher_id, a.published_at, a.expire_at,
       (r.account_id IS NOT NULL)::boolean AS is_read
FROM system_announcement a
LEFT JOIN announcement_read r ON r.announcement_id = a.id AND r.tenant_id = $1 AND r.account_id = $2
WHERE (a.tenant_id IS NULL OR a.tenant_id = $1)
  AND (a.expire_at IS NULL OR a.expire_at > now())
  AND (a.target_roles IS NULL OR a.target_roles && sqlc.arg(role_numbers)::smallint[] OR a.publisher_id = $2)
ORDER BY a.published_at DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountAnnouncements :one
SELECT COUNT(*)
FROM system_announcement a
WHERE (a.tenant_id IS NULL OR a.tenant_id = $1)
  AND (a.expire_at IS NULL OR a.expire_at > now())
  AND (a.target_roles IS NULL OR a.target_roles && sqlc.arg(role_numbers)::smallint[] OR a.publisher_id = sqlc.arg(account_id));

-- name: CountVisibleAnnouncementFacets :many
-- 公告列表的两组计数一次取出:按范围、按本人是否已读;可见边界与 ListAnnouncements 相同。
SELECT CASE WHEN a.tenant_id IS NULL THEN 1 WHEN a.target_roles IS NULL THEN 2 ELSE 3 END::smallint AS scope,
       (r.account_id IS NOT NULL)::boolean AS is_read, COUNT(*)::bigint AS count
FROM system_announcement a
LEFT JOIN announcement_read r ON r.announcement_id = a.id AND r.tenant_id = $1 AND r.account_id = $2
WHERE (a.tenant_id IS NULL OR a.tenant_id = $1)
  AND (a.expire_at IS NULL OR a.expire_at > now())
  AND (a.target_roles IS NULL OR a.target_roles && sqlc.arg(role_numbers)::smallint[] OR a.publisher_id = $2)
GROUP BY CASE WHEN a.tenant_id IS NULL THEN 1 WHEN a.target_roles IS NULL THEN 2 ELSE 3 END,
         (r.account_id IS NOT NULL)
ORDER BY scope;

-- name: GetVisibleAnnouncement :one
SELECT a.id, a.tenant_id, a.title, a.content,
       CASE WHEN a.tenant_id IS NULL THEN 1 WHEN a.target_roles IS NULL THEN 2 ELSE 3 END::smallint AS scope,
       a.target_roles, a.publisher_id, a.published_at, a.expire_at,
       (r.account_id IS NOT NULL)::boolean AS is_read
FROM system_announcement a
LEFT JOIN announcement_read r ON r.announcement_id = a.id AND r.tenant_id = $1 AND r.account_id = $2
WHERE a.id = $3
  AND (a.tenant_id IS NULL OR a.tenant_id = $1)
  AND (a.expire_at IS NULL OR a.expire_at > now())
  AND (a.target_roles IS NULL OR a.target_roles && sqlc.arg(role_numbers)::smallint[] OR a.publisher_id = $2);

-- name: MarkAnnouncementRead :exec
INSERT INTO announcement_read (tenant_id, announcement_id, account_id)
VALUES ($1, $2, $3)
ON CONFLICT (tenant_id, announcement_id, account_id) DO NOTHING;
