-- name: GetSimPackageByCodeVersion :one
SELECT id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
       backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE code = $1 AND version = $2;

-- name: GetSimPackageByID :one
SELECT id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
       backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE id = $1;

-- name: GetSimPackageForUpdate :one
SELECT id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
       backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE id = $1
FOR UPDATE;

-- name: ListSimPackages :many
SELECT id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
       backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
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
ORDER BY package_id, reviewed_at DESC, id DESC;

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
SELECT id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
       backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
FROM sim_package
WHERE code = $1
ORDER BY created_at DESC, id DESC;

-- name: CreateSimPackage :one
INSERT INTO sim_package (
    id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
    backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, now(), now())
RETURNING id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
          backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at;

-- name: UpsertBuiltinSimPackage :one
-- 平台内置仿真包按 (code, version) 幂等入库。
-- 内置包不来自教师上传,而是平台随版本交付的标准库(见 docs/04-仿真可视化引擎/08-可视化SDK与交互协议.md §8),
-- 故直接落 author_type=1(浏览器执行)、status=3(已上架):它不经审核流程,
-- 审核针对的是外部提交的包;entry/backend_adapter 恒为 NULL —— 内置包由 sim-sdk registry 按 code 装配。
-- 重跑部署 seed 时按 code+version 覆盖协议字段,不新建行、不改 created_at。
INSERT INTO sim_package (
    id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
    backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULL, NULL, $11, 1, NULL, 3, now(), now())
ON CONFLICT (code, version) DO UPDATE
SET name = EXCLUDED.name,
    category = EXCLUDED.category,
    max_nodes = EXCLUDED.max_nodes,
    max_tick = EXCLUDED.max_tick,
    max_events = EXCLUDED.max_events,
    bundle_key = EXCLUDED.bundle_key,
    bundle_hash = EXCLUDED.bundle_hash,
    interaction_schema = EXCLUDED.interaction_schema,
    status = EXCLUDED.status,
    updated_at = now()
RETURNING id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
          backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at;

-- name: ArchiveRetiredBuiltinSimPackages :many
-- 下架已从标准库移除的内置包。
-- 内置包被删掉版本时不能物理删除:已有实验定义与仿真会话按 (code, version) 引用它,
-- 删了会让历史实验取不到场景。改为 status=4(已下架),既让新建选不到、也保住旧引用可解释。
UPDATE sim_package
SET status = 4, updated_at = now()
WHERE author_type = 1
  AND status <> 4
  AND (code || '@' || version) <> ALL(sqlc.arg(live_keys)::text[])
RETURNING id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
          backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at;

-- name: UpdateSimPackageDraft :one
-- 更新草稿或被退回的包。backend_adapter 与 author_type 不在可更新列中:
-- 它们由服务端按作者类型派生,更新一个包不改变它的作者,也就不该改变执行位置与运行能力。
UPDATE sim_package
SET name = $2,
    category = $3,
    max_nodes = $4,
    max_tick = $5,
    max_events = $6,
    bundle_key = $7,
    bundle_hash = $8,
    entry = $9,
    interaction_schema = $10,
    status = $11,
    updated_at = now()
WHERE id = $1 AND status IN (1, 5)
RETURNING id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
          backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at;

-- name: UpdateSimPackageStatus :one
UPDATE sim_package
SET status = $2, updated_at = now()
WHERE id = $1
RETURNING id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash, entry,
          backend_adapter, interaction_schema, author_type, author_id, status, created_at, updated_at;

-- name: CreateSimPackageReview :one
INSERT INTO sim_package_review (id, package_id, submitter_id, preview_report, reviewer_id, result, comment, submitted_at, reviewed_at)
VALUES ($1, $2, $3, $4, NULL, 1, NULL, now(), NULL)
RETURNING id, package_id, submitter_id, preview_report, reviewer_id, result, comment, submitted_at, reviewed_at;

-- name: GetSimReviewByID :one
SELECT id, package_id, submitter_id, preview_report, reviewer_id, result, comment, submitted_at, reviewed_at
FROM sim_package_review
WHERE id = $1;

-- name: GetLatestSimReviewForPackage :one
SELECT id, package_id, submitter_id, preview_report, reviewer_id, result, comment, submitted_at, reviewed_at
FROM sim_package_review
WHERE package_id = $1
ORDER BY submitted_at DESC, id DESC
LIMIT 1;

-- name: ListSimReviews :many
SELECT r.id, r.package_id, r.submitter_id, r.preview_report, r.reviewer_id, r.result, r.comment, r.submitted_at, r.reviewed_at,
       p.code, p.version, p.name, p.category, p.author_type, p.status
FROM sim_package_review r
JOIN sim_package p ON p.id = r.package_id
WHERE ($1::smallint = 0 OR r.result = $1)
ORDER BY r.submitted_at ASC, r.id ASC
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
    preview_lease_token = '', preview_lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.preview_lease_until > clock_timestamp()
