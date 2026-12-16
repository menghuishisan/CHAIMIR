-- name: GetRuntimeByCode :one
SELECT * FROM runtime_readiness WHERE code = $1;

-- name: GetRuntimeByID :one
SELECT * FROM runtime_readiness WHERE id = $1;

-- name: ListRuntimes :many
SELECT * FROM runtime_readiness ORDER BY code;

-- name: EnsureRuntime :exec
INSERT INTO runtime (id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, execution_digest, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, decode($9::text, 'hex'), $10)
ON CONFLICT (code) DO NOTHING;

-- name: GetRuntimeByCodeForUpdate :one
SELECT id FROM runtime WHERE code = $1 FOR UPDATE;

-- name: UpdateRuntime :exec
UPDATE runtime
SET name = $2, eco = $3, adapter_level = $4, adapter_spec = $5,
    capability_impl = $6, plugin_ref = $7, execution_digest = decode($8::text, 'hex'), status = $9
WHERE id = $1;

-- name: GetRuntimeByIDForUpdate :one
SELECT id FROM runtime WHERE id = $1 FOR UPDATE;

-- name: EnsureRuntimeVerifications :exec
INSERT INTO runtime_verification (runtime_id, image_id, execution_digest, selftest_detail)
SELECT r.id, i.id, r.execution_digest, $2
FROM runtime r JOIN runtime_image i ON i.runtime_id = r.id AND i.status = 1
WHERE r.id = $1
ON CONFLICT DO NOTHING;

-- name: GetRuntimeVerification :one
SELECT runtime_id, image_id, encode(execution_digest, 'hex') AS execution_digest,
       selftest_status, selftest_detail, updated_at
FROM runtime_verification
WHERE runtime_id = $1 AND image_id = $2 AND execution_digest = decode($3::text, 'hex')
FOR SHARE;

-- name: ListRuntimeSelftestCandidates :many
SELECT v.runtime_id, v.image_id, encode(v.execution_digest, 'hex') AS execution_digest,
       v.selftest_status, v.selftest_detail, v.updated_at
FROM runtime_verification v
JOIN runtime r ON r.id = v.runtime_id AND r.execution_digest = v.execution_digest AND r.status = 1
JOIN runtime_image i ON i.id = v.image_id AND i.runtime_id = v.runtime_id AND i.status = 1
WHERE v.selftest_status = 1 OR v.selftest_detail->>'result' = 'running'
ORDER BY v.updated_at, v.runtime_id, v.image_id;

-- name: StartRuntimeSelftest :one
INSERT INTO runtime_verification (runtime_id, image_id, execution_digest, selftest_status, selftest_detail)
VALUES ($1, $2, decode($3::text, 'hex'), 1, $4)
ON CONFLICT (runtime_id, image_id, execution_digest) DO UPDATE
SET selftest_detail = EXCLUDED.selftest_detail, updated_at = now()
WHERE runtime_verification.selftest_detail->>'result' IS DISTINCT FROM 'running'
   OR (runtime_verification.selftest_detail->>'retry_after_unix')::bigint <= extract(epoch FROM now())::bigint
RETURNING runtime_id, image_id, encode(execution_digest, 'hex') AS execution_digest,
          selftest_status, selftest_detail, updated_at;

-- name: FinishRuntimeSelftest :one
UPDATE runtime_verification v
SET selftest_status = $4, selftest_detail = $5, updated_at = now()
WHERE v.runtime_id = $1 AND v.image_id = $2 AND v.execution_digest = decode($3::text, 'hex')
  AND v.selftest_detail->>'result' = 'running'
  AND v.selftest_detail->>'attempt_id' = sqlc.arg(attempt_id)::text
RETURNING v.runtime_id, v.image_id, encode(v.execution_digest, 'hex') AS execution_digest,
          v.selftest_status, v.selftest_detail, v.updated_at;

-- name: GetRuntimeImageByID :one
SELECT * FROM runtime_image_readiness WHERE id = $1 AND runtime_id = $2;

-- name: GetRuntimeImageByVersionForShare :one
SELECT id FROM runtime_image WHERE runtime_id = $1 AND version = $2 AND status = 1 FOR SHARE;

-- name: ListRuntimeImages :many
SELECT * FROM runtime_image_readiness WHERE runtime_id = $1 ORDER BY id DESC;

-- name: CountAvailableRuntimeImagesByRuntime :many
SELECT runtime_id, COUNT(*)::bigint AS count FROM runtime_image WHERE status = 1 GROUP BY runtime_id;

