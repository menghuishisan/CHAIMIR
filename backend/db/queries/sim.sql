-- name: GetSimPackageByCodeVersion :one
SELECT id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
       backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE code = $1 AND version = $2;

-- name: GetSimPackageByID :one
SELECT id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
       backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE id = $1;

-- name: GetSimPackageForUpdate :one
SELECT id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
       backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE id = $1
FOR UPDATE;

-- name: ListSimPackages :many
SELECT id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
       backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE ($1::smallint = 0 OR status = $1)
  AND ($2::text = '' OR category = $2)
  AND ($3::text = '' OR code ILIKE '%' || $3 || '%' OR name ILIKE '%' || $3 || '%')
  AND ($6::bigint = 0 OR (author_type = 2 AND author_id = $6))
ORDER BY updated_at DESC, id DESC
LIMIT $4 OFFSET $5;

-- name: ListLatestRejectionsByPackages :many
-- 已退回场景的退回意见:当前页每个包最近一次「退回」审核的意见,一次查询;没有退回记录的包不出现。
SELECT DISTINCT ON (package_id) package_id, comment
FROM sim_package_review
WHERE package_id = ANY(sqlc.arg(package_ids)::bigint[]) AND result = 3
ORDER BY package_id, updated_at DESC, id DESC;

-- name: CountSimPackages :one
SELECT COUNT(*)::bigint
FROM sim_package
WHERE ($1::smallint = 0 OR status = $1)
  AND ($2::text = '' OR category = $2)
  AND ($3::text = '' OR code ILIKE '%' || $3 || '%' OR name ILIKE '%' || $3 || '%')
  AND ($4::bigint = 0 OR (author_type = 2 AND author_id = $4));

-- name: CountSimPackagesByStatus :many
-- 我的仿真场景的状态分段计数:套用分类、关键词与作者范围,不套用状态筛选;按场景去重(同一场景多个版本只算一个)。
SELECT status, COUNT(DISTINCT code)::bigint AS count
FROM sim_package
WHERE (sqlc.arg(category)::text = '' OR category = sqlc.arg(category)::text)
  AND (sqlc.arg(keyword)::text = '' OR code ILIKE '%' || sqlc.arg(keyword)::text || '%' OR name ILIKE '%' || sqlc.arg(keyword)::text || '%')
  AND (sqlc.arg(author_id)::bigint = 0 OR (author_type = 2 AND author_id = sqlc.arg(author_id)::bigint))
GROUP BY status;

-- name: CountSimPackagesByCategory :many
-- 分类分段计数:套用状态、关键词与作者范围,不套用分类筛选(接口总览「分段计数」);按场景去重。
SELECT category, COUNT(DISTINCT code)::bigint AS count
FROM sim_package
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR code ILIKE '%' || sqlc.arg(keyword)::text || '%' OR name ILIKE '%' || sqlc.arg(keyword)::text || '%')
  AND (sqlc.arg(author_id)::bigint = 0 OR (author_type = 2 AND author_id = sqlc.arg(author_id)::bigint))
GROUP BY category
ORDER BY category;

-- name: ListSimPackageVersions :many
SELECT id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
       backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE code = $1
ORDER BY created_at DESC, id DESC;

-- name: CreateSimPackage :one
INSERT INTO sim_package (
    id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
    backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, now(), now())
RETURNING id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
          backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at;

-- name: UpsertBuiltinSimPackage :one
-- 平台内置仿真包按 (code, version) 幂等入库。
-- 内置包不来自教师上传,而是平台随版本交付的标准库(见 docs/04-仿真可视化引擎/08-可视化SDK与交互协议.md §8),
-- 故直接落 author_type=1、compute=1(浏览器执行)、status=3(已上架):它不经审核流程,
-- 审核针对的是外部提交的包;entry/backend_adapter 恒为 NULL —— 内置包由 sim-sdk registry 按 code 装配。
-- 重跑部署 seed 时按 code+version 覆盖协议字段,不新建行、不改 created_at。
INSERT INTO sim_package (
    id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
    backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at
)
VALUES ($1, $2, $3, $4, $5, 1, $6, $7, $8, NULL, NULL, '{}'::jsonb, $9, $10, 1, NULL, 3, now(), now())
ON CONFLICT (code, version) DO UPDATE
SET name = EXCLUDED.name,
    category = EXCLUDED.category,
    scale_limit = EXCLUDED.scale_limit,
    bundle_key = EXCLUDED.bundle_key,
    bundle_hash = EXCLUDED.bundle_hash,
    interaction_schema = EXCLUDED.interaction_schema,
    code_trace = EXCLUDED.code_trace,
    status = EXCLUDED.status,
    updated_at = now()
