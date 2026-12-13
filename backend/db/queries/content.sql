-- name: CreateContentItem :one
INSERT INTO content_item (id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, version_hash, body, sensitive_fields, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, decode(sqlc.arg(version_hash)::text, 'hex'), sqlc.arg(body), sqlc.arg(sensitive_fields), now(), now())
ON CONFLICT (tenant_id, code, version)  DO NOTHING
RETURNING id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at;

-- name: UpdateDraftContentItem :one
UPDATE content_item
SET title = $3,
    category_id = $4,
    difficulty = $5,
    tags = $6,
    knowledge_points = $7,
    visibility = $8,
    version_hash = decode(sqlc.arg(version_hash)::text, 'hex'),
    body = sqlc.arg(body),
    sensitive_fields = sqlc.arg(sensitive_fields),
    updated_at = now()
WHERE content_item.tenant_id = $1 AND content_item.id = $2 AND content_item.status = 1
RETURNING id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at;

-- name: GetContentItemForUpdate :one
SELECT id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at
FROM content_item
WHERE content_item.tenant_id = $1 AND content_item.id = $2
FOR UPDATE;

-- name: GetContentItemWithBodyByRef :one
SELECT i.id, i.tenant_id, i.code, i.version, i.type, i.title, i.category_id, i.difficulty, i.tags, i.knowledge_points, i.author_id, i.author_type, i.visibility, i.status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = i.tenant_id AND u.item_id = i.id) AS usage_count, encode(i.version_hash, 'hex') AS version_hash, i.created_at, i.updated_at,
       i.body, i.sensitive_fields
FROM content_item i
WHERE i.code = $1 AND i.version = $2 AND i.tenant_id = $3;

-- name: GetContentItemWithBodyByID :one
SELECT i.id, i.tenant_id, i.code, i.version, i.type, i.title, i.category_id, i.difficulty, i.tags, i.knowledge_points, i.author_id, i.author_type, i.visibility, i.status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = i.tenant_id AND u.item_id = i.id) AS usage_count, encode(i.version_hash, 'hex') AS version_hash, i.created_at, i.updated_at,
       i.body, i.sensitive_fields
FROM content_item i
WHERE i.tenant_id = $1 AND i.id = $2;

-- name: GetVisibleContentItemWithBodyByID :one
SELECT i.id, i.tenant_id, i.code, i.version, i.type, i.title, i.category_id, i.difficulty, i.tags, i.knowledge_points, i.author_id, i.author_type, i.visibility, i.status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = i.tenant_id AND u.item_id = i.id) AS usage_count, encode(i.version_hash, 'hex') AS version_hash, i.created_at, i.updated_at,
       i.body, i.sensitive_fields
FROM content_item i
WHERE i.id = $2
  AND (i.tenant_id = $1 OR (i.visibility = 3 AND i.status = 2));

-- name: ListContentItems :many
SELECT id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at
FROM content_item
WHERE (content_item.tenant_id = $1 OR ($11::boolean AND visibility = 3 AND content_item.status = 2))
  AND ($2::smallint = 0 OR type = $2)
  AND ($3::bigint = 0 OR category_id = $3)
  AND ($4::smallint = 0 OR difficulty = $4)
  AND ($5::text = '' OR tags @> ARRAY[$5]::text[])
  AND ($6::text = '' OR knowledge_points @> ARRAY[$6]::text[])
  AND ($7::text = '' OR title ILIKE '%' || $7 || '%' OR content_item.code ILIKE '%' || $7 || '%')
  AND ($8::smallint = 0 OR visibility = $8)
  AND ($9::smallint = 0 OR content_item.status = $9)
  AND ($10::bigint = 0 OR author_id = $10)
  AND (visibility <> 1 OR author_id = $12)
ORDER BY content_item.updated_at DESC, content_item.id DESC
LIMIT $13 OFFSET $14;

-- name: CountContentItems :one
SELECT COUNT(*)::bigint
FROM content_item
WHERE (tenant_id = $1 OR ($11::boolean AND visibility = 3 AND status = 2))
  AND ($2::smallint = 0 OR type = $2)
  AND ($3::bigint = 0 OR category_id = $3)
  AND ($4::smallint = 0 OR difficulty = $4)
  AND ($5::text = '' OR tags @> ARRAY[$5]::text[])
  AND ($6::text = '' OR knowledge_points @> ARRAY[$6]::text[])
  AND ($7::text = '' OR title ILIKE '%' || $7 || '%' OR code ILIKE '%' || $7 || '%')
  AND ($8::smallint = 0 OR visibility = $8)
  AND ($9::smallint = 0 OR status = $9)
  AND ($10::bigint = 0 OR author_id = $10)
  AND (visibility <> 1 OR author_id = $12);