-- name: CreateRuntimeImage :one
INSERT INTO runtime_image (id, runtime_id, image_url, version, status)
VALUES ($1, $2, $3, $4, 1)
RETURNING id;

-- name: GetRuntimeImageByIDForUpdate :one
SELECT id FROM runtime_image WHERE id = $1 AND runtime_id = $2 FOR UPDATE;

-- name: LockCompositionRuntimes :many
SELECT id FROM runtime WHERE id = ANY(sqlc.arg(runtime_ids)::bigint[]) ORDER BY id FOR SHARE;

-- name: LockCompositionImages :many
SELECT id FROM runtime_image WHERE id = ANY(sqlc.arg(image_ids)::bigint[]) ORDER BY id FOR SHARE;

-- name: LockCompositionTools :many
SELECT id FROM tool WHERE id = ANY(sqlc.arg(tool_ids)::bigint[]) ORDER BY id FOR SHARE;

-- name: GetCompositionSnapshot :one
SELECT snapshot
FROM sandbox_composition
WHERE composition_digest = $1;

-- name: ListCompositionSnapshots :many
SELECT composition_digest, snapshot
FROM sandbox_composition
WHERE composition_digest = ANY(sqlc.arg(composition_digests)::varchar[]);

-- name: RegisterCompositionSnapshot :exec
INSERT INTO sandbox_composition (composition_digest, snapshot)
VALUES ($1, $2)
ON CONFLICT (composition_digest) DO NOTHING;

-- name: DisableRuntimeImage :exec
UPDATE runtime_image SET status = 2 WHERE id = $1 AND runtime_id = $2;

-- name: GetCompositionPrepullForUpdate :one
SELECT encode(p.target_key, 'hex') AS target_key, p.composition_digest, p.status, p.attempt_id,
       c.snapshot->'image_closure' AS image_closure, p.desired_nodes, p.ready_nodes, p.detail, p.started_at
FROM sandbox_composition_prepull p
JOIN sandbox_composition c ON c.composition_digest = p.composition_digest
WHERE p.target_key = decode($1::text, 'hex') AND p.composition_digest = $2
FOR UPDATE OF p;

-- name: CompositionPrepullReady :one
-- 在子查询锁定证明后聚合，防止创建事务内证明被并发撤销。
WITH locked_proofs AS MATERIALIZED (
    SELECT status
    FROM sandbox_composition_prepull
    WHERE composition_digest = $1 AND target_key = decode($2::text, 'hex')
    FOR SHARE
)
SELECT coalesce(bool_and(status = 2), false)::boolean AS ready
FROM locked_proofs;

-- name: StartCompositionPrepull :one
INSERT INTO sandbox_composition_prepull (
    target_key, composition_digest, status, attempt_id, desired_nodes, ready_nodes, detail, started_at
)
VALUES (decode($1::text, 'hex'), $2, 4, $3, 0, 0, $4, now())
ON CONFLICT (target_key, composition_digest) DO UPDATE
SET status = 4, attempt_id = EXCLUDED.attempt_id, desired_nodes = 0, ready_nodes = 0, detail = EXCLUDED.detail, started_at = now()
WHERE sandbox_composition_prepull.status <> 4 OR sandbox_composition_prepull.started_at <= sqlc.arg(stale_before)::timestamptz
RETURNING encode(target_key, 'hex') AS target_key, composition_digest, status, attempt_id,
          (SELECT c.snapshot->'image_closure' FROM sandbox_composition c
           WHERE c.composition_digest = sandbox_composition_prepull.composition_digest)::jsonb AS image_closure,
          desired_nodes, ready_nodes, detail, started_at;

-- name: UpdateCompositionPrepull :one
UPDATE sandbox_composition_prepull p
SET status = sqlc.arg(status)::smallint, desired_nodes = sqlc.arg(desired_nodes)::int,
    ready_nodes = sqlc.arg(ready_nodes)::int, detail = sqlc.arg(detail)
FROM sandbox_composition c
WHERE p.target_key = decode(sqlc.arg(target_key)::text, 'hex') AND p.composition_digest = sqlc.arg(composition_digest)::text
  AND p.status = 4 AND p.attempt_id = sqlc.arg(attempt_id)::text AND c.composition_digest = p.composition_digest
RETURNING encode(p.target_key, 'hex') AS target_key, p.composition_digest, p.status, p.attempt_id,
          c.snapshot->'image_closure' AS image_closure, p.desired_nodes, p.ready_nodes, p.detail, p.started_at;