RETURNING id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
          backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at;

-- name: ArchiveRetiredBuiltinSimPackages :many
-- 下架已从标准库移除的内置包。
-- 内置包被删掉版本时不能物理删除:已有实验定义与仿真会话按 (code, version) 引用它,
-- 删了会让历史实验取不到场景。改为 status=4(已下架),既让新建选不到、也保住旧引用可解释。
UPDATE sim_package
SET status = 4, updated_at = now()
WHERE author_type = 1
  AND status <> 4
  AND (code || '@' || version) <> ALL(sqlc.arg(live_keys)::text[])
RETURNING id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
          backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at;

-- name: UpdateSimPackageDraft :one
-- 更新草稿或被退回的包。compute、backend_adapter 与 author_type 不在可更新列中:
-- 它们由服务端按作者类型派生,更新一个包不改变它的作者,也就不该改变执行位置与运行能力。
UPDATE sim_package
SET name = $2,
    category = $3,
    scale_limit = $4,
    bundle_key = $5,
    bundle_hash = $6,
    entry = $7,
    interaction_schema = $8,
    code_trace = $9,
    status = $10,
    updated_at = now()
WHERE id = $1 AND status IN (1, 5)
RETURNING id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
          backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at;

-- name: UpdateSimPackageStatus :one
UPDATE sim_package
SET status = $2, updated_at = now()
WHERE id = $1
RETURNING id, code, version, name, category, compute, scale_limit, bundle_key, bundle_hash, entry,
          backend_adapter, backend_config, interaction_schema, code_trace, author_type, author_id, status, created_at, updated_at;

-- name: CreateSimPackageReview :one
INSERT INTO sim_package_review (id, package_id, submitter_id, preview_report, reviewer_id, result, comment, created_at, updated_at)
VALUES ($1, $2, $3, $4, NULL, 1, NULL, now(), now())
RETURNING id, package_id, submitter_id, preview_report, reviewer_id, result, comment, created_at, updated_at;

-- name: GetSimReviewByID :one
SELECT id, package_id, submitter_id, preview_report, reviewer_id, result, comment, created_at, updated_at
FROM sim_package_review
WHERE id = $1;

-- name: GetLatestSimReviewForPackage :one
SELECT id, package_id, submitter_id, preview_report, reviewer_id, result, comment, created_at, updated_at
FROM sim_package_review
WHERE package_id = $1
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: ListSimReviews :many
SELECT r.id, r.package_id, r.submitter_id, r.preview_report, r.reviewer_id, r.result, r.comment, r.created_at, r.updated_at,
       p.code, p.version, p.name, p.category, p.compute, p.status
FROM sim_package_review r
JOIN sim_package p ON p.id = r.package_id
WHERE ($1::smallint = 0 OR r.result = $1)
ORDER BY r.created_at ASC, r.id ASC
LIMIT $2 OFFSET $3;

-- name: CountSimReviewsByResult :many
-- 仿真治理队列的审核结论分段计数(待审核 / 已通过 / 已退回)。
SELECT result, COUNT(*)::bigint AS count
FROM sim_package_review
GROUP BY result;

-- name: CountSimReviews :one
SELECT COUNT(*)::bigint
FROM sim_package_review
WHERE ($1::smallint = 0 OR result = $1);

-- name: MergeSimValidationReport :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.preview_lease_until
    FROM sim_package_review AS owned
    WHERE owned.id = sqlc.arg(review_id) AND owned.package_id = sqlc.arg(package_id) AND owned.result = 1
      AND owned.preview_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sim_package_review AS t
SET preview_report = t.preview_report || sqlc.arg(preview_report),
    updated_at = now(), preview_lease_token = '', preview_lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.preview_lease_until > clock_timestamp()
RETURNING t.id, t.package_id, t.submitter_id, t.preview_report, t.reviewer_id, t.result, t.comment, t.created_at, t.updated_at;

-- name: ReleaseSimPreviewLease :execrows
-- 基础设施异常不等同于包校验失败:释放仍由本 worker 持有的租约,交给下一轮重试。
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.preview_lease_until
    FROM sim_package_review AS owned
    WHERE owned.id = sqlc.arg(review_id) AND owned.package_id = sqlc.arg(package_id) AND owned.result = 1
      AND owned.preview_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sim_package_review AS t
