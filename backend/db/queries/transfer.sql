-- name: CreateTransferTask :one
INSERT INTO transfer_task (
    id, tenant_id, account_id, subject, status, content_type, file_name,
    attempt_count, max_attempts, last_error, artifact_ref, artifact_size,
    created_at,
    completed_at, next_attempt_after, lease_token, lease_until, input
) VALUES (
    sqlc.arg(id), NULLIF(sqlc.arg(tenant_id)::bigint, 0), sqlc.arg(account_id),
    sqlc.arg(subject), sqlc.arg(status)::smallint, sqlc.arg(content_type), sqlc.arg(file_name),
    sqlc.arg(attempt_count), sqlc.arg(max_attempts), sqlc.arg(last_error), sqlc.arg(artifact_ref),
    sqlc.arg(artifact_size),
    sqlc.arg(created_at), sqlc.narg(completed_at), sqlc.narg(next_attempt_after),
    sqlc.arg(lease_token), sqlc.narg(lease_until), sqlc.arg(input)
)
RETURNING id, tenant_id, account_id, platform_admin_id, subject, status, content_type, file_name,
          attempt_count, max_attempts, last_error, artifact_ref, artifact_size,
          created_at,
          completed_at, next_attempt_after, lease_token, lease_until, input;

-- name: GetTransferTask :one
SELECT id, tenant_id, account_id, platform_admin_id, subject, status, content_type, file_name,
       attempt_count, max_attempts, last_error, artifact_ref, artifact_size,
       created_at,
       completed_at, next_attempt_after, lease_token, lease_until, input
FROM transfer_task
WHERE (tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND tenant_id IS NULL))
  AND id = sqlc.arg(id);

-- name: ListTransferTasks :many
SELECT id, tenant_id, account_id, platform_admin_id, subject, status, content_type, file_name,
       attempt_count, max_attempts, last_error, artifact_ref, artifact_size,
       created_at,
       completed_at, next_attempt_after, lease_token, lease_until, input
FROM transfer_task
WHERE (tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND tenant_id IS NULL))
  AND account_id = sqlc.arg(account_id)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
ORDER BY created_at DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: CountTransferTasks :one
SELECT count(*)::bigint
FROM transfer_task
WHERE (tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND tenant_id IS NULL))
  AND account_id = sqlc.arg(account_id)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint);

-- name: ClaimTransferTask :one
WITH locked AS MATERIALIZED (
    SELECT owned.id, owned.status, owned.attempt_count, owned.max_attempts, owned.next_attempt_after, owned.lease_until
    FROM transfer_task AS owned
    WHERE (owned.tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND owned.tenant_id IS NULL))
      AND owned.id = sqlc.arg(id)
      AND owned.status IN (1, 2, 3)
    FOR UPDATE OF owned
), claim_time AS MATERIALIZED (
    SELECT locked.*, clock_timestamp() AS at FROM locked
)
UPDATE transfer_task AS task
SET status = CASE WHEN task.attempt_count < task.max_attempts THEN 2 ELSE 5 END,
    attempt_count = CASE WHEN task.attempt_count < task.max_attempts THEN task.attempt_count + 1 ELSE task.attempt_count END,
    last_error = CASE WHEN task.attempt_count < task.max_attempts THEN '' ELSE '执行租约已过期' END,
    completed_at = CASE WHEN task.attempt_count < task.max_attempts THEN NULL ELSE claim_time.at END,
    next_attempt_after = NULL,
    lease_token = CASE WHEN task.attempt_count < task.max_attempts THEN sqlc.arg(lease_token)::text ELSE '' END,
    lease_until = CASE WHEN task.attempt_count < task.max_attempts THEN claim_time.at + sqlc.arg(lease_ms)::bigint * interval '1 ms' ELSE NULL END
FROM claim_time
WHERE task.id = claim_time.id
  AND (
      (claim_time.status IN (1, 3) AND claim_time.attempt_count < claim_time.max_attempts AND (claim_time.next_attempt_after IS NULL OR claim_time.next_attempt_after <= claim_time.at))
      OR (claim_time.status = 2 AND claim_time.lease_until <= claim_time.at)
  )