-- name: GetToolByCode :one
SELECT id, code, name, CASE WHEN kind = 5 THEN 'infra' ELSE 'tool' END::text AS category, kind, eco_tags, resource_spec, status
FROM tool
WHERE code = $1;

-- name: ListTools :many
SELECT id, code, name, CASE WHEN kind = 5 THEN 'infra' ELSE 'tool' END::text AS category, kind, eco_tags, resource_spec, status
FROM tool
ORDER BY kind, code;

-- name: ListCatalogRuntimes :many
-- 目录提供已自检且可用的运行时与可用镜像版本；完整组合的预拉取证明在启动前校验。
-- 一次 JOIN 平铺取回后由 repo 按运行时分组,既避免按运行时逐个查镜像的 N+1,
-- 也不用 jsonb_agg —— 那会让生成的行类型退化成 interface{},把解码负担推给业务层。
SELECT r.code AS runtime_code, r.name AS runtime_name, r.eco, r.adapter_level, r.capability_impl, r.plugin_ref, r.adapter_spec,
       i.version AS image_version, i.image_url
FROM runtime r
JOIN runtime_image i
  ON i.runtime_id = r.id
 AND i.status = 1
JOIN runtime_verification v ON v.runtime_id = r.id AND v.image_id = i.id AND v.execution_digest = r.execution_digest
WHERE r.status = 1 AND v.selftest_status = 2
ORDER BY r.code, i.version DESC;

-- name: ListCatalogTools :many
-- eco_tags 只在服务端计算各运行时兼容组件,不会直接下发给编排端。
SELECT CASE WHEN kind = 5 THEN 'infra' ELSE 'tool' END::text AS category, code, name, kind, eco_tags, resource_spec
FROM tool
WHERE status = 1
ORDER BY kind, code;

-- name: EnsureTool :exec
INSERT INTO tool (id, code, name, kind, eco_tags, resource_spec, status)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (code) DO NOTHING;

-- name: GetToolByCodeForUpdate :one
SELECT id, code, name, CASE WHEN kind = 5 THEN 'infra' ELSE 'tool' END::text AS category, kind, eco_tags, resource_spec, status
FROM tool
WHERE code = $1
FOR UPDATE;

-- name: UpdateTool :one
UPDATE tool
SET name = $2,
    kind = $3,
    eco_tags = $4,
    resource_spec = $5,
    status = $6
WHERE id = $1
RETURNING id, code, name, CASE WHEN kind = 5 THEN 'infra' ELSE 'tool' END::text AS category, kind, eco_tags, resource_spec, status;