SET preview_lease_token = '', preview_lease_until = NULL, updated_at = now()
FROM current_lease l
WHERE t.id = l.id AND l.preview_lease_until > clock_timestamp();

-- name: RenewSimPreviewLease :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.preview_lease_until
    FROM sim_package_review AS owned
    WHERE owned.id = sqlc.arg(review_id) AND owned.package_id = sqlc.arg(package_id)
      AND owned.result = 1 AND owned.preview_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE sim_package_review AS r
SET preview_lease_until = sqlc.arg(lease_until)::timestamptz, updated_at = now()
FROM current_lease l
WHERE r.id = l.id AND l.preview_lease_until > clock_timestamp()
  AND sqlc.arg(lease_until)::timestamptz > clock_timestamp();

-- name: ExhaustSimPreviewAttempts :many
-- worker 在最后一次预览中崩溃时没有机会写报告;租约过期后由下一轮收敛为明确的终态门禁。
UPDATE sim_package_review
SET preview_report = preview_report || sqlc.arg(preview_report),
    preview_lease_token = '', preview_lease_until = NULL, updated_at = now()
WHERE result = 1
  AND preview_attempt_count >= sqlc.arg(max_attempts)::int
  AND NOT (COALESCE(preview_report #>> '{determinism_check,status}', '') IN ('passed', 'failed')
           AND COALESCE(preview_report #>> '{worker_preview,status}', '') IN ('passed', 'failed'))
  AND (preview_lease_until IS NULL OR preview_lease_until <= sqlc.arg(stale_before)::timestamptz)
RETURNING id, package_id, submitter_id, preview_report, reviewer_id, result, comment, created_at, updated_at;

-- name: ClaimSimPackagesForPreview :many
-- 认领待隔离预览的包:审核中、且报告里两项动态校验都还没有结论。
-- determinism_check 与 worker_preview 仅由隔离预览产出，空报告不能上架。
-- FOR UPDATE SKIP LOCKED:多副本部署时各副本认领互不重复,也不互相阻塞。
WITH candidates AS (
    SELECT r.id
    FROM sim_package_review r
    JOIN sim_package p ON p.id = r.package_id
    WHERE r.result = 1
      AND p.status = 2
      AND p.compute = 2
      AND r.preview_attempt_count < sqlc.arg(max_attempts)::int
      AND NOT (COALESCE(r.preview_report #>> '{determinism_check,status}', '') IN ('passed', 'failed')
               AND COALESCE(r.preview_report #>> '{worker_preview,status}', '') IN ('passed', 'failed'))
      AND (r.preview_lease_until IS NULL OR r.preview_lease_until <= sqlc.arg(stale_before)::timestamptz)
    ORDER BY r.created_at ASC, p.id ASC
    LIMIT sqlc.arg(page_limit)::int
    FOR UPDATE OF r SKIP LOCKED
)
UPDATE sim_package_review r
SET preview_lease_token = sqlc.arg(lease_token),
    preview_lease_until = sqlc.arg(lease_until)::timestamptz,
    preview_attempt_count = r.preview_attempt_count + 1,
    updated_at = now()
FROM candidates c, sim_package p
WHERE r.id = c.id
  AND p.id = r.package_id
RETURNING p.id, p.code, p.version, p.name, p.category, p.compute, p.scale_limit, p.bundle_key, p.bundle_hash, p.entry,
          p.backend_adapter, p.backend_config, p.interaction_schema, p.code_trace, p.author_type, p.author_id, p.status,
          p.created_at, p.updated_at, r.id AS review_id, r.preview_lease_token, r.preview_lease_until,
          r.preview_attempt_count;

-- name: CompleteSimReview :one
UPDATE sim_package_review
SET result = $2,
    reviewer_id = $3,
    comment = $4,
    updated_at = now()
WHERE id = $1 AND result = 1
RETURNING id, package_id, submitter_id, preview_report, reviewer_id, result, comment, created_at, updated_at;

-- name: CreateSimSession :one
INSERT INTO sim_session (id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, shared_account_ids, seed, init_params, compute, status, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1, now(), now())
RETURNING id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, shared_account_ids, seed, init_params, compute, status, created_at, updated_at;

-- name: GetSimSession :one
SELECT id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, shared_account_ids, seed, init_params, compute, status, created_at, updated_at
FROM sim_session
WHERE tenant_id = $1 AND id = $2;

-- name: GetSimSessionWithPackage :one
SELECT s.id, s.tenant_id, s.package_id, s.source_ref, s.scope_ref, s.owner_account_id, s.shared_account_ids, s.seed, s.init_params, s.compute, s.status, s.created_at, s.updated_at,
       p.code, p.version, p.name, p.category, p.scale_limit, p.bundle_key, p.bundle_hash, p.entry, p.backend_adapter, p.backend_config,
       p.interaction_schema, p.status AS package_status
FROM sim_session s
JOIN sim_package p ON p.id = s.package_id
WHERE s.tenant_id = $1 AND s.id = $2;

-- name: CountActiveIsolatedSimSessions :one
SELECT COUNT(*)::bigint
FROM sim_session
WHERE tenant_id = $1 AND compute = 2 AND status = 1;

-- name: LockIsolatedSimSessionCreation :exec
SELECT pg_advisory_xact_lock(hashtextextended('sim.isolated-session:' || sqlc.arg(tenant_id)::bigint::text, 0));

-- name: ArchiveSimSession :one
UPDATE sim_session
SET status = 2, updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, shared_account_ids, seed, init_params, compute, status, created_at, updated_at;

-- name: UpdateSimSessionAuthorizedAccounts :one
UPDATE sim_session
SET shared_account_ids = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND source_ref = $4
RETURNING id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, shared_account_ids, seed, init_params, compute, status, created_at, updated_at;

-- name: ArchiveSimSessionsByScopeRef :many
WITH locked AS MATERIALIZED (
    SELECT candidate.id AS session_id
    FROM sim_session AS candidate
    WHERE candidate.tenant_id = $1 AND candidate.scope_ref = $2 AND candidate.source_ref = $3
    ORDER BY candidate.id
    FOR UPDATE OF candidate
)
UPDATE sim_session AS target
SET status = 2, updated_at = now()
FROM locked
WHERE target.tenant_id = $1 AND target.id = locked.session_id
RETURNING target.id, target.tenant_id, target.package_id, target.source_ref, target.scope_ref, target.owner_account_id, target.shared_account_ids, target.seed, target.init_params, target.compute, target.status, target.created_at, target.updated_at;

-- name: RevokeSimSharedAccount :many
WITH locked AS MATERIALIZED (
    SELECT candidate.id FROM sim_session AS candidate
    WHERE candidate.tenant_id = sqlc.arg(tenant_id)
      AND candidate.source_ref = ANY(sqlc.arg(source_refs)::varchar[])
      AND sqlc.arg(account_id)::bigint = ANY(candidate.shared_account_ids)
    ORDER BY candidate.id
    FOR UPDATE OF candidate
)
UPDATE sim_session AS target
SET shared_account_ids = array_remove(target.shared_account_ids, sqlc.arg(account_id)::bigint), updated_at = now()
FROM locked
WHERE target.tenant_id = sqlc.arg(tenant_id) AND target.id = locked.id
RETURNING target.id;

-- name: GetLastSimAction :one
SELECT id, tenant_id, session_id, seq, at_tick, event_type, payload, created_at
FROM sim_action_log
WHERE tenant_id = $1 AND session_id = $2
ORDER BY seq DESC
LIMIT 1;

-- name: LockSimSessionActionSequence :one
SELECT id
FROM sim_session
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: GetSimActionBySeq :one
SELECT id, tenant_id, session_id, seq, at_tick, event_type, payload, created_at
FROM sim_action_log
WHERE tenant_id = $1 AND session_id = $2 AND seq = $3;

-- name: CreateSimAction :one
INSERT INTO sim_action_log (id, tenant_id, session_id, seq, at_tick, event_type, payload, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
RETURNING id, tenant_id, session_id, seq, at_tick, event_type, payload, created_at;

-- name: ListSimActions :many
SELECT id, tenant_id, session_id, seq, at_tick, event_type, payload, created_at
FROM sim_action_log
WHERE tenant_id = $1 AND session_id = $2
ORDER BY seq ASC;

-- name: CreateSimShare :one
INSERT INTO sim_share (id, tenant_id, session_id, code, created_by, status, expire_at, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, 1, $6, now(), now())
ON CONFLICT (code) DO NOTHING
RETURNING id, tenant_id, session_id, code, created_by, status, expire_at, created_at, updated_at;

-- name: GetSimShareByCode :one
SELECT id, tenant_id, session_id, code, created_by, status, expire_at, created_at, updated_at
FROM sim_share
WHERE code = $1;
