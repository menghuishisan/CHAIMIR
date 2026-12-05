-- name: GetRuntimeByCode :one
SELECT id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at
FROM runtime
WHERE code = $1;

-- name: GetRuntimeByID :one
SELECT id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at
FROM runtime
WHERE id = $1;

-- name: ListRuntimes :many
SELECT id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at
FROM runtime
ORDER BY created_at DESC, id DESC;

-- name: EnsureRuntime :exec
INSERT INTO runtime (id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, '{}', COALESCE(NULLIF(sqlc.arg(status)::smallint, 0), 2), now(), now())
ON CONFLICT (code) DO NOTHING;

-- name: GetRuntimeByCodeForUpdate :one
SELECT id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at
FROM runtime
WHERE code = $1
FOR UPDATE;

-- name: UpdateRuntime :one
UPDATE runtime
SET name = $2,
    eco = $3,
    adapter_level = $4,
    adapter_spec = $5,
    capability_impl = $6,
    plugin_ref = $7,
    selftest_status = $8,
    selftest_detail = $9,
    status = $10,
    updated_at = now()
WHERE id = $1
RETURNING id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at;

-- name: GetRuntimeByIDForUpdate :one
-- 运行时更新必须在同一事务内比较旧执行契约并写入新状态,防止并发更新覆盖自检结论。
SELECT id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at
FROM runtime
WHERE id = $1
FOR UPDATE;

-- name: StartRuntimeSelftest :one
-- 自检启动时写入唯一批次并退回接入中,并发契约更新或停用可使旧批次自然失效。
UPDATE runtime
SET selftest_status = 1, selftest_detail = $2, status = 2, updated_at = now()
WHERE id = $1 AND status <> 3
RETURNING id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at;

-- name: FinishRuntimeSelftest :one
-- 只允许仍处于接入中的同一自检批次写回,防止旧结果覆盖并发配置更新或停用。
UPDATE runtime
SET selftest_status = $2, selftest_detail = $3, status = $4, updated_at = now()
WHERE id = $1
  AND selftest_status = 1
  AND status = 2
  AND selftest_detail->>'attempt_id' = sqlc.arg(attempt_id)::text
RETURNING id, code, name, eco, adapter_level, adapter_spec, capability_impl, plugin_ref, selftest_status, selftest_detail, status, created_at, updated_at;

-- name: GetRuntimeImageByID :one
SELECT id, runtime_id, image_url, version, status, genesis_baked, created_at
FROM runtime_image
WHERE id = $1 AND runtime_id = $2;

-- name: GetRuntimeImageByVersion :one
SELECT id, runtime_id, image_url, version, status, genesis_baked, created_at
FROM runtime_image
WHERE runtime_id = $1 AND version = $2 AND status = 1;

-- name: GetRuntimeImageByVersionForShare :one
SELECT id, runtime_id, image_url, version, status, genesis_baked, created_at
FROM runtime_image
WHERE runtime_id = $1 AND version = $2 AND status = 1
FOR SHARE;

-- name: ListRuntimeImages :many
SELECT id, runtime_id, image_url, version, status, genesis_baked, created_at
FROM runtime_image
WHERE runtime_id = $1
ORDER BY created_at DESC, id DESC;

-- name: CountAvailableRuntimeImagesByRuntime :many
-- 运行时列表的接入进度要知道每个运行时有几个可用镜像版本:一次分组计数,不逐个运行时取镜像列表。
SELECT runtime_id, COUNT(*)::bigint AS count
FROM runtime_image
WHERE status = 1
GROUP BY runtime_id;

-- name: CreateRuntimeImage :one
INSERT INTO runtime_image (id, runtime_id, image_url, version, status, genesis_baked, created_at)
VALUES ($1, $2, $3, $4, 1, $5, now())
RETURNING id, runtime_id, image_url, version, status, genesis_baked, created_at;

-- name: GetRuntimeImageByIDForUpdate :one
-- 镜像停用在同一事务内锁定准入记录并撤销引用它的组合证明。
SELECT id, runtime_id, image_url, version, status, genesis_baked, created_at
FROM runtime_image
WHERE id = $1 AND runtime_id = $2
FOR UPDATE;

-- name: LockCompositionRuntimes :many
SELECT id FROM runtime WHERE id = ANY(sqlc.arg(runtime_ids)::bigint[]) ORDER BY id FOR SHARE;

