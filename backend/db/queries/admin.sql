-- name: CreateAlertRule :one
INSERT INTO alert_rule (id, tenant_id, name, metric, operator, threshold, duration_seconds, level, enabled)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: ListAlertRules :many
SELECT *
FROM alert_rule
WHERE tenant_id IS NOT DISTINCT FROM sqlc.narg(tenant_id)::bigint
ORDER BY name ASC, id ASC;

-- name: UpdateAlertRule :one
UPDATE alert_rule
SET name = $2, metric = $3, operator = $4, threshold = $5, duration_seconds = $6, level = $7, enabled = $8, revision = revision + 1
WHERE id = $1
  AND tenant_id IS NOT DISTINCT FROM sqlc.narg(tenant_id)::bigint
RETURNING *;

-- name: CreateAlertEvent :one
INSERT INTO alert_event (id, rule_id, rule_tenant_key, tenant_id, level, message, status, triggered_at)
SELECT sqlc.arg(id), rule.id, rule.rule_tenant_key, sqlc.narg(tenant_id), sqlc.arg(level), sqlc.arg(message), 1, now()
FROM alert_rule rule
WHERE rule.id = sqlc.arg(rule_id) AND (rule.rule_tenant_key = 0 OR rule.rule_tenant_key = sqlc.narg(tenant_id))
RETURNING alert_event.*;

-- name: ListAlertEvents :many
SELECT sqlc.embed(alert_event), (SELECT name FROM alert_rule WHERE id=alert_event.rule_id
    AND rule_tenant_key = alert_event.rule_tenant_key)::text AS rule_name
FROM alert_event
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(level)::smallint = 0 OR level = sqlc.arg(level)::smallint)
  AND ((sqlc.narg(tenant_id)::bigint IS NULL) OR tenant_id = sqlc.narg(tenant_id)::bigint)
ORDER BY triggered_at DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountAlertEventsByStatus :many
-- 告警列表的状态分段计数:套用级别与学校范围,不套用状态筛选。
SELECT status, count(*)::bigint AS count
FROM alert_event
WHERE (sqlc.arg(level)::smallint = 0 OR level = sqlc.arg(level)::smallint)
  AND ((sqlc.narg(tenant_id)::bigint IS NULL) OR tenant_id = sqlc.narg(tenant_id)::bigint)
GROUP BY status;

-- name: CountAlertEvents :one
SELECT count(*)::bigint
FROM alert_event
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(level)::smallint = 0 OR level = sqlc.arg(level)::smallint)
  AND ((sqlc.narg(tenant_id)::bigint IS NULL) OR tenant_id = sqlc.narg(tenant_id)::bigint);

-- name: HandleAlertEvent :one
UPDATE alert_event
SET status = $2, handler_id = $3, handled_at = now()
WHERE id = $1 AND status = 1
  AND ((sqlc.narg(tenant_id)::bigint IS NULL) OR tenant_id = sqlc.narg(tenant_id)::bigint)
RETURNING *;

-- name: UpsertPlatformStatistics :one
INSERT INTO platform_statistics (
    tenant_id, stat_date, tenant_count, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count,
    contest_count, active_contest_count, active_sandbox_count, learning_duration_sec
)
VALUES (
    sqlc.narg(tenant_id)::bigint, sqlc.arg(stat_date)::date, sqlc.narg(tenant_count)::bigint,
    sqlc.arg(account_count)::bigint, sqlc.arg(active_account_count)::bigint,
    sqlc.arg(course_count)::bigint, sqlc.arg(active_course_count)::bigint,
    sqlc.arg(experiment_count)::bigint, sqlc.arg(active_instance_count)::bigint,
    sqlc.arg(contest_count)::bigint, sqlc.arg(active_contest_count)::bigint,
    sqlc.arg(active_sandbox_count)::bigint, sqlc.arg(learning_duration_sec)::bigint
)
ON CONFLICT (tenant_id, stat_date)
DO UPDATE SET
    tenant_count = EXCLUDED.tenant_count,
    account_count = EXCLUDED.account_count,
    active_account_count = EXCLUDED.active_account_count,
    course_count = EXCLUDED.course_count,
    active_course_count = EXCLUDED.active_course_count,
    experiment_count = EXCLUDED.experiment_count,
    active_instance_count = EXCLUDED.active_instance_count,
    contest_count = EXCLUDED.contest_count,
    active_contest_count = EXCLUDED.active_contest_count,
    active_sandbox_count = EXCLUDED.active_sandbox_count,
    learning_duration_sec = EXCLUDED.learning_duration_sec