RETURNING t.id, t.package_id, t.submitter_id, t.preview_report, t.reviewer_id, t.result, t.comment, t.submitted_at, t.reviewed_at;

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
SET preview_lease_token = '', preview_lease_until = NULL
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
SET preview_lease_until = sqlc.arg(lease_until)::timestamptz
FROM current_lease l
WHERE r.id = l.id AND l.preview_lease_until > clock_timestamp()
  AND sqlc.arg(lease_until)::timestamptz > clock_timestamp();

-- name: ExhaustSimPreviewAttempts :execrows
WITH candidates AS (
    SELECT r.id FROM sim_package_review r
    WHERE r.result = 1
      AND r.preview_attempt_count >= sqlc.arg(max_attempts)::int
      AND NOT (COALESCE(r.preview_report #>> '{determinism_check,status}', '') IN ('passed', 'failed')
               AND COALESCE(r.preview_report #>> '{worker_preview,status}', '') IN ('passed', 'failed'))
      AND (r.preview_lease_until IS NULL OR r.preview_lease_until <= sqlc.arg(stale_before)::timestamptz)
    ORDER BY r.submitted_at ASC, r.id ASC
    LIMIT sqlc.arg(page_limit)::int
    FOR UPDATE OF r SKIP LOCKED
)
UPDATE sim_package_review r
SET preview_report = r.preview_report || sqlc.arg(preview_report),
    preview_lease_token = '', preview_lease_until = NULL
FROM candidates c
WHERE r.id = c.id;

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
      AND p.author_type IN (2, 3)
      AND r.preview_attempt_count < sqlc.arg(max_attempts)::int
      AND NOT (COALESCE(r.preview_report #>> '{determinism_check,status}', '') IN ('passed', 'failed')
               AND COALESCE(r.preview_report #>> '{worker_preview,status}', '') IN ('passed', 'failed'))
      AND (r.preview_lease_until IS NULL OR r.preview_lease_until <= sqlc.arg(stale_before)::timestamptz)
    ORDER BY r.submitted_at ASC, p.id ASC
    LIMIT sqlc.arg(page_limit)::int
    FOR UPDATE OF r SKIP LOCKED
)
UPDATE sim_package_review r
SET preview_lease_token = sqlc.arg(lease_token),
    preview_lease_until = sqlc.arg(lease_until)::timestamptz,
    preview_attempt_count = r.preview_attempt_count + 1
FROM candidates c, sim_package p
WHERE r.id = c.id
  AND p.id = r.package_id
RETURNING p.id, p.code, p.version, p.name, p.category, p.max_nodes, p.max_tick, p.max_events, p.bundle_key, p.bundle_hash, p.entry,
          p.backend_adapter, p.interaction_schema, p.author_type, p.author_id, p.status,
          p.created_at, p.updated_at, r.id AS review_id, r.preview_lease_token, r.preview_lease_until,
          r.preview_attempt_count;

-- name: CompleteSimReview :one
UPDATE sim_package_review
SET result = $2,
    reviewer_id = $3,
    comment = $4,
    reviewed_at = clock_timestamp(),
    preview_lease_token = '', preview_lease_until = NULL
WHERE id = $1 AND result = 1
RETURNING id, package_id, submitter_id, preview_report, reviewer_id, result, comment, submitted_at, reviewed_at;

-- name: CreateSimSession :one
WITH inserted AS (
    INSERT INTO sim_session (id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, seed, init_params, status)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1)
    RETURNING id, tenant_id, package_id, source_ref, scope_ref, owner_account_id, seed, init_params, status
)
SELECT s.id, s.tenant_id, s.package_id, s.source_ref, s.scope_ref, s.owner_account_id, s.seed, s.init_params, s.status, p.author_type
FROM inserted s JOIN sim_package p ON p.id = s.package_id;

-- name: InsertSimSessionAccessGrants :exec
INSERT INTO sim_session_access_grant (tenant_id, session_id, account_id)
SELECT sqlc.arg(tenant_id)::bigint, sqlc.arg(session_id)::bigint, unnest(sqlc.arg(account_ids)::bigint[]);

-- name: ReplaceSimSessionAccessGrants :exec
WITH removed AS (
    DELETE FROM sim_session_access_grant
    WHERE tenant_id = sqlc.arg(tenant_id)::bigint
      AND session_id = sqlc.arg(session_id)::bigint
      AND NOT (account_id = ANY(COALESCE(sqlc.arg(account_ids)::bigint[], '{}'::bigint[])))
)
INSERT INTO sim_session_access_grant (tenant_id, session_id, account_id)
SELECT sqlc.arg(tenant_id)::bigint, sqlc.arg(session_id)::bigint, unnest(COALESCE(sqlc.arg(account_ids)::bigint[], '{}'::bigint[]))
ON CONFLICT (tenant_id, session_id, account_id) DO NOTHING;

-- name: ListSimSessionAccessGrants :many
SELECT account_id
FROM sim_session_access_grant
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND session_id = sqlc.arg(session_id)::bigint
ORDER BY account_id;

-- name: ListSimSessionAccessGrantsForSessions :many
SELECT grant_row.tenant_id, grant_row.session_id, grant_row.account_id
FROM sim_session_access_grant AS grant_row
WHERE grant_row.session_id = ANY(sqlc.arg(session_ids)::bigint[])
ORDER BY grant_row.tenant_id, grant_row.session_id, grant_row.account_id;

-- name: GetSimSession :one
SELECT s.id, s.tenant_id, s.package_id, s.source_ref, s.scope_ref, s.owner_account_id, s.seed, s.init_params, s.status,
       p.author_type
FROM sim_session s JOIN sim_package p ON p.id = s.package_id
WHERE s.tenant_id = $1 AND s.id = $2;

-- name: GetSimSessionWithPackage :one
SELECT s.id, s.tenant_id, s.package_id, s.source_ref, s.scope_ref, s.owner_account_id, s.seed, s.init_params, s.status, p.author_type,
       p.code, p.version, p.name, p.category, p.max_nodes, p.max_tick, p.max_events, p.bundle_key, p.bundle_hash, p.entry, p.backend_adapter,
       p.interaction_schema, p.status AS package_status
FROM sim_session s
JOIN sim_package p ON p.id = s.package_id
WHERE s.tenant_id = $1 AND s.id = $2;

-- name: CountActiveIsolatedSimSessions :one
SELECT COUNT(*)::bigint
FROM sim_session s JOIN sim_package p ON p.id = s.package_id
WHERE s.tenant_id = $1 AND s.status = 1 AND p.author_type IN (2, 3);

-- name: LockIsolatedSimSessionCreation :exec
SELECT pg_advisory_xact_lock(hashtextextended('sim.isolated-session:' || sqlc.arg(tenant_id)::bigint::text, 0));

-- name: ArchiveSimSession :one
UPDATE sim_session s
SET status = 2
FROM sim_package p
WHERE s.tenant_id = $1 AND s.id = $2 AND p.id = s.package_id
RETURNING s.id, s.tenant_id, s.package_id, s.source_ref, s.scope_ref, s.owner_account_id, s.seed, s.init_params, s.status, p.author_type;

-- name: ArchiveSimSessionsByScopeRef :many
WITH archive_candidates AS MATERIALIZED (
    SELECT candidate.id AS session_id
    FROM sim_session AS candidate
    WHERE candidate.tenant_id = $1 AND candidate.scope_ref = $2 AND candidate.source_ref = $3
    ORDER BY candidate.id
    FOR UPDATE OF candidate
)
UPDATE sim_session s
SET status = 2
FROM archive_candidates, sim_package p
WHERE s.tenant_id = $1 AND s.id = archive_candidates.session_id AND p.id = s.package_id
RETURNING s.id, s.tenant_id, s.package_id, s.source_ref, s.scope_ref, s.owner_account_id, s.seed, s.init_params, s.status, p.author_type;

-- name: RevokeSimSharedAccount :many
WITH locked AS MATERIALIZED (
    SELECT candidate.id FROM sim_session AS candidate
    JOIN sim_session_access_grant AS access
      ON access.tenant_id = candidate.tenant_id AND access.session_id = candidate.id
    WHERE candidate.tenant_id = sqlc.arg(tenant_id)
      AND candidate.source_ref = ANY(sqlc.arg(source_refs)::varchar[])
      AND access.account_id = sqlc.arg(account_id)::bigint
    ORDER BY candidate.id
    FOR UPDATE OF candidate
), revoked AS (
    DELETE FROM sim_session_access_grant AS access
    USING locked
    WHERE access.tenant_id = sqlc.arg(tenant_id)::bigint
      AND access.session_id = locked.id
      AND access.account_id = sqlc.arg(account_id)::bigint
    RETURNING access.tenant_id, access.session_id
)
SELECT session_id
FROM revoked
ORDER BY session_id;

-- name: GetLastSimAction :one
SELECT tenant_id, session_id, seq, at_tick, event_type, payload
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
SELECT tenant_id, session_id, seq, at_tick, event_type, payload
FROM sim_action_log
WHERE tenant_id = $1 AND session_id = $2 AND seq = $3;

-- name: CreateSimAction :one
INSERT INTO sim_action_log (tenant_id, session_id, seq, at_tick, event_type, payload)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING tenant_id, session_id, seq, at_tick, event_type, payload;

-- name: ListSimActions :many
SELECT tenant_id, session_id, seq, at_tick, event_type, payload
FROM sim_action_log
WHERE tenant_id = $1 AND session_id = $2
ORDER BY seq ASC;

-- name: CreateSimShare :one
INSERT INTO sim_share (tenant_id, session_id, code, expire_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (code) DO NOTHING
RETURNING tenant_id, session_id, code, expire_at;

-- name: GetSimShareByCode :one
SELECT tenant_id, session_id, code, expire_at
FROM sim_share
WHERE code = $1;