-- name: LockCompositionImages :many
SELECT id FROM runtime_image WHERE id = ANY(sqlc.arg(image_ids)::bigint[]) ORDER BY id FOR SHARE;

-- name: LockCompositionTools :many
SELECT id FROM tool WHERE id = ANY(sqlc.arg(tool_ids)::bigint[]) ORDER BY id FOR SHARE;

-- name: GetCompositionSnapshot :one
SELECT composition_digest, snapshot, status, created_at, updated_at
FROM sandbox_composition
WHERE composition_digest = $1 AND status = 1;

-- name: UpsertCompositionSnapshot :exec
INSERT INTO sandbox_composition (composition_digest, snapshot, status, created_at, updated_at)
VALUES ($1, $2, 1, now(), now())
ON CONFLICT (composition_digest) DO UPDATE
SET snapshot = EXCLUDED.snapshot,
    status = 1,
    updated_at = now();

-- name: DisableRuntimeImage :one
UPDATE runtime_image
SET status = 2
WHERE id = $1 AND runtime_id = $2
RETURNING id, runtime_id, image_url, version, status, genesis_baked, created_at;

-- name: GetCompositionPrepullForUpdate :one
SELECT id, target_key, composition_digest, status, attempt_id, daemonset_name, image_closure,
       desired_nodes, ready_nodes, detail, started_at, completed_at, created_at, updated_at
FROM sandbox_composition_prepull
WHERE target_key = $1 AND composition_digest = $2
FOR UPDATE;

-- name: CompositionPrepullReady :one
-- 在子查询锁定证明后聚合，防止创建事务内证明被并发撤销。
WITH locked_proofs AS MATERIALIZED (
    SELECT status
    FROM sandbox_composition_prepull
    WHERE composition_digest = $1 AND target_key = $2
    ORDER BY id
    FOR SHARE
)
SELECT coalesce(bool_and(status = 2), false)::boolean AS ready
FROM locked_proofs;

-- 启动资源租约是证明消费的短生命周期门禁。目录变更若观察到它，必须回滚并让当前启动完成；目录变更先提交时，后续启动会在快照计划校验处失败。
-- name: CompositionHasActiveStartupForRuntime :one
SELECT EXISTS (
    SELECT 1
    FROM sandbox s
    JOIN sandbox_composition c ON c.composition_digest = s.composition_digest
    WHERE s.resource_lease_token <> ''
      AND (s.status = 1 OR (s.phase = 3 AND s.status IN (2, 7)))
      AND c.snapshot->'runtimes' @> jsonb_build_array(jsonb_build_object('runtime_id', $1::bigint))
)::boolean AS active;

-- name: CompositionHasActiveStartupForImage :one
SELECT EXISTS (
    SELECT 1
    FROM sandbox s
    JOIN sandbox_composition c ON c.composition_digest = s.composition_digest
    WHERE s.resource_lease_token <> ''
      AND (s.status = 1 OR (s.phase = 3 AND s.status IN (2, 7)))
      AND c.snapshot->'runtimes' @> jsonb_build_array(jsonb_build_object('image_id', $1::bigint))
)::boolean AS active;

-- name: CompositionHasActiveStartupForComponent :one
SELECT EXISTS (
    SELECT 1
    FROM sandbox s
    JOIN sandbox_composition c ON c.composition_digest = s.composition_digest
    WHERE s.resource_lease_token <> ''
      AND (s.status = 1 OR (s.phase = 3 AND s.status IN (2, 7)))
      AND c.snapshot->'components' @> jsonb_build_array(jsonb_build_object('code', $1::text))
)::boolean AS active;

-- name: StartCompositionPrepull :one
INSERT INTO sandbox_composition_prepull (
    id, target_key, composition_digest, status, attempt_id, daemonset_name, image_closure,
    desired_nodes, ready_nodes, detail, started_at, completed_at, created_at, updated_at
)
VALUES ($1, $2, $3, 4, $4, '', $5, 0, 0, $6, now(), NULL, now(), now())
ON CONFLICT (target_key, composition_digest) DO UPDATE
SET status = 4, attempt_id = EXCLUDED.attempt_id, daemonset_name = '', image_closure = EXCLUDED.image_closure,
    desired_nodes = 0, ready_nodes = 0, detail = EXCLUDED.detail, started_at = now(), completed_at = NULL, updated_at = now()
WHERE sandbox_composition_prepull.status <> 4 OR sandbox_composition_prepull.started_at <= sqlc.arg(stale_before)::timestamptz
RETURNING id, target_key, composition_digest, status, attempt_id, daemonset_name, image_closure,
          desired_nodes, ready_nodes, detail, started_at, completed_at, created_at, updated_at;

