-- experiment.sql 定义 M7 实验模块的 sqlc 查询,仅访问实验模块自有表。
-- name: CreateExperiment :one
INSERT INTO experiment (id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 1, now(), now())
RETURNING id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at;

-- name: GetExperiment :one
SELECT id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at
FROM experiment
WHERE tenant_id = $1 AND id = $2;

-- name: ListCourseExperimentsForClone :many
SELECT id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND (course_id = sqlc.arg(course_id)::bigint
       OR (course_id IS NULL AND author_id = sqlc.arg(source_teacher_id)::bigint AND id = ANY(sqlc.arg(lesson_experiment_ids)::bigint[])))
ORDER BY id
FOR SHARE;

-- name: ListExperiments :many
SELECT id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint

  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name || ' ' || description), lower(sqlc.arg(keyword)::text)) > 0)
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountExperiments :one
SELECT COUNT(*)::bigint
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint

  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name || ' ' || description), lower(sqlc.arg(keyword)::text)) > 0);

-- name: CountExperimentsByStatus :many
-- 教师实验列表的状态分段计数:套用课程与关键词筛选,不套用状态筛选。
SELECT status, COUNT(*)::bigint AS count
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint

  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name || ' ' || description), lower(sqlc.arg(keyword)::text)) > 0)
GROUP BY status;

-- name: CountPublishedExperimentsByShape :many
SELECT collab_mode, require_report, COUNT(*)::bigint AS count
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint

  AND status = sqlc.arg(published_status)::smallint
  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
GROUP BY collab_mode, require_report
ORDER BY collab_mode, require_report;

-- name: UpdateExperiment :one
UPDATE experiment
SET course_id = $3,
    template_item_id = $4,
    name = $5,
    description = $6,
    components = $7,
    collab_mode = $8,
    group_config = $9,
    require_report = $10,
    wizard_step = $11,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = $1 AND id = $2 AND status = 1
RETURNING id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at;

-- name: UnpublishExperiment :one
UPDATE experiment
SET status = 3, updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = $1 AND id = $2 AND status = 2
RETURNING id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at;

-- name: PublishExperimentIfUnchanged :one
UPDATE experiment
SET status = 2, updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND status IN (1, 3)
  AND updated_at = sqlc.arg(expected_updated_at)::timestamptz
RETURNING id, tenant_id, course_id, author_id, template_item_id, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at;

-- name: CreateExperimentGroup :one
INSERT INTO experiment_group (id, tenant_id, experiment_id, name)
VALUES ($1, $2, $3, $4)
RETURNING id, tenant_id, experiment_id, name;

-- name: GetExperimentGroup :one
SELECT id, tenant_id, experiment_id, name
FROM experiment_group
WHERE tenant_id = $1 AND id = $2;

-- name: GetExperimentGroupForUpdate :one
SELECT id, tenant_id, experiment_id, name
FROM experiment_group
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListExperimentGroups :many
-- 按实验列出全部分组,供教师编组视角一次取齐(小组编号只在创建响应出现过一次,无列表则无法再定位)。
SELECT id, tenant_id, experiment_id, name
FROM experiment_group
WHERE tenant_id = $1 AND experiment_id = $2
ORDER BY id ASC;

-- name: ListGroupMembersByExperiment :many
-- 按实验一次取回全部分组成员,避免教师编组页逐组调用形成 N+1。
SELECT gm.tenant_id, gm.group_id, gm.student_id, gm.role
FROM group_member gm
JOIN experiment_group eg ON eg.tenant_id = gm.tenant_id AND eg.id = gm.group_id
WHERE gm.tenant_id = $1 AND eg.experiment_id = $2
ORDER BY gm.group_id ASC, gm.student_id ASC;

-- name: ListGroupMembers :many
SELECT tenant_id, group_id, student_id, role
FROM group_member
WHERE tenant_id = $1 AND group_id = $2
ORDER BY student_id ASC;