RETURNING tenant_id, stat_date, tenant_count, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count,
    contest_count, active_contest_count, active_sandbox_count, learning_duration_sec;

-- name: ListPlatformStatistics :many
SELECT tenant_id, stat_date, tenant_count, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count,
    contest_count, active_contest_count, active_sandbox_count, learning_duration_sec
FROM platform_statistics
WHERE ((sqlc.narg(tenant_id)::bigint IS NULL AND tenant_id IS NULL) OR tenant_id = sqlc.narg(tenant_id)::bigint)
  AND stat_date BETWEEN sqlc.arg(from_date)::date AND sqlc.arg(to_date)::date
ORDER BY stat_date;

-- name: CreateBackupRecord :one
INSERT INTO backup_record (id, storage_ref, size_bytes, status, started_at, finished_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, storage_ref, size_bytes, status, started_at, finished_at;

-- name: ListBackupRecords :many
-- status 传 0 不筛选，其余按成功/失败结果查询。
SELECT id, storage_ref, size_bytes, status, started_at, finished_at
FROM backup_record
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
ORDER BY started_at DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountBackupRecordsByStatus :many
-- 备份成功/失败结果的分段计数。
SELECT status, count(*)::bigint AS count
FROM backup_record
GROUP BY status;

-- name: CountBackupRecords :one
SELECT count(*)::bigint
FROM backup_record
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint);





-- name: ListEvaluationRules :many
SELECT * FROM alert_rule WHERE enabled ORDER BY id;

-- name: LockEvaluationRule :one
SELECT * FROM alert_rule WHERE id = $1 FOR SHARE;

-- name: EnsureAlertEvaluation :exec
INSERT INTO alert_evaluation (rule_id, tenant_id, rule_tenant_key, revision, observed_at)
SELECT sqlc.arg(rule_id), sqlc.arg(tenant_id), rule_tenant_key, 0, '-infinity' FROM alert_rule WHERE id = sqlc.arg(rule_id) ON CONFLICT DO NOTHING;

-- name: LockAlertEvaluation :one
SELECT * FROM alert_evaluation WHERE rule_id = $1 AND tenant_id = $2 FOR UPDATE;

-- name: SaveAlertEvaluation :exec
UPDATE alert_evaluation SET revision=$3, observed_at=$4, breach_since=$5, fired=$6
WHERE rule_id=$1 AND tenant_id=$2;

-- name: ClaimAlertNotifications :many
WITH due AS (
 SELECT id FROM alert_event
 WHERE notify_published_at IS NULL AND notify_next_at <= now()
   AND notify_attempts < sqlc.arg(max_attempts)::integer AND tenant_id > 0
 ORDER BY notify_next_at, id LIMIT sqlc.arg(batch_size)::integer FOR UPDATE SKIP LOCKED
)
UPDATE alert_event e
SET notify_attempts=notify_attempts+1, notify_lease_token=sqlc.arg(lease_token)::bigint,
    notify_next_at=sqlc.arg(lease_until)::timestamptz
FROM due WHERE e.id=due.id RETURNING e.*;

-- name: FinishAlertNotification :execrows
UPDATE alert_event SET notify_published_at=CASE WHEN sqlc.arg(success)::boolean THEN now() ELSE NULL END,
 notify_last_error=sqlc.arg(last_error)::text, notify_lease_token=0
WHERE id=sqlc.arg(id)::bigint AND notify_lease_token=sqlc.arg(lease_token)::bigint AND notify_published_at IS NULL;