-- name: EnsureTenantQuota :exec
INSERT INTO tenant_quota (tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (tenant_id) DO NOTHING;

-- name: GetTenantQuotaForUpdate :one
SELECT tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min
FROM tenant_quota
WHERE tenant_id = $1
FOR UPDATE;

-- name: UpsertTenantQuota :one
INSERT INTO tenant_quota (tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (tenant_id) DO UPDATE
SET max_concurrent_sandbox = EXCLUDED.max_concurrent_sandbox,
    max_cpu = EXCLUDED.max_cpu,
    max_memory_mb = EXCLUDED.max_memory_mb,
    idle_timeout_min = EXCLUDED.idle_timeout_min,
    max_lifetime_min = EXCLUDED.max_lifetime_min,
    max_keepalive_min = EXCLUDED.max_keepalive_min,
    max_snapshot_retention_min = EXCLUDED.max_snapshot_retention_min
RETURNING tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min;

-- name: CountActiveSandboxes :one
SELECT COUNT(*)::bigint
FROM sandbox
WHERE tenant_id = $1 AND status IN (1, 2, 3, 4, 7, 8);

-- name: CreateSandbox :one
INSERT INTO sandbox (
    id, tenant_id, source_ref, scope_ref, composition_digest, access_profile, owner_account_id, phase, status,
    snapshot_enabled, code_storage_key, code_hash, init_code_ref, init_script_ref, snapshot_ref, snapshot_domains,
    snapshot_created_at, snapshot_expire_at, keep_alive_until, last_active_at, expire_at, created_at, updated_at
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9,
    $10, $11, $12, $13, $14, $15, $16, $17,
    $18, $19, now(), $20, now(), now()
)
RETURNING *;

-- name: InsertSandboxAccessGrants :exec
INSERT INTO sandbox_access_grant (tenant_id, sandbox_id, account_id)
SELECT sqlc.arg(tenant_id)::bigint, sqlc.arg(sandbox_id)::bigint, unnest(sqlc.arg(account_ids)::bigint[]);

-- name: ReplaceSandboxAccessGrants :exec
WITH removed AS (
    DELETE FROM sandbox_access_grant
    WHERE tenant_id = sqlc.arg(tenant_id)::bigint
      AND sandbox_id = sqlc.arg(sandbox_id)::bigint
      AND NOT (account_id = ANY(COALESCE(sqlc.arg(account_ids)::bigint[], '{}'::bigint[])))
)
INSERT INTO sandbox_access_grant (tenant_id, sandbox_id, account_id)
SELECT sqlc.arg(tenant_id)::bigint, sqlc.arg(sandbox_id)::bigint, unnest(COALESCE(sqlc.arg(account_ids)::bigint[], '{}'::bigint[]))
ON CONFLICT (tenant_id, sandbox_id, account_id) DO NOTHING;

-- name: ListSandboxAccessGrants :many
SELECT account_id
FROM sandbox_access_grant
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND sandbox_id = sqlc.arg(sandbox_id)::bigint
ORDER BY account_id;

-- name: ListSandboxAccessGrantsForSandboxes :many
SELECT grant_row.tenant_id, grant_row.sandbox_id, grant_row.account_id
FROM sandbox_access_grant AS grant_row
WHERE grant_row.sandbox_id = ANY(sqlc.arg(sandbox_ids)::bigint[])
ORDER BY grant_row.tenant_id, grant_row.sandbox_id, grant_row.account_id;

-- name: GetSandbox :one
SELECT *
FROM sandbox
WHERE tenant_id = $1 AND id = $2;

-- name: GetSandboxForUpdate :one
-- 沙箱生命周期、公开文件和归档共用权威行锁，跨副本串行化状态与版本写入。
SELECT *
FROM sandbox
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: LockSandboxChain :exec
-- 沙箱 ID 是全局雪花 ID;事务级 advisory lock 贯穿真实链能力调用,跨副本串行化 deploy/tx/reset。
SELECT pg_advisory_xact_lock($1::bigint);

-- name: ListSandboxesBySourceRef :many
SELECT *
FROM sandbox
WHERE tenant_id = $1 AND source_ref = $2 AND status <> 5
ORDER BY created_at DESC, id DESC;

-- name: GetSavedWorkspaceKey :one
-- 回收保留持久化代码指针，重建中断后仍可从同一稳定来源恢复。
SELECT s.code_storage_key
FROM sandbox s
JOIN sandbox_composition c ON c.composition_digest = s.composition_digest
WHERE s.tenant_id = $1 AND s.source_ref = $2
    AND (CASE WHEN @component_id::text = '' THEN s.scope_ref = s.source_ref
              ELSE s.scope_ref <> s.source_ref AND c.snapshot->'spec'->>'id' = @component_id::text END)
    AND s.code_storage_key <> '' AND s.code_hash IS NOT NULL
ORDER BY s.created_at DESC, s.id DESC LIMIT 1;

-- name: ListSandboxesByScopeRef :many
SELECT *
FROM sandbox
WHERE tenant_id = $1 AND scope_ref = $2 AND status <> 5
ORDER BY created_at DESC, id DESC;

-- name: ListImageRevocationCandidates :many
SELECT s.*
FROM sandbox s
JOIN sandbox_composition c ON c.composition_digest = s.composition_digest
WHERE s.id > sqlc.arg(after_id)::bigint
  AND s.status <> 5
  AND (s.resource_lease_until IS NULL OR s.resource_lease_until <= now())
  AND (
      s.image_security_revoked
      OR c.snapshot->>'composition_digest' IS DISTINCT FROM s.composition_digest
      OR CASE
          WHEN jsonb_typeof(c.snapshot->'image_closure') = 'array' THEN
              jsonb_array_length(c.snapshot->'image_closure') = 0
              OR EXISTS (
                  SELECT 1
                  FROM jsonb_array_elements(c.snapshot->'image_closure') AS item
                  WHERE COALESCE(item->>'image_url', '') = ''
                     OR COALESCE(item->>'image_url', '') <> ALL(sqlc.arg(admitted_image_urls)::text[])
              )
          ELSE true
      END
  )
ORDER BY s.id
LIMIT sqlc.arg(page_limit)::int;

-- name: ListRecycleCandidates :many
SELECT s.*
FROM sandbox s
JOIN tenant_quota tq ON tq.tenant_id = s.tenant_id
WHERE (s.resource_lease_until IS NULL OR s.resource_lease_until <= now())
  AND (
      s.status IN (4, 6)
      OR (s.status = 7 AND s.last_active_at <= sqlc.arg(ready_deadline)::timestamptz)
      OR (s.status = 8 AND s.keep_alive_until IS NULL AND s.last_active_at <= now() - make_interval(mins => tq.idle_timeout_min))
      OR (s.status IN (1, 2, 3, 7, 8) AND LEAST(s.expire_at, s.keep_alive_until) <= now())
  )
ORDER BY s.updated_at, s.id
LIMIT sqlc.arg(page_limit)::int;

-- name: ListPendingSandboxStarts :many
SELECT * FROM sandbox
WHERE (status = 1 OR (phase = 3 AND status IN (2, 7)) OR (resource_lease_token <> '' AND status IN (2, 7, 8))) AND updated_at <= $1
  AND (status <> 1 OR LEAST(expire_at, keep_alive_until) > now())
  AND (resource_lease_until IS NULL OR resource_lease_until <= now())
ORDER BY updated_at, id
LIMIT $2;

-- name: ClaimSandboxRecycle :one
UPDATE sandbox
SET status = CASE WHEN status = 6 THEN 6 ELSE 4 END,
    image_security_revoked = image_security_revoked OR sqlc.arg(image_revoked)::boolean,
    recycle_saved = CASE WHEN status IN (4, 6) THEN recycle_saved ELSE false END,
    resource_lease_token = sqlc.arg(lease_token)::varchar,
    resource_lease_until = now() + sqlc.arg(lease_seconds)::bigint * interval '1 second',
    updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = sqlc.arg(id)
  AND (status = sqlc.arg(expected_status)::smallint OR (status = 4 AND sqlc.arg(expected_status)::smallint <> 5))
  AND status <> 5
  AND (resource_lease_until IS NULL OR resource_lease_until <= now())
RETURNING *;

-- name: ClaimExpiredSandboxSnapshotCleanup :one
UPDATE sandbox
SET resource_lease_token = sqlc.arg(lease_token)::varchar,
    resource_lease_until = now() + sqlc.arg(lease_seconds)::bigint * interval '1 second',
    updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = sqlc.arg(id)
  AND status = 5
  AND snapshot_expire_at IS NOT NULL
  AND snapshot_expire_at <= now()
  AND (resource_lease_token = '' OR resource_lease_until IS NULL OR resource_lease_until <= now())
RETURNING *;

-- name: RenewSandboxResourceLease :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.resource_lease_until
    FROM sandbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(id)
      AND owned.status IN (1, 2, 4, 5, 6, 7, 8) AND owned.resource_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox AS s
SET resource_lease_until = GREATEST(l.resource_lease_until, clock_timestamp() + sqlc.arg(lease_seconds)::bigint * interval '1 second')
FROM current_lease l
WHERE s.id = l.id AND l.resource_lease_until > clock_timestamp();

-- name: ReleaseSandboxResourceLease :execrows
UPDATE sandbox
SET resource_lease_token = '', resource_lease_until = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = sqlc.arg(id)
  AND resource_lease_token = sqlc.arg(lease_token);

-- name: CompleteSandboxRecycle :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.resource_lease_until
    FROM sandbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id)
      AND owned.id = sqlc.arg(id)
      AND owned.status IN (4, 6)
      AND owned.resource_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox AS t
SET status = 5,
    snapshot_ref = CASE WHEN t.image_security_revoked AND (t.snapshot_ref IS NULL OR t.snapshot_ref = '' OR t.snapshot_expire_at IS NULL OR t.snapshot_expire_at <= now()) THEN NULL ELSE t.snapshot_ref END,
    snapshot_domains = CASE WHEN t.image_security_revoked AND (t.snapshot_ref IS NULL OR t.snapshot_ref = '' OR t.snapshot_expire_at IS NULL OR t.snapshot_expire_at <= now()) THEN '[]'::jsonb ELSE t.snapshot_domains END,
    snapshot_created_at = CASE WHEN t.image_security_revoked AND (t.snapshot_ref IS NULL OR t.snapshot_ref = '' OR t.snapshot_expire_at IS NULL OR t.snapshot_expire_at <= now()) THEN NULL ELSE t.snapshot_created_at END,
    snapshot_expire_at = CASE WHEN t.image_security_revoked AND (t.snapshot_ref IS NULL OR t.snapshot_ref = '' OR t.snapshot_expire_at IS NULL OR t.snapshot_expire_at <= now()) THEN NULL ELSE t.snapshot_expire_at END,
    resource_lease_token = '', resource_lease_until = NULL, updated_at = now()
FROM current_lease l
WHERE t.id = l.id AND l.resource_lease_until > clock_timestamp();

-- name: CompleteExpiredSandboxSnapshotCleanup :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.resource_lease_until
    FROM sandbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id)
      AND owned.id = sqlc.arg(id)
      AND owned.status = 5
      AND owned.snapshot_expire_at <= now()
      AND owned.resource_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox AS t