-- name: GetGroupMember :one
SELECT tenant_id, group_id, student_id, role
FROM group_member
WHERE tenant_id = $1 AND group_id = $2 AND student_id = $3;

-- name: ListStudentGroupsForExperiments :many
-- 按学生视角批量解析其在给定实验集合中所属的小组,供学生实验列表/详情一次性填充 my_group_id。
SELECT eg.experiment_id, gm.group_id
FROM group_member gm
JOIN experiment_group eg ON eg.tenant_id = gm.tenant_id AND eg.id = gm.group_id
WHERE gm.tenant_id = $1 AND gm.student_id = $2 AND eg.experiment_id = ANY(sqlc.arg(experiment_ids)::bigint[]);

-- name: ListStudentLatestInstancesForExperiments :many
-- 学生实验卡片的本人进度:当前页每个实验里本人最近一次实验(个人实验看本人,小组实验看本人所在小组),
-- 读取最近实例身份、结算状态与通过数；得分按这些实例 ID 单独批量汇总，未开始的实验不返回。
SELECT DISTINCT ON (i.experiment_id)
       i.experiment_id,
       i.id AS instance_id,
       i.status, i.finished_at,
       (SELECT COUNT(*) FROM checkpoint_result r
         WHERE r.tenant_id = i.tenant_id AND r.instance_id = i.id AND r.passed)::bigint AS passed_checkpoints
FROM experiment_instance i
WHERE i.tenant_id = sqlc.arg(tenant_id)::bigint
  AND i.experiment_id = ANY(sqlc.arg(experiment_ids)::bigint[])
  AND (
    (i.group_id IS NULL AND i.owner_account_id = sqlc.arg(student_id)::bigint)
    OR i.group_id IN (
      SELECT gm.group_id FROM group_member gm
      WHERE gm.tenant_id = i.tenant_id AND gm.student_id = sqlc.arg(student_id)::bigint
   )
 )
ORDER BY i.experiment_id, i.started_at DESC, i.id DESC;

-- name: UpsertGroupMember :one
INSERT INTO group_member (tenant_id, group_id, student_id, role)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, group_id, student_id) DO UPDATE SET role = EXCLUDED.role
RETURNING tenant_id, group_id, student_id, role;

-- name: DeleteGroupMember :exec
DELETE FROM group_member
WHERE tenant_id = $1 AND group_id = $2 AND student_id = $3;

-- name: GetActiveGroupInstance :one
SELECT id
FROM experiment_instance
WHERE tenant_id = $1 AND experiment_id = $2 AND group_id = $3 AND status IN (1, 2, 3, 7)
ORDER BY started_at DESC, id DESC
LIMIT 1
FOR UPDATE;

-- name: ListGroupInstanceSources :many
SELECT id, started_at FROM experiment_instance
WHERE tenant_id = $1 AND group_id = $2;

-- name: GetEntryInstance :one
SELECT id
FROM experiment_instance
WHERE tenant_id = $1 AND experiment_id = $2 AND (
    (sqlc.narg(group_id)::bigint IS NULL AND group_id IS NULL AND owner_account_id = $3)
    OR group_id = sqlc.narg(group_id)::bigint
)
ORDER BY (status IN (1, 2, 3, 7, 8)) DESC, started_at DESC, id DESC
LIMIT 1
FOR UPDATE;

-- name: LockInstanceCreation :exec
SELECT pg_advisory_xact_lock(sqlc.arg(lock_key)::bigint);

-- name: CreateExperimentInstance :one
INSERT INTO experiment_instance (id, tenant_id, experiment_id, owner_account_id, group_id, generation_id, sandbox_refs, sim_session_refs, status, started_at, finished_at, last_active_at)
VALUES ($1, $2, $3, $4, $5, $6, '[]'::jsonb, '[]'::jsonb, 1, sqlc.arg(started_at)::timestamptz, NULL, sqlc.arg(started_at)::timestamptz)
RETURNING experiment_instance.id, experiment_instance.tenant_id, experiment_instance.experiment_id, experiment_instance.owner_account_id, experiment_instance.group_id, experiment_instance.generation_id, experiment_instance.sandbox_refs, experiment_instance.sim_session_refs, experiment_instance.status, experiment_instance.started_at, experiment_instance.finished_at, experiment_instance.last_active_at;

