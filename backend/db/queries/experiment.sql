-- experiment.sql 定义 M7 实验模块的 sqlc 查询,仅访问实验模块自有表。
-- name: CreateExperiment :one
INSERT INTO experiment (id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 1, now(), now(), NULL)
RETURNING id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at;

-- name: GetExperiment :one
SELECT id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at
FROM experiment
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL;

-- name: ListCourseExperimentsForClone :many
SELECT id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND deleted_at IS NULL
  AND (course_id = sqlc.arg(course_id)::bigint
       OR (course_id IS NULL AND author_id = sqlc.arg(source_teacher_id)::bigint AND id = ANY(sqlc.arg(lesson_experiment_ids)::bigint[])))
ORDER BY id
FOR SHARE;

-- name: ListExperiments :many
SELECT id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND deleted_at IS NULL
  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name || ' ' || description), lower(sqlc.arg(keyword)::text)) > 0)
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountExperiments :one
SELECT COUNT(*)::bigint
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND deleted_at IS NULL
  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name || ' ' || description), lower(sqlc.arg(keyword)::text)) > 0);

-- name: CountExperimentsByStatus :many
-- 教师实验列表的状态分段计数:套用课程与关键词筛选,不套用状态筛选。
SELECT status, COUNT(*)::bigint AS count
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND deleted_at IS NULL
  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name || ' ' || description), lower(sqlc.arg(keyword)::text)) > 0)
GROUP BY status;

-- name: CountPublishedExperimentsByShape :many
SELECT collab_mode, require_report, COUNT(*)::bigint AS count
FROM experiment
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND deleted_at IS NULL
  AND status = sqlc.arg(published_status)::smallint
  AND (sqlc.arg(course_id)::bigint = 0 OR course_id = sqlc.arg(course_id)::bigint)
GROUP BY collab_mode, require_report
ORDER BY collab_mode, require_report;

-- name: UpdateExperiment :one
UPDATE experiment
SET course_id = $3,
    template_ref = $4,
    template_version = $5,
    name = $6,
    description = $7,
    components = $8,
    collab_mode = $9,
    group_config = $10,
    require_report = $11,
    wizard_step = $12,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = $1 AND id = $2 AND status = 1 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at;

-- name: UnpublishExperiment :one
UPDATE experiment
SET status = 3, updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = $1 AND id = $2 AND status = 2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at;

-- name: PublishExperimentIfUnchanged :one
UPDATE experiment
SET status = 2, updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND status IN (1, 3) AND deleted_at IS NULL
  AND updated_at = sqlc.arg(expected_updated_at)::timestamptz
RETURNING id, tenant_id, course_id, author_id, template_ref, template_version, name, description, components, collab_mode, group_config, require_report, wizard_step, status, created_at, updated_at, deleted_at;

-- name: CreateExperimentGroup :one
INSERT INTO experiment_group (id, tenant_id, experiment_id, name, created_at)
VALUES ($1, $2, $3, $4, now())
RETURNING id, tenant_id, experiment_id, name, created_at;

-- name: GetExperimentGroup :one
SELECT id, tenant_id, experiment_id, name, created_at
FROM experiment_group
WHERE tenant_id = $1 AND id = $2;

-- name: GetExperimentGroupForUpdate :one
SELECT id, tenant_id, experiment_id, name, created_at
FROM experiment_group
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListExperimentGroups :many
-- 按实验列出全部分组,供教师编组视角一次取齐(小组编号只在创建响应出现过一次,无列表则无法再定位)。
SELECT id, tenant_id, experiment_id, name, created_at
FROM experiment_group
WHERE tenant_id = $1 AND experiment_id = $2
ORDER BY id ASC;

-- name: ListGroupMembersByExperiment :many
-- 按实验一次取回全部分组成员,避免教师编组页逐组调用形成 N+1。
SELECT gm.id, gm.tenant_id, gm.group_id, gm.student_id, gm.role, gm.created_at
FROM group_member gm
JOIN experiment_group eg ON eg.tenant_id = gm.tenant_id AND eg.id = gm.group_id
WHERE gm.tenant_id = $1 AND eg.experiment_id = $2
ORDER BY gm.group_id ASC, gm.id ASC;