RETURNING task.*;

-- name: RenewTransferTaskLease :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM transfer_task AS owned
    WHERE (owned.tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND owned.tenant_id IS NULL)) AND owned.id = sqlc.arg(id)
      AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE transfer_task AS t
SET lease_until = greatest(updated.lease_until, updated.at + sqlc.arg(lease_ms)::bigint * interval '1 ms')
FROM (SELECT id, lease_until, clock_timestamp() AS at FROM current_lease) AS updated
WHERE t.id = updated.id AND updated.lease_until > updated.at;

-- name: CompleteTransferTask :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM transfer_task AS owned
    WHERE (owned.tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND owned.tenant_id IS NULL))
      AND owned.id = sqlc.arg(id)
      AND owned.status = 2
      AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE transfer_task AS t
SET status = 4,
    last_error = '',
    artifact_ref = sqlc.arg(artifact_ref),
    artifact_size = sqlc.arg(artifact_size),
    completed_at = updated.at,
    next_attempt_after = NULL,
    lease_token = '',
    lease_until = NULL
FROM (SELECT id, lease_until, clock_timestamp() AS at FROM current_lease) AS updated
WHERE t.id = updated.id AND updated.lease_until > updated.at
RETURNING t.id, t.tenant_id, t.account_id, t.platform_admin_id, t.subject, t.status, t.content_type, t.file_name,
          t.attempt_count, t.max_attempts, t.last_error, t.artifact_ref, t.artifact_size,
          t.created_at,
          t.completed_at, t.next_attempt_after, t.lease_token, t.lease_until, t.input;

-- name: FailTransferTask :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM transfer_task AS owned
    WHERE (owned.tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND owned.tenant_id IS NULL))
      AND owned.id = sqlc.arg(id)
      AND owned.status = 2
      AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE transfer_task AS t
SET status = CASE WHEN attempt_count < max_attempts THEN 3 ELSE 5 END,
    last_error = sqlc.arg(last_error),
    completed_at = CASE WHEN attempt_count < max_attempts THEN NULL ELSE updated.at END,
    next_attempt_after = CASE WHEN attempt_count < max_attempts THEN updated.at + sqlc.arg(retry_ms)::bigint * interval '1 ms' ELSE NULL END,
    lease_token = '',
    lease_until = NULL
FROM (SELECT id, lease_until, clock_timestamp() AS at FROM current_lease) AS updated
WHERE t.id = updated.id AND updated.lease_until > updated.at
RETURNING t.id, t.tenant_id, t.account_id, t.platform_admin_id, t.subject, t.status, t.content_type, t.file_name,
          t.attempt_count, t.max_attempts, t.last_error, t.artifact_ref, t.artifact_size,
          t.created_at,
          t.completed_at, t.next_attempt_after, t.lease_token, t.lease_until, t.input;

-- name: CountFailedTransfers :one
SELECT count(*)::bigint FROM transfer_task
WHERE (tenant_id = sqlc.arg(tenant_id)::bigint OR (sqlc.arg(tenant_id)::bigint = 0 AND tenant_id IS NULL))
  AND status = 5 AND completed_at BETWEEN sqlc.arg(window_start) AND sqlc.arg(window_end);

-- name: ListDueExportTasks :many
SELECT id, tenant_id, account_id, platform_admin_id, subject, status, content_type, file_name,
       attempt_count, max_attempts, last_error, artifact_ref, artifact_size,
       created_at,
       completed_at, next_attempt_after, lease_token, lease_until, input
FROM transfer_task
WHERE subject = $1 AND status IN (1, 2, 3)
  AND (CASE WHEN status = 2 THEN lease_until ELSE COALESCE(next_attempt_after, created_at) END) <= now()
ORDER BY (CASE WHEN status = 2 THEN lease_until ELSE COALESCE(next_attempt_after, created_at) END), id
LIMIT $2;