-- name: GetExperimentInstance :one
SELECT experiment_instance.id, experiment_instance.tenant_id, experiment_instance.experiment_id, experiment_instance.owner_account_id, experiment_instance.group_id, experiment_instance.generation_id, experiment_instance.sandbox_refs, experiment_instance.sim_session_refs, experiment_instance.status, experiment_instance.started_at, experiment_instance.finished_at, experiment_instance.last_active_at
FROM experiment_instance
WHERE experiment_instance.tenant_id = $1 AND experiment_instance.id = $2;

-- name: GetExperimentInstanceForUpdate :one
SELECT id
FROM experiment_instance
WHERE experiment_instance.tenant_id = $1 AND experiment_instance.id = $2
FOR UPDATE;

-- name: UpdateInstanceResources :one
UPDATE experiment_instance
SET generation_id = $3,
    sandbox_refs = $4,
    sim_session_refs = $5,
    status = $6,
    last_active_at = now()
WHERE experiment_instance.tenant_id = $1 AND experiment_instance.id = $2
RETURNING experiment_instance.id, experiment_instance.tenant_id, experiment_instance.experiment_id, experiment_instance.owner_account_id, experiment_instance.group_id, experiment_instance.generation_id, experiment_instance.sandbox_refs, experiment_instance.sim_session_refs, experiment_instance.status, experiment_instance.started_at, experiment_instance.finished_at, experiment_instance.last_active_at;

-- name: SetInstanceStatus :one
UPDATE experiment_instance
SET status = $3,
    last_active_at = now()
WHERE experiment_instance.tenant_id = $1 AND experiment_instance.id = $2
RETURNING experiment_instance.id, experiment_instance.tenant_id, experiment_instance.experiment_id, experiment_instance.owner_account_id, experiment_instance.group_id, experiment_instance.generation_id, experiment_instance.sandbox_refs, experiment_instance.sim_session_refs, experiment_instance.status, experiment_instance.started_at, experiment_instance.finished_at, experiment_instance.last_active_at;

-- name: FinishExperimentInstance :one
UPDATE experiment_instance
SET status = 4,
    finished_at = now(),
    last_active_at = now()
WHERE experiment_instance.tenant_id = $1 AND experiment_instance.id = $2
RETURNING experiment_instance.id, experiment_instance.tenant_id, experiment_instance.experiment_id, experiment_instance.owner_account_id, experiment_instance.group_id, experiment_instance.generation_id, experiment_instance.sandbox_refs, experiment_instance.sim_session_refs, experiment_instance.status, experiment_instance.started_at, experiment_instance.finished_at, experiment_instance.last_active_at;

-- name: TouchExperimentInstance :one
UPDATE experiment_instance
SET last_active_at = CASE WHEN status IN (2, 3) THEN clock_timestamp() ELSE last_active_at END
WHERE experiment_instance.tenant_id = $1 AND experiment_instance.id = $2
RETURNING experiment_instance.id, experiment_instance.tenant_id, experiment_instance.experiment_id, experiment_instance.owner_account_id, experiment_instance.group_id, experiment_instance.generation_id, experiment_instance.sandbox_refs, experiment_instance.sim_session_refs, experiment_instance.status, experiment_instance.started_at, experiment_instance.finished_at, experiment_instance.last_active_at;

-- name: ExpireUnboundInstanceCreationsAcrossTenants :many
UPDATE experiment_instance
SET status = 6, last_active_at = now()
WHERE id IN (
    SELECT id FROM experiment_instance
    WHERE status = 1
      AND sandbox_refs = '[]'::jsonb AND sim_session_refs = '[]'::jsonb
      AND started_at < now() - sqlc.arg(create_timeout_seconds)::bigint * interval '1 second'
    ORDER BY started_at ASC, id ASC
    LIMIT sqlc.arg(batch_limit)
    FOR UPDATE SKIP LOCKED
)
RETURNING id, tenant_id;