-- name: UpdateCompositionPrepull :one
UPDATE sandbox_composition_prepull
SET status = sqlc.arg(status)::smallint, daemonset_name = sqlc.arg(daemonset_name)::text, desired_nodes = sqlc.arg(desired_nodes)::int, ready_nodes = sqlc.arg(ready_nodes)::int, detail = sqlc.arg(detail),
    completed_at = CASE WHEN sqlc.arg(status)::smallint = 2 OR sqlc.arg(status)::smallint = 3 THEN now() ELSE NULL END, updated_at = now()
WHERE target_key = sqlc.arg(target_key)::text AND composition_digest = sqlc.arg(composition_digest)::text AND status = 4 AND attempt_id = sqlc.arg(attempt_id)::text
RETURNING id, target_key, composition_digest, status, attempt_id, daemonset_name, image_closure,
          desired_nodes, ready_nodes, detail, started_at, completed_at, created_at, updated_at;

-- name: InvalidateCompositionPrepullByRuntime :exec
UPDATE sandbox_composition_prepull p
SET status = 1, detail = sqlc.arg(detail), completed_at = NULL, updated_at = now()
FROM sandbox_composition c
WHERE c.composition_digest = p.composition_digest AND p.status <> 1
  AND c.snapshot->'runtimes' @> jsonb_build_array(jsonb_build_object('runtime_id', sqlc.arg(runtime_id)::bigint));

-- name: InvalidateCompositionPrepullByRuntimeImage :many
UPDATE sandbox_composition_prepull p
SET status = 1, detail = sqlc.arg(detail), completed_at = NULL, updated_at = now()
FROM sandbox_composition c
WHERE c.composition_digest = p.composition_digest
  AND c.snapshot->'runtimes' @> jsonb_build_array(jsonb_build_object('image_id', sqlc.arg(image_id)::bigint))
RETURNING p.*;

-- name: InvalidateCompositionPrepullByComponent :exec
UPDATE sandbox_composition_prepull p
SET status = 1, detail = sqlc.arg(detail), completed_at = NULL, updated_at = now()
FROM sandbox_composition c
WHERE c.composition_digest = p.composition_digest AND p.status <> 1
  AND c.snapshot->'components' @> jsonb_build_array(jsonb_build_object('code', sqlc.arg(component_code)::text));

-- name: GetToolByCode :one
SELECT id, code, name, category, kind, eco_tags, resource_spec, status, created_at, updated_at
FROM tool
WHERE code = $1;

-- name: ListTools :many
SELECT id, code, name, category, kind, eco_tags, resource_spec, status, created_at, updated_at
FROM tool
ORDER BY created_at DESC, id DESC;

-- name: ListCatalogRuntimes :many
-- 目录提供已自检且可用的运行时与可用镜像版本；完整组合的预拉取证明在启动前校验。
-- 一次 JOIN 平铺取回后由 repo 按运行时分组,既避免按运行时逐个查镜像的 N+1,
-- 也不用 jsonb_agg —— 那会让生成的行类型退化成 interface{},把解码负担推给业务层。
SELECT r.code AS runtime_code, r.name AS runtime_name, r.eco, r.adapter_level, r.capability_impl, r.plugin_ref, r.adapter_spec,
       i.version AS image_version
FROM runtime r
JOIN runtime_image i
  ON i.runtime_id = r.id
 AND i.status = 1
WHERE r.status = 1 AND r.selftest_status = 2
ORDER BY r.code, i.version DESC;

-- name: ListCatalogTools :many
-- eco_tags 只在服务端计算各运行时兼容组件,不会直接下发给编排端。
SELECT category, code, name, kind, eco_tags, resource_spec
FROM tool
WHERE status = 1
ORDER BY category, code;

-- name: EnsureTool :exec
INSERT INTO tool (id, code, name, category, kind, eco_tags, resource_spec, status, created_at, updated_at)
VALUES ($1, $2, $3, 'tool', $4, $5, $6, $7, now(), now())
ON CONFLICT (code) DO NOTHING;

-- name: GetToolByCodeForUpdate :one
SELECT id, code, name, category, kind, eco_tags, resource_spec, status, created_at, updated_at
FROM tool
WHERE code = $1
FOR UPDATE;