SET snapshot_ref = NULL,
    snapshot_domains = '[]'::jsonb,
    snapshot_created_at = NULL,
    snapshot_expire_at = NULL,
    resource_lease_token = '',
    resource_lease_until = NULL,
    updated_at = now()
FROM current_lease l
WHERE t.id = l.id AND l.resource_lease_until > clock_timestamp();

-- name: QueueSandboxRecycle :execrows
UPDATE sandbox
SET status = CASE WHEN status = 6 THEN 6 ELSE 4 END,
    recycle_saved = CASE WHEN status IN (4, 6) THEN recycle_saved ELSE false END,
    updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = sqlc.arg(id)
  AND status = sqlc.arg(expected_status)::smallint
  AND status <> 5;

-- name: MarkIdleSandboxes :exec
WITH candidates AS MATERIALIZED (
    SELECT s.id
    FROM sandbox AS s
    JOIN tenant_quota AS tq ON tq.tenant_id = s.tenant_id
    WHERE s.status = 2
      AND s.keep_alive_until IS NULL
      AND s.phase IN (2, 4)
      AND (s.resource_lease_until IS NULL OR s.resource_lease_until <= now())
      AND s.last_active_at <= now() - make_interval(mins => tq.idle_timeout_min)
    ORDER BY s.id
    FOR NO KEY UPDATE OF s SKIP LOCKED
)
UPDATE sandbox AS target
SET status = 8, updated_at = now()
FROM candidates
WHERE target.id = candidates.id;