-- name: ListGroupMembers :many
SELECT id, tenant_id, group_id, student_id, role, created_at
FROM group_member
WHERE tenant_id = $1 AND group_id = $2
ORDER BY id ASC;

-- name: GetGroupMember :one
SELECT id, tenant_id, group_id, student_id, role, created_at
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
-- 带状态、得分与已通过的检查点数,一次聚合;从没开始过的实验不出现在结果里。
SELECT DISTINCT ON (i.experiment_id)
       i.experiment_id,
       i.status,
       COALESCE(i.score::float8, 0)::float8 AS score,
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
INSERT INTO group_member (id, tenant_id, group_id, student_id, role, created_at)
VALUES ($1, $2, $3, $4, $5, now())
ON CONFLICT (tenant_id, group_id, student_id) DO UPDATE SET role = EXCLUDED.role
RETURNING id, tenant_id, group_id, student_id, role, created_at;

-- name: DeleteGroupMember :exec
DELETE FROM group_member
WHERE tenant_id = $1 AND group_id = $2 AND student_id = $3;

-- name: GetActiveGroupInstance :one
SELECT id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at
FROM experiment_instance
WHERE tenant_id = $1 AND experiment_id = $2 AND group_id = $3 AND status IN (1, 2, 3, 7)
ORDER BY started_at DESC, id DESC
LIMIT 1
FOR UPDATE;

-- name: ListGroupInstanceSources :many
SELECT source_ref FROM experiment_instance
WHERE tenant_id = $1 AND group_id = $2;

-- name: GetEntryInstance :one
SELECT id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at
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
INSERT INTO experiment_instance (id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, score, started_at, finished_at, last_active_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, '[]'::jsonb, '[]'::jsonb, 1, NULL, now(), NULL, now())
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

-- name: GetExperimentInstance :one
SELECT id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at
FROM experiment_instance
WHERE tenant_id = $1 AND id = $2;

-- name: GetExperimentInstanceForUpdate :one
SELECT id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at
FROM experiment_instance
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: GetExperimentInstanceBySourceRef :one
SELECT id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at
FROM experiment_instance
WHERE tenant_id = $1 AND source_ref = $2;

-- name: UpdateInstanceResources :one
UPDATE experiment_instance
SET scope_ref = $3,
    sandbox_refs = $4,
    sim_session_refs = $5,
    status = $6,
    last_active_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

-- name: SetInstanceStatus :one
UPDATE experiment_instance
SET status = $3,
    last_active_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

-- name: FinishExperimentInstance :one
UPDATE experiment_instance
SET status = 4,
    score = $3::text::numeric,
    finished_at = now(),
    last_active_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

-- name: UpdateExperimentInstanceScoreIfChanged :one
-- 仅在总分真正变化时写入,让重复 M3 事件不能生成新的得分 outbox 修订版。
UPDATE experiment_instance
SET score = $3::text::numeric,
    last_active_at = now()
WHERE tenant_id = $1
  AND id = $2
  AND score IS DISTINCT FROM $3::text::numeric
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

-- name: TouchExperimentInstance :one
UPDATE experiment_instance
SET last_active_at = CASE WHEN status IN (2, 3) THEN clock_timestamp() ELSE last_active_at END
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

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
RETURNING id, tenant_id, experiment_id, owner_account_id, group_id, source_ref, scope_ref, sandbox_refs, sim_session_refs, status, COALESCE(score::float8, 0)::float8 AS score, started_at, finished_at, last_active_at;