-- name: CountSharedContentItemsByType :many
-- 共享库按题型计数:仅已发布共享内容,沿用关键词,不套用题型筛选。
SELECT type, COUNT(*)::bigint AS count
FROM content_item
WHERE visibility = 3 AND status = 2
  AND (sqlc.arg(keyword)::text = '' OR title ILIKE '%' || sqlc.arg(keyword)::text || '%' OR code ILIKE '%' || sqlc.arg(keyword)::text || '%')
GROUP BY type;

-- name: ListContentVersions :many
SELECT id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at
FROM content_item
WHERE content_item.code = $1 AND content_item.tenant_id = $2
ORDER BY content_item.created_at DESC, content_item.id DESC;

-- name: PublishContentItem :one
UPDATE content_item
SET status = 2, updated_at = now()
WHERE content_item.tenant_id = $1 AND content_item.id = $2 AND content_item.status = 1
RETURNING id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at;

-- name: DeprecateContentItem :one
UPDATE content_item
SET status = 3, updated_at = now()
WHERE content_item.tenant_id = $1 AND content_item.id = $2 AND content_item.status = 2
RETURNING id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at;

-- name: DeleteDraftContentItem :one
DELETE FROM content_item
WHERE content_item.tenant_id = $1 AND content_item.id = $2 AND content_item.status = 1 AND NOT EXISTS (SELECT 1 FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id)
RETURNING id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at;

-- name: SetContentVisibility :one
UPDATE content_item
SET visibility = $3, updated_at = now()
WHERE content_item.tenant_id = $1 AND content_item.id = $2 AND content_item.status = 2
RETURNING id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at;

-- name: LockPublishedContentItemsForUsage :many
SELECT i.id
FROM content_item i
JOIN (SELECT unnest(sqlc.arg(codes)::text[]) AS code, unnest(sqlc.arg(versions)::text[]) AS version) requested
  ON i.code = requested.code AND i.version = requested.version
WHERE i.tenant_id = sqlc.arg(tenant_id)::bigint AND i.status = 2
ORDER BY i.id
FOR SHARE OF i;

-- name: ReplaceContentUsageRefs :exec
WITH removed AS (
    DELETE FROM content_usage_ref
    WHERE tenant_id = sqlc.arg(tenant_id)::bigint
      AND source_scope = sqlc.arg(source_scope)::text
      AND source_ref = sqlc.arg(source_ref)::text
      AND NOT (item_id = ANY(sqlc.arg(item_ids)::bigint[]))
)
INSERT INTO content_usage_ref (tenant_id, source_scope, source_ref, item_id)
SELECT sqlc.arg(tenant_id)::bigint, sqlc.arg(source_scope)::text, sqlc.arg(source_ref)::text, unnest(sqlc.arg(item_ids)::bigint[])
ON CONFLICT (tenant_id, source_scope, source_ref, item_id) DO NOTHING;

-- name: LockContentUsageScope :exec
SELECT pg_advisory_xact_lock(hashtextextended(jsonb_build_array(sqlc.arg(tenant_id)::bigint, sqlc.arg(source_scope)::text, sqlc.arg(source_ref)::text)::text, 0));

-- name: CreateContentCategory :one
INSERT INTO content_category (id, tenant_id, parent_id, name, sort)
SELECT $1, $2, $3, $4, $5
WHERE $3::bigint IS NULL OR ($3 <> $1 AND EXISTS (
    SELECT 1 FROM content_category WHERE tenant_id = $2 AND id = $3
))
RETURNING id, tenant_id, parent_id, name, sort;

-- name: UpdateContentCategory :one
WITH RECURSIVE descendants AS (
    SELECT id FROM content_category WHERE tenant_id = $1 AND id = $2
    UNION
    SELECT c.id FROM content_category c
    JOIN descendants d ON c.parent_id = d.id
    WHERE c.tenant_id = $1
)
UPDATE content_category AS target
SET parent_id = $3, name = $4, sort = $5
WHERE target.tenant_id = $1 AND target.id = $2
  AND ($3::bigint IS NULL OR (
      EXISTS (SELECT 1 FROM content_category p WHERE p.tenant_id = $1 AND p.id = $3)
      AND NOT EXISTS (SELECT 1 FROM descendants WHERE id = $3)
 ))