-- name: ListSnapshotCleanupCandidates :many
SELECT *
FROM sandbox
WHERE status = 5 AND snapshot_expire_at IS NOT NULL AND snapshot_expire_at <= now()
  AND (resource_lease_token = '' OR resource_lease_until IS NULL OR resource_lease_until <= now())
ORDER BY snapshot_expire_at ASC, id ASC
LIMIT $1;

-- name: UpdateSandboxPhaseStatus :one
UPDATE sandbox AS target
SET phase = $3,
    status = $4,
    preparation_outcome = CASE
        WHEN target.preparation_outcome IS NULL AND ($4::smallint = 6::smallint OR $3::smallint IN (2::smallint, 4::smallint))
            THEN CASE WHEN $4::smallint = 6::smallint THEN 2::smallint ELSE 1::smallint END
        ELSE target.preparation_outcome
    END,
    preparation_finished_at = CASE
        WHEN target.preparation_outcome IS NULL AND ($4::smallint = 6::smallint OR $3::smallint IN (2::smallint, 4::smallint))
            THEN clock_timestamp()
        ELSE target.preparation_finished_at
    END,
    updated_at = now()
WHERE target.tenant_id = $1 AND target.id = $2
RETURNING *;

-- name: StartRetainedSandbox :execrows
WITH resume_time AS MATERIALIZED (SELECT clock_timestamp() AS checked_at)
UPDATE sandbox AS target
SET status = 1,
    recycle_saved = false,
    resource_lease_token = '',
    resource_lease_until = NULL,
    updated_at = resume_time.checked_at
FROM resume_time
WHERE target.tenant_id = sqlc.arg(tenant_id)
  AND target.id = sqlc.arg(id)
  AND NOT target.image_security_revoked
  AND (target.status = 3 OR (target.status = 5 AND target.snapshot_ref IS NOT NULL AND target.snapshot_ref <> '' AND target.snapshot_expire_at > resume_time.checked_at))
  AND LEAST(target.expire_at, target.keep_alive_until) > resume_time.checked_at
  AND (target.resource_lease_token = '' OR target.resource_lease_until IS NULL OR target.resource_lease_until <= resume_time.checked_at);