-- name: ClaimRecyclableInstancesAcrossTenants :many
UPDATE experiment_instance
SET last_active_at = clock_timestamp()
WHERE id IN (
    SELECT id FROM experiment_instance
    WHERE status IN (2, 3, 4, 6, 8)
      AND (
          (status = 3 AND last_active_at < now() - ($1::text || ' seconds')::interval)
          OR (status <> 3 AND last_active_at < now() - ($2::text || ' seconds')::interval)
     )
    ORDER BY last_active_at ASC, id ASC
    LIMIT $3
    FOR UPDATE SKIP LOCKED
)
RETURNING id, tenant_id, generation_id, status, last_active_at;

-- name: ListLiveInstancesByCourse :many
-- 完成态和错误态可能仍在等待资源清理；仅排除已回收实例。
SELECT i.id, i.tenant_id, i.generation_id, i.status, i.last_active_at
FROM experiment_instance i
JOIN experiment e ON e.tenant_id = i.tenant_id AND e.id = i.experiment_id
WHERE i.tenant_id = $1 AND e.course_id = $2 AND i.status <> 5
ORDER BY i.id;

-- name: CountTeacherInstancesByStatus :many
-- 教学监控的实验环境分段计数:范围同 ListTeacherInstances(教师看本人实验,校管 teacher_id=0 看全校),不套用状态筛选。
SELECT i.status, COUNT(*)::bigint AS count
FROM experiment_instance i
JOIN experiment e ON e.tenant_id = i.tenant_id AND e.id = i.experiment_id
WHERE i.tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(teacher_id)::bigint = 0 OR e.author_id = sqlc.arg(teacher_id)::bigint)
  AND i.status IN (1, 2, 3, 6, 7, 8)
GROUP BY i.status;

-- name: ListTeacherInstances :many
-- 教师只看本人实验实例,学校管理员由服务层传 teacher_id=0 查看本租户全部活跃实例。
SELECT i.id, i.tenant_id, i.experiment_id, i.owner_account_id, i.group_id, i.generation_id,
       i.sandbox_refs, i.sim_session_refs, i.status,
       i.started_at, i.finished_at, i.last_active_at
FROM experiment_instance i
JOIN experiment e ON e.tenant_id = i.tenant_id AND e.id = i.experiment_id
WHERE i.tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(teacher_id)::bigint = 0 OR e.author_id = sqlc.arg(teacher_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR i.status = sqlc.arg(status)::smallint)
  AND i.status IN (1, 2, 3, 6, 7, 8)
ORDER BY i.last_active_at DESC, i.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountTeacherInstances :one
SELECT COUNT(*)::bigint
FROM experiment_instance i
JOIN experiment e ON e.tenant_id = i.tenant_id AND e.id = i.experiment_id
WHERE i.tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(teacher_id)::bigint = 0 OR e.author_id = sqlc.arg(teacher_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR i.status = sqlc.arg(status)::smallint)
  AND i.status IN (1, 2, 3, 6, 7, 8);

-- name: UpsertCheckpointResult :one
INSERT INTO checkpoint_result (submission_id, tenant_id, instance_id, checkpoint_id, judge_task_id, passed, score, detail_ref, binding_output, judged_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::text::numeric, $8, $9, now())
ON CONFLICT (tenant_id, instance_id, checkpoint_id) DO UPDATE
SET submission_id = EXCLUDED.submission_id,
    judge_task_id = EXCLUDED.judge_task_id,
    passed = EXCLUDED.passed,
    score = EXCLUDED.score,
    detail_ref = EXCLUDED.detail_ref,
    binding_output = EXCLUDED.binding_output,
    judged_at = now()
WHERE checkpoint_result.submission_id <= EXCLUDED.submission_id
RETURNING submission_id, tenant_id, instance_id, checkpoint_id, judge_task_id, passed, score::float8 AS score, detail_ref, binding_output, judged_at;