RETURNING target.id, target.tenant_id, target.parent_id, target.name, target.sort;

-- name: DeleteContentCategory :one
DELETE FROM content_category AS c
WHERE c.tenant_id = $1 AND c.id = $2
  AND NOT EXISTS (SELECT 1 FROM content_category child WHERE child.tenant_id = c.tenant_id AND child.parent_id = c.id)
  AND NOT EXISTS (SELECT 1 FROM content_item i WHERE i.tenant_id = c.tenant_id AND i.category_id = c.id)
RETURNING c.id, c.tenant_id, c.parent_id, c.name, c.sort;

-- name: LockContentCategoryScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('content.category', $1::bigint));

-- name: GetActiveContentCategory :one
SELECT id FROM content_category WHERE tenant_id = $1 AND id = $2;

-- name: ListContentCategories :many
SELECT id, tenant_id, parent_id, name, sort
FROM content_category
WHERE tenant_id = $1
ORDER BY parent_id NULLS FIRST, sort ASC, id ASC;

-- name: CreatePaper :one
INSERT INTO paper (id, tenant_id, name, author_id, gen_mode, gen_criteria, created_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
RETURNING id, tenant_id, name, author_id, gen_mode, gen_criteria, created_at;

-- name: DeletePaperItems :exec
DELETE FROM paper_item WHERE tenant_id = $1 AND paper_id = $2;

-- name: LockPaper :one
SELECT id FROM paper
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: CreatePaperItem :one
INSERT INTO paper_item (tenant_id, paper_id, item_id, score, seq)
VALUES ($1, $2, $3, $4, $5)
RETURNING tenant_id, paper_id, item_id, score, seq;

-- name: GetPaper :one
SELECT id, tenant_id, name, author_id, gen_mode, gen_criteria, created_at
FROM paper
WHERE tenant_id = $1 AND id = $2;

-- name: ListPapers :many
SELECT id, tenant_id, name, author_id, gen_mode, gen_criteria, created_at
FROM paper
WHERE tenant_id = $1
ORDER BY created_at DESC, id DESC
LIMIT $2 OFFSET $3;

-- name: CountPapers :one
SELECT COUNT(*)::bigint FROM paper WHERE tenant_id = $1;

-- name: CountPapersByGenMode :many
SELECT gen_mode, COUNT(*)::bigint AS count
FROM paper
WHERE tenant_id = $1
GROUP BY gen_mode
ORDER BY gen_mode;

-- name: ListPaperItems :many
SELECT tenant_id, paper_id, item_id, score, seq
FROM paper_item
WHERE tenant_id = $1 AND paper_id = $2
ORDER BY seq ASC;

-- name: RandomPickContentItems :many
SELECT id, tenant_id, code, version, type, title, category_id, difficulty, tags, knowledge_points, author_id, author_type, visibility, status, (SELECT count(*)::int FROM content_usage_ref u WHERE u.tenant_id = content_item.tenant_id AND u.item_id = content_item.id) AS usage_count, encode(version_hash, 'hex') AS version_hash, created_at, updated_at
FROM content_item
WHERE content_item.tenant_id = $1  AND content_item.status = 2
  AND ($2::smallint = 0 OR type = $2)
  AND (COALESCE(cardinality($3::smallint[]), 0) = 0 OR difficulty = ANY($3::smallint[]))
  AND (COALESCE(cardinality($4::text[]), 0) = 0 OR knowledge_points && $4::text[])
  AND (visibility <> 1 OR author_id = sqlc.arg(viewer_id))
ORDER BY random()
LIMIT $5;

-- name: ResolveContentReferenceIDs :many
SELECT i.id, i.code, i.version
FROM content_item i
JOIN (SELECT unnest(sqlc.arg(codes)::text[]) AS code, unnest(sqlc.arg(versions)::text[]) AS version) requested
  ON i.code=requested.code AND i.version=requested.version
WHERE i.tenant_id=sqlc.arg(tenant_id)::bigint;

-- name: ReadContentReferenceNames :many
SELECT id, code, version
FROM content_item
WHERE tenant_id=sqlc.arg(tenant_id)::bigint AND id=ANY(sqlc.arg(item_ids)::bigint[]);