-- name: ClaimSandboxResources :one
WITH locked AS MATERIALIZED (
    SELECT owned.id FROM sandbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(id)
    FOR UPDATE OF owned
), claim_time AS MATERIALIZED (
    SELECT locked.id, clock_timestamp() AS checked_at FROM locked
)
UPDATE sandbox AS target
SET resource_lease_token = sqlc.arg(lease_token)::varchar,
    resource_lease_until = claim_time.checked_at + sqlc.arg(lease_seconds)::bigint * interval '1 second',
    updated_at = claim_time.checked_at
FROM claim_time
WHERE target.id = claim_time.id
  AND target.status = sqlc.arg(expected_status)::smallint
  AND target.status IN (1, 2, 7, 8)
  AND (target.status = 1 OR target.phase IN (2, 4))
  AND (target.status <> 1 OR LEAST(target.expire_at, target.keep_alive_until) > claim_time.checked_at)
  AND (target.resource_lease_until IS NULL OR target.resource_lease_until <= claim_time.checked_at)
RETURNING target.*;

-- name: MarkSandboxActive :one
-- 仅文件写入携带期望版本，版本比较与活跃登记共用一次条件更新。
UPDATE sandbox
SET last_active_at = now(),
    status = CASE WHEN status IN (7, 8) THEN 2 ELSE status END,
    workspace_revision = CASE WHEN sqlc.narg(expected_revision)::bigint IS NULL
                              THEN workspace_revision ELSE workspace_revision + 1 END,
    updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id)
  AND status IN (2, 7, 8)
  AND phase IN (2, 4)
  AND resource_lease_token = ''
  AND (sqlc.narg(expected_revision)::bigint IS NULL OR workspace_revision = sqlc.narg(expected_revision)::bigint)
RETURNING source_ref, composition_digest, owner_account_id, workspace_revision;

-- name: UpdateSandboxCode :execrows
UPDATE sandbox SET code_storage_key = $3, code_hash = $4,
    recycle_saved = (status = 4), updated_at = now()
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateSandboxAuthorizedAccounts :one
UPDATE sandbox SET updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: RevokeSandboxSharedAccount :many
WITH locked AS MATERIALIZED (
    SELECT candidate.id FROM sandbox AS candidate
    JOIN sandbox_access_grant AS access
      ON access.tenant_id = candidate.tenant_id AND access.sandbox_id = candidate.id
    WHERE candidate.tenant_id = sqlc.arg(tenant_id)
      AND candidate.source_ref = ANY(sqlc.arg(source_refs)::varchar[])
      AND access.account_id = sqlc.arg(account_id)::bigint
    ORDER BY candidate.id
    FOR UPDATE OF candidate
), revoked AS (
    DELETE FROM sandbox_access_grant AS access
    USING locked
    WHERE access.tenant_id = sqlc.arg(tenant_id)::bigint
      AND access.sandbox_id = locked.id
      AND access.account_id = sqlc.arg(account_id)::bigint
    RETURNING access.tenant_id, access.sandbox_id
)
UPDATE sandbox AS target
SET updated_at = now()
FROM revoked
WHERE target.tenant_id = revoked.tenant_id AND target.id = revoked.sandbox_id
RETURNING target.id;

-- name: UpdateSandboxSnapshot :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.resource_lease_until
    FROM sandbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2
      AND owned.resource_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox AS t SET snapshot_ref = $3, snapshot_domains = $4, snapshot_created_at = $5, snapshot_expire_at = $6, updated_at = now()
FROM current_lease l
WHERE t.id = l.id AND l.resource_lease_until > clock_timestamp()
RETURNING t.*;