-- name: ListCheckpointResults :many
SELECT submission_id, tenant_id, instance_id, checkpoint_id, judge_task_id, passed, score::float8 AS score, detail_ref, binding_output, judged_at
FROM checkpoint_result
WHERE tenant_id = $1 AND instance_id = $2
ORDER BY checkpoint_id ASC;

-- name: UpsertExperimentReport :one
INSERT INTO experiment_report (tenant_id, instance_id, student_id, content_ref, manual_score, comment, submitted_at)
VALUES ($1, $2, $3, $4, NULL, NULL, clock_timestamp())
ON CONFLICT (tenant_id, instance_id, student_id) DO UPDATE
SET content_ref = EXCLUDED.content_ref,
    manual_score = NULL,
    comment = NULL,
    submitted_at = GREATEST(clock_timestamp(), experiment_report.submitted_at + INTERVAL '1 microsecond')
RETURNING tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, (CASE WHEN manual_score IS NULL THEN 1 ELSE 2 END)::smallint AS status, submitted_at;

-- name: GradeExperimentReport :one
UPDATE experiment_report
SET manual_score = $4::text::numeric,
    comment = $5
WHERE tenant_id = $1 AND instance_id = $2 AND student_id = $3
RETURNING tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, (CASE WHEN manual_score IS NULL THEN 1 ELSE 2 END)::smallint AS status, submitted_at;

-- name: GetExperimentReportByInstanceStudent :one
SELECT tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, (CASE WHEN manual_score IS NULL THEN 1 ELSE 2 END)::smallint AS status, submitted_at
FROM experiment_report
WHERE tenant_id = $1 AND instance_id = $2 AND student_id = $3;

-- name: ListExperimentReports :many
-- status 传 0 不按状态过滤;传具体状态供批改台按「待批改/已批改」取数与计数。
SELECT r.tenant_id, r.instance_id, r.student_id, r.content_ref, COALESCE(r.manual_score::float8, 0)::float8 AS manual_score, r.comment, (CASE WHEN r.manual_score IS NULL THEN 1 ELSE 2 END)::smallint AS status, r.submitted_at
FROM experiment_report r
JOIN experiment_instance i ON i.tenant_id = r.tenant_id AND i.id = r.instance_id
WHERE r.tenant_id = $1 AND i.experiment_id = $2
  AND (sqlc.arg(status)::smallint = 0
       OR (sqlc.arg(status)::smallint = 1 AND r.manual_score IS NULL)
       OR (sqlc.arg(status)::smallint = 2 AND r.manual_score IS NOT NULL))
ORDER BY r.submitted_at DESC, r.instance_id DESC, r.student_id DESC
LIMIT $3 OFFSET $4;

-- name: CountExperimentReportsByStatus :many
-- 实验报告批改台的状态分段计数(待批改 / 已批改),不套用状态筛选。
SELECT (CASE WHEN r.manual_score IS NULL THEN 1 ELSE 2 END)::smallint AS status, COUNT(*)::bigint AS count
FROM experiment_report r
JOIN experiment_instance i ON i.tenant_id = r.tenant_id AND i.id = r.instance_id
WHERE r.tenant_id = sqlc.arg(tenant_id)::bigint AND i.experiment_id = sqlc.arg(experiment_id)::bigint
GROUP BY (CASE WHEN r.manual_score IS NULL THEN 1 ELSE 2 END)::smallint;

-- name: CountExperimentReports :one
SELECT COUNT(*)::bigint
FROM experiment_report r
JOIN experiment_instance i ON i.tenant_id = r.tenant_id AND i.id = r.instance_id
WHERE r.tenant_id = $1 AND i.experiment_id = $2
  AND (sqlc.arg(status)::smallint = 0
       OR (sqlc.arg(status)::smallint = 1 AND r.manual_score IS NULL)
       OR (sqlc.arg(status)::smallint = 2 AND r.manual_score IS NOT NULL));