-- name: UpdateTool :one
UPDATE tool
SET name = $2,
    kind = $3,
    eco_tags = $4,
    resource_spec = $5,
    status = $6,
    updated_at = now()
WHERE id = $1
RETURNING id, code, name, category, kind, eco_tags, resource_spec, status, created_at, updated_at;

-- name: GetTenantQuota :one
SELECT tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min, updated_at
FROM tenant_quota
WHERE tenant_id = $1;

-- name: EnsureTenantQuota :exec
INSERT INTO tenant_quota (tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (tenant_id) DO NOTHING;

-- name: GetTenantQuotaForUpdate :one
SELECT tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min, updated_at
FROM tenant_quota
WHERE tenant_id = $1
FOR UPDATE;

-- name: UpsertTenantQuota :one
INSERT INTO tenant_quota (tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (tenant_id) DO UPDATE
SET max_concurrent_sandbox = EXCLUDED.max_concurrent_sandbox,
    max_cpu = EXCLUDED.max_cpu,
    max_memory_mb = EXCLUDED.max_memory_mb,
    idle_timeout_min = EXCLUDED.idle_timeout_min,
    max_lifetime_min = EXCLUDED.max_lifetime_min,
    max_keepalive_min = EXCLUDED.max_keepalive_min,
    max_snapshot_retention_min = EXCLUDED.max_snapshot_retention_min,
    updated_at = now()
RETURNING tenant_id, max_concurrent_sandbox, max_cpu, max_memory_mb, idle_timeout_min, max_lifetime_min, max_keepalive_min, max_snapshot_retention_min, updated_at;

-- name: CountActiveSandboxes :one
SELECT COUNT(*)::bigint
FROM sandbox
WHERE tenant_id = $1 AND status IN (1, 2, 3, 4, 7, 8);

-- name: CreateSandbox :one
INSERT INTO sandbox (
    id, tenant_id, namespace, source_ref, scope_ref, composition_digest, composition_snapshot, access_profile, owner_account_id, shared_account_ids, phase, status,
    keep_alive, snapshot_enabled, code_storage_key, code_hash, init_code_ref, init_script_ref, snapshot_ref, snapshot_domains,
    snapshot_created_at, snapshot_expire_at, keep_alive_until, last_active_at, expire_at, created_at, updated_at
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21,
    $22, $23, now(), $24, now(), now()
)
RETURNING *;

-- name: GetSandbox :one
SELECT *
FROM sandbox
WHERE tenant_id = $1 AND id = $2;

-- name: ClaimSandboxWorkspaceRevision :one
-- 用户写入必须携带最近一次读取到的 revision;不一致时不更新,由 service 返回冲突。
UPDATE sandbox
SET workspace_revision = workspace_revision + 1,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
  AND workspace_revision = sqlc.arg(expected_revision)::bigint
  AND phase IN (2, 4) AND status IN (2, 7, 8)
  AND resource_lease_token = ''
RETURNING workspace_revision;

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
SELECT code_storage_key
FROM sandbox
WHERE tenant_id = $1 AND source_ref = $2
    AND (CASE WHEN @component_id::text = '' THEN scope_ref = source_ref
              ELSE scope_ref <> source_ref AND composition_snapshot->'spec'->>'id' = @component_id::text END)
    AND code_storage_key <> '' AND code_hash IS NOT NULL AND code_hash <> ''
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: ListSandboxesByScopeRef :many
SELECT *
FROM sandbox
WHERE tenant_id = $1 AND scope_ref = $2 AND status <> 5
ORDER BY created_at DESC, id DESC;

-- name: ListRecycleCandidates :many
SELECT s.*
FROM sandbox s
JOIN tenant_quota tq ON tq.tenant_id = s.tenant_id
WHERE (s.resource_lease_until IS NULL OR s.resource_lease_until <= now())
  AND (
      s.status IN (4, 6)
      OR (s.status = 7 AND s.last_active_at <= $1)
      OR (s.status = 8 AND s.keep_alive = false AND s.last_active_at <= now() - make_interval(mins => tq.idle_timeout_min))
      OR (s.status IN (1, 2, 3, 7, 8) AND LEAST(s.expire_at, s.keep_alive_until) <= now())
  )
ORDER BY s.updated_at ASC, s.id ASC
LIMIT $2;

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
SET status = 5, resource_lease_token = '', resource_lease_until = NULL, updated_at = now()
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
      AND s.keep_alive = false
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
UPDATE sandbox
SET phase = $3, status = $4, updated_at = now()
WHERE tenant_id = $1 AND id = $2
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
UPDATE sandbox
SET last_active_at = now(),
    status = CASE WHEN status IN (7, 8) THEN 2 ELSE status END,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
  AND status IN (2, 7, 8)
  AND phase IN (2, 4)
  AND resource_lease_token = ''
RETURNING *;

-- name: UpdateSandboxCode :one
UPDATE sandbox SET code_storage_key = $3, code_hash = $4,
    recycle_saved = (status = 4), updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: UpdateSandboxAuthorizedAccounts :one
WITH updated AS (
    UPDATE sandbox SET shared_account_ids = $3, updated_at = now()
    WHERE sandbox.tenant_id = $1 AND sandbox.id = $2 RETURNING sandbox.id
)
SELECT s.*
FROM sandbox s JOIN updated u ON u.id = s.id;

-- name: RevokeSandboxSharedAccount :many
WITH locked AS MATERIALIZED (
    SELECT candidate.id FROM sandbox AS candidate
    WHERE candidate.tenant_id = sqlc.arg(tenant_id)
      AND candidate.source_ref = ANY(sqlc.arg(source_refs)::varchar[])
      AND sqlc.arg(account_id)::bigint = ANY(candidate.shared_account_ids)
    ORDER BY candidate.id
    FOR UPDATE OF candidate
)
UPDATE sandbox AS target
SET shared_account_ids = array_remove(target.shared_account_ids, sqlc.arg(account_id)::bigint), updated_at = now()
FROM locked
WHERE target.tenant_id = sqlc.arg(tenant_id) AND target.id = locked.id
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

-- name: CreateSandboxEvent :one
INSERT INTO sandbox_event (id, tenant_id, sandbox_id, event_type, detail, created_at)
VALUES ($1, $2, $3, $4, $5, now())
RETURNING id, tenant_id, sandbox_id, event_type, detail, created_at;

-- name: CreateSandboxRecycleOutbox :one
INSERT INTO sandbox_recycle_outbox (id, tenant_id, sandbox_id, source_ref, scope_ref, reason, trace_id, recycled_at, status, retry_count, last_error, created_at, updated_at, lease_token, lease_until)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, 0, NULL, now(), now(), '', NULL)
RETURNING *;

-- name: ClaimPendingSandboxRecycleOutbox :many
WITH exhausted AS (
    UPDATE sandbox_recycle_outbox AS expired
    SET status = 4, last_error = 'recycle lease expired after retry limit', updated_at = now(), lease_token = '', lease_until = NULL
    WHERE expired.status = 2 AND expired.lease_until <= @stale_before::timestamptz AND expired.retry_count >= @max_attempts
    RETURNING expired.id
), candidates AS (
    SELECT o.id
    FROM sandbox_recycle_outbox o
    WHERE (o.status IN (1, 4) OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz))
      AND o.retry_count < @max_attempts
    ORDER BY o.created_at ASC, o.id ASC
    LIMIT @page_limit
    FOR UPDATE SKIP LOCKED
)
UPDATE sandbox_recycle_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, updated_at = now(), lease_token = @lease_token, lease_until = @lease_until::timestamptz
FROM candidates
WHERE outbox.id = candidates.id
RETURNING outbox.id, outbox.tenant_id, outbox.sandbox_id, outbox.source_ref, outbox.scope_ref, outbox.reason, outbox.trace_id, outbox.recycled_at, outbox.status, outbox.retry_count, outbox.last_error, outbox.created_at, outbox.updated_at, outbox.lease_token, outbox.lease_until;

-- name: MarkSandboxRecycleOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM sandbox_recycle_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox_recycle_outbox AS t
SET status = 3, last_error = NULL, updated_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.*;

-- name: MarkSandboxRecycleOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM sandbox_recycle_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(id) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sandbox_recycle_outbox AS t
SET status = 4, last_error = sqlc.arg(last_error), updated_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.*;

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
 (SELECT COALESCE(count(*) FILTER (WHERE detail->>'status'='6')::float8 / NULLIF(count(*),0),0)::float8
  FROM (SELECT DISTINCT ON (sandbox_id) sandbox_id,detail FROM sandbox_event
        WHERE created_at BETWEEN sqlc.arg(window_from)::timestamptz AND sqlc.arg(observed_at)::timestamptz
          AND event_type IN ('phase_change','error') AND detail->>'status' IN ('2','6')
        ORDER BY sandbox_id,created_at DESC,id DESC) outcomes) AS failed_rate;