-- name: CreateSandboxLifecycleOutbox :one
INSERT INTO sandbox_lifecycle_outbox AS outbox (id, tenant_id, sandbox_id, reason, trace_id, event_type, occurred_at, status, retry_count, last_error, lease_token, lease_until)
VALUES (sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(sandbox_id), sqlc.arg(reason), sqlc.arg(trace_id), sqlc.arg(event_type), sqlc.arg(occurred_at), 1, 0, NULL, '', NULL)
RETURNING outbox.*,
    (SELECT sb.source_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS source_ref,
    (SELECT sb.scope_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS scope_ref;

-- name: GetSandboxImageRevocationOutbox :one
SELECT outbox.*,
    (SELECT sb.source_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS source_ref,
    (SELECT sb.scope_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS scope_ref
FROM sandbox_lifecycle_outbox outbox
WHERE outbox.tenant_id = sqlc.arg(tenant_id)::bigint
  AND outbox.sandbox_id = sqlc.arg(sandbox_id)::bigint
  AND outbox.event_type = 1
ORDER BY outbox.occurred_at DESC, outbox.id DESC
LIMIT 1;

-- name: ClaimSandboxLifecycleOutboxByID :one
WITH candidate AS MATERIALIZED (
    SELECT id
    FROM sandbox_lifecycle_outbox
    WHERE tenant_id = sqlc.arg(tenant_id)::bigint
      AND id = sqlc.arg(id)::bigint
      AND (status IN (1, 4) OR (status = 2 AND lease_until <= sqlc.arg(stale_before)::timestamptz))
      AND retry_count < sqlc.arg(max_attempts)::int
    FOR UPDATE SKIP LOCKED
)
UPDATE sandbox_lifecycle_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, lease_token = sqlc.arg(lease_token)::text, lease_until = sqlc.arg(lease_until)::timestamptz
FROM candidate
WHERE outbox.id = candidate.id
RETURNING outbox.*,
    (SELECT sb.source_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS source_ref,
    (SELECT sb.scope_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS scope_ref;

-- name: ClaimPendingSandboxLifecycleOutbox :many
WITH exhausted AS (
    UPDATE sandbox_lifecycle_outbox AS expired
    SET status = 4, last_error = 'recycle lease expired after retry limit', lease_token = '', lease_until = NULL
    WHERE expired.status = 2 AND expired.lease_until <= @stale_before::timestamptz AND expired.retry_count >= @max_attempts
    RETURNING expired.id
), candidates AS (
    SELECT o.id
    FROM sandbox_lifecycle_outbox o
    WHERE (o.status IN (1, 4) OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz))
      AND o.retry_count < @max_attempts
    ORDER BY o.occurred_at ASC, o.id ASC
    LIMIT @page_limit
    FOR UPDATE SKIP LOCKED
)
UPDATE sandbox_lifecycle_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, lease_token = @lease_token, lease_until = @lease_until::timestamptz
FROM candidates
WHERE outbox.id = candidates.id
RETURNING outbox.*,
    (SELECT sb.source_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS source_ref,
    (SELECT sb.scope_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (outbox.tenant_id, outbox.sandbox_id))::varchar AS scope_ref;

-- name: MarkSandboxLifecycleOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM sandbox_lifecycle_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox_lifecycle_outbox AS t
SET status = 3, last_error = NULL, lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.*,
    (SELECT sb.source_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (t.tenant_id, t.sandbox_id))::varchar AS source_ref,
    (SELECT sb.scope_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (t.tenant_id, t.sandbox_id))::varchar AS scope_ref;

-- name: MarkSandboxLifecycleOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM sandbox_lifecycle_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox_lifecycle_outbox AS t
SET status = 4, last_error = sqlc.arg(last_error), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.*,
    (SELECT sb.source_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (t.tenant_id, t.sandbox_id))::varchar AS source_ref,
    (SELECT sb.scope_ref FROM sandbox sb WHERE (sb.tenant_id, sb.id) = (t.tenant_id, t.sandbox_id))::varchar AS scope_ref;

-- name: StatsByTenant :one
SELECT
  COUNT(*) FILTER (WHERE s.status IN (1, 2, 3, 4, 7, 8))::bigint AS active_sandbox_count,
  tq.max_concurrent_sandbox,
  tq.max_cpu,
  tq.max_memory_mb,
  tq.idle_timeout_min,
  tq.max_lifetime_min,
  tq.max_keepalive_min,
  tq.max_snapshot_retention_min
FROM tenant_quota tq
LEFT JOIN sandbox s ON s.tenant_id = tq.tenant_id
WHERE tq.tenant_id = $1
GROUP BY tq.max_concurrent_sandbox, tq.max_cpu, tq.max_memory_mb, tq.idle_timeout_min, tq.max_lifetime_min, tq.max_keepalive_min, tq.max_snapshot_retention_min;

-- name: ReadSandboxAlertMetrics :one
SELECT (SELECT count(*)::bigint FROM sandbox WHERE status=2) AS active_count,
 (SELECT COALESCE(max(GREATEST(EXTRACT(EPOCH FROM (sqlc.arg(observed_at)::timestamptz-created_at)),0)),0)::float8 FROM sandbox WHERE status=1) AS pending_seconds,
 (SELECT COALESCE(count(*) FILTER (WHERE preparation_outcome = 2)::float8 / NULLIF(count(*),0),0)::float8
  FROM sandbox
  WHERE preparation_outcome IS NOT NULL
    AND preparation_finished_at BETWEEN sqlc.arg(window_from)::timestamptz AND sqlc.arg(observed_at)::timestamptz) AS failed_rate;