-- name: ListLiveInstancesByCourse :many
-- 完成态和错误态可能仍在等待资源清理；仅排除已回收实例。
SELECT i.id, i.tenant_id, i.experiment_id, i.owner_account_id, i.group_id, i.source_ref, i.sandbox_refs, i.sim_session_refs, i.status,
       i.scope_ref, COALESCE(i.score::float8, 0)::float8 AS score, i.started_at, i.finished_at, i.last_active_at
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
SELECT i.id, i.tenant_id, i.experiment_id, i.owner_account_id, i.group_id, i.source_ref, i.scope_ref,
       i.sandbox_refs, i.sim_session_refs, i.status, COALESCE(i.score::float8, 0)::float8 AS score,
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
INSERT INTO checkpoint_result (id, tenant_id, instance_id, checkpoint_id, judge_task_ref, passed, score, detail_ref, binding_output, judged_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::text::numeric, $8, $9, now())
ON CONFLICT (tenant_id, instance_id, checkpoint_id) DO UPDATE
SET id = EXCLUDED.id,
    judge_task_ref = EXCLUDED.judge_task_ref,
    passed = EXCLUDED.passed,
    score = EXCLUDED.score,
    detail_ref = EXCLUDED.detail_ref,
    binding_output = EXCLUDED.binding_output,
    judged_at = now()
WHERE checkpoint_result.id <= EXCLUDED.id
RETURNING id, tenant_id, instance_id, checkpoint_id, judge_task_ref, passed, score::float8 AS score, detail_ref, binding_output, judged_at;

-- name: ListCheckpointResults :many
SELECT id, tenant_id, instance_id, checkpoint_id, judge_task_ref, passed, score::float8 AS score, detail_ref, binding_output, judged_at
FROM checkpoint_result
WHERE tenant_id = $1 AND instance_id = $2
ORDER BY checkpoint_id ASC;

-- name: UpsertExperimentReport :one
INSERT INTO experiment_report (id, tenant_id, instance_id, student_id, content_ref, manual_score, comment, status, submitted_at)
VALUES ($1, $2, $3, $4, $5, NULL, NULL, 1, clock_timestamp())
ON CONFLICT (tenant_id, instance_id, student_id) DO UPDATE
SET content_ref = EXCLUDED.content_ref,
    manual_score = NULL,
    comment = NULL,
    status = 1,
    submitted_at = GREATEST(clock_timestamp(), experiment_report.submitted_at + INTERVAL '1 microsecond')
RETURNING id, tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, status, submitted_at;

-- name: GradeExperimentReport :one
UPDATE experiment_report
SET manual_score = $3::text::numeric,
    comment = $4,
    status = 2
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, status, submitted_at;

-- name: GetExperimentReport :one
SELECT id, tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, status, submitted_at
FROM experiment_report
WHERE tenant_id = $1 AND id = $2;

-- name: GetExperimentReportByInstanceStudent :one
SELECT id, tenant_id, instance_id, student_id, content_ref, COALESCE(manual_score::float8, 0)::float8 AS manual_score, comment, status, submitted_at
FROM experiment_report
WHERE tenant_id = $1 AND instance_id = $2 AND student_id = $3;

-- name: ListExperimentReports :many
-- status 传 0 不按状态过滤;传具体状态供批改台按「待批改/已批改」取数与计数。
SELECT r.id, r.tenant_id, r.instance_id, r.student_id, r.content_ref, COALESCE(r.manual_score::float8, 0)::float8 AS manual_score, r.comment, r.status, r.submitted_at
FROM experiment_report r
JOIN experiment_instance i ON i.tenant_id = r.tenant_id AND i.id = r.instance_id
WHERE r.tenant_id = $1 AND i.experiment_id = $2
  AND (sqlc.arg(status)::smallint = 0 OR r.status = sqlc.arg(status)::smallint)
ORDER BY r.submitted_at DESC, r.id DESC
LIMIT $3 OFFSET $4;

-- name: CountExperimentReportsByStatus :many
-- 实验报告批改台的状态分段计数(待批改 / 已批改),不套用状态筛选。
SELECT r.status, COUNT(*)::bigint AS count
FROM experiment_report r
JOIN experiment_instance i ON i.tenant_id = r.tenant_id AND i.id = r.instance_id
WHERE r.tenant_id = sqlc.arg(tenant_id)::bigint AND i.experiment_id = sqlc.arg(experiment_id)::bigint
GROUP BY r.status;

-- name: CountExperimentReports :one
SELECT COUNT(*)::bigint
FROM experiment_report r
JOIN experiment_instance i ON i.tenant_id = r.tenant_id AND i.id = r.instance_id
WHERE r.tenant_id = $1 AND i.experiment_id = $2
  AND (sqlc.arg(status)::smallint = 0 OR r.status = sqlc.arg(status)::smallint);