-- name: SumInstanceScores :one
SELECT COALESCE((SELECT s.score FROM experiment_instance_score s WHERE s.tenant_id = $1 AND s.instance_id = $2), 0)::float8 AS score;

-- name: ListInstanceScores :many
SELECT s.instance_id, s.score::float8 AS score
FROM experiment_instance_score s
WHERE s.tenant_id = $1 AND s.instance_id = ANY(sqlc.arg(instance_ids)::bigint[]);

-- name: HasPendingInstanceReports :one
SELECT EXISTS(SELECT 1 FROM experiment_report WHERE tenant_id = $1 AND instance_id = $2 AND manual_score IS NULL)::boolean;

-- name: ExperimentStats :one
SELECT
    COUNT(*)::bigint AS experiment_count,
    COALESCE((SELECT COUNT(*)::bigint FROM experiment_instance i JOIN experiment e ON e.tenant_id = i.tenant_id AND e.id = i.experiment_id WHERE i.tenant_id = $1 AND ($2::bigint = 0 OR e.course_id = $2) AND i.status IN (1, 2, 3, 7)), 0)::bigint AS active_instance_count
FROM experiment e
WHERE e.tenant_id = $1  AND ($2::bigint = 0 OR e.course_id = $2);

-- name: CreateExperimentEventOutbox :one
-- 实例行锁内生成得分修订，绑定使用定义的单调修订；载荷与修订同次提交。
WITH next_revision AS (
    SELECT CASE WHEN sqlc.arg(subject)::smallint = 1
        THEN COALESCE(MAX(event_revision), 0) + 1 ELSE sqlc.arg(event_revision)::bigint END AS revision
    FROM experiment_event_outbox
    WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND aggregate_id = sqlc.arg(aggregate_id)::bigint AND subject = sqlc.arg(subject)::smallint
)
INSERT INTO experiment_event_outbox (id, tenant_id, experiment_id, aggregate_id, event_revision, subject, payload)
SELECT sqlc.arg(id)::bigint, sqlc.arg(tenant_id)::bigint, sqlc.arg(experiment_id)::bigint, sqlc.arg(aggregate_id)::bigint, n.revision,
    sqlc.arg(subject)::smallint,
    CASE WHEN sqlc.arg(subject)::smallint = 1
        THEN jsonb_set(sqlc.arg(payload)::jsonb, '{score_revision}', to_jsonb(n.revision)) ELSE sqlc.arg(payload)::jsonb END
FROM next_revision n
ON CONFLICT (tenant_id, subject, aggregate_id, event_revision) DO UPDATE SET payload = experiment_event_outbox.payload
RETURNING *;

-- name: ClaimPendingExperimentEventOutbox :many
WITH exhausted AS (
    UPDATE experiment_event_outbox AS expired
    SET status = 4, last_error = 'event lease expired after retry limit', lease_token = '', lease_until = NULL
    WHERE expired.status = 2 AND expired.lease_until <= @stale_before::timestamptz AND expired.retry_count >= @max_attempts
    RETURNING expired.id
), candidates AS (
    SELECT o.id FROM experiment_event_outbox o
    WHERE (o.status IN (1, 4) OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz)) AND o.retry_count < @max_attempts
    ORDER BY o.id ASC LIMIT @page_limit FOR UPDATE SKIP LOCKED
)
UPDATE experiment_event_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, lease_token = @lease_token, lease_until = @lease_until::timestamptz
FROM candidates WHERE outbox.id = candidates.id RETURNING outbox.*;

-- name: MarkExperimentEventOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM experiment_event_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $3
    FOR UPDATE OF owned
)
UPDATE experiment_event_outbox AS t SET status = 3, last_error = NULL, lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp() RETURNING t.*;

-- name: MarkExperimentEventOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM experiment_event_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $4
    FOR UPDATE OF owned
)
UPDATE experiment_event_outbox AS t SET status = 4, last_error = $3, lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp() RETURNING t.*;