-- name: SumCheckpointScores :one
SELECT COALESCE(SUM(score)::float8, 0)::float8
FROM checkpoint_result
WHERE tenant_id = $1 AND instance_id = $2;

-- name: HasPendingInstanceReports :one
SELECT EXISTS(SELECT 1 FROM experiment_report WHERE tenant_id = $1 AND instance_id = $2 AND status = 1)::boolean;

-- name: SumReportScores :one
SELECT COALESCE(SUM(manual_score)::float8, 0)::float8
FROM experiment_report
WHERE tenant_id = $1 AND instance_id = $2 AND status = 2;

-- name: ExperimentStats :one
SELECT
    COUNT(*)::bigint AS experiment_count,
    COALESCE((SELECT COUNT(*)::bigint FROM experiment_instance i JOIN experiment e ON e.tenant_id = i.tenant_id AND e.id = i.experiment_id WHERE i.tenant_id = $1 AND ($2::bigint = 0 OR e.course_id = $2) AND i.status IN (1, 2, 3, 7)), 0)::bigint AS active_instance_count
FROM experiment e
WHERE e.tenant_id = $1 AND e.deleted_at IS NULL AND ($2::bigint = 0 OR e.course_id = $2);

-- name: CreateExperimentEventOutbox :one
-- 实例行锁内生成得分修订，绑定使用定义的单调修订；载荷与修订同次提交。
WITH next_revision AS (
    SELECT CASE WHEN sqlc.arg(subject)::text = 'experiment.scored'
        THEN COALESCE(MAX(event_revision), 0) + 1 ELSE sqlc.arg(event_revision)::bigint END AS revision
    FROM experiment_event_outbox
    WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND aggregate_id = sqlc.arg(aggregate_id)::bigint AND subject = sqlc.arg(subject)::text
)
INSERT INTO experiment_event_outbox (id, tenant_id, experiment_id, aggregate_id, event_revision, trace_id, occurred_at, subject, payload)
SELECT sqlc.arg(id)::bigint, sqlc.arg(tenant_id)::bigint, sqlc.arg(experiment_id)::bigint, sqlc.arg(aggregate_id)::bigint, n.revision,
    sqlc.arg(trace_id)::text, sqlc.arg(occurred_at)::timestamptz, sqlc.arg(subject)::text,
    CASE WHEN sqlc.arg(subject)::text = 'experiment.scored'
        THEN jsonb_set(sqlc.arg(payload)::jsonb, '{score_revision}', to_jsonb(n.revision)) ELSE sqlc.arg(payload)::jsonb END
FROM next_revision n
ON CONFLICT (tenant_id, subject, aggregate_id, event_revision) DO UPDATE SET payload = experiment_event_outbox.payload
RETURNING *;

-- name: ClaimPendingExperimentEventOutbox :many
WITH exhausted AS (
    UPDATE experiment_event_outbox AS expired
    SET status = 4, last_error = 'event lease expired after retry limit', updated_at = now(), lease_token = '', lease_until = NULL
    WHERE expired.status = 2 AND expired.lease_until <= @stale_before::timestamptz AND expired.retry_count >= @max_attempts
    RETURNING expired.id
), candidates AS (
    SELECT o.id FROM experiment_event_outbox o
    WHERE (o.status IN (1, 4) OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz)) AND o.retry_count < @max_attempts
    ORDER BY o.created_at ASC, o.id ASC LIMIT @page_limit FOR UPDATE SKIP LOCKED
)
UPDATE experiment_event_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, updated_at = now(), lease_token = @lease_token, lease_until = @lease_until::timestamptz
FROM candidates WHERE outbox.id = candidates.id RETURNING outbox.*;

-- name: MarkExperimentEventOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM experiment_event_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $3
    FOR UPDATE OF owned
)
UPDATE experiment_event_outbox AS t SET status = 3, last_error = NULL, updated_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp() RETURNING t.*;

-- name: MarkExperimentEventOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM experiment_event_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $4
    FOR UPDATE OF owned
)
UPDATE experiment_event_outbox AS t SET status = 4, last_error = $3, updated_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp() RETURNING t.*;
