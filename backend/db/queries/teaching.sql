-- name: CreateCourse :one
INSERT INTO course (id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text::numeric, $11, $12, $13, $14, $15, $16, now(), now(), NULL)
RETURNING id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at;

-- name: GetCourseByID :one
SELECT id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at
FROM course
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL;

-- name: GetCourseForUpdate :one
SELECT id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at
FROM course
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: BatchGetCourses :many
-- 按编号一次读取本租户未删除课程,供成绩中心列表随记录下发课程名。
SELECT id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at
FROM course
WHERE tenant_id = sqlc.arg(tenant_id) AND id = ANY(sqlc.arg(course_ids)::bigint[]) AND deleted_at IS NULL;

-- name: GetCloneableCourseByID :one
SELECT id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at
FROM course
WHERE id = $1 AND deleted_at IS NULL AND (tenant_id = $2 OR visibility = 2)
FOR SHARE;

-- name: GetCourseByInviteCode :one
SELECT id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at
FROM course
WHERE invite_code = $1 AND deleted_at IS NULL;

-- name: ListTeacherCourseIDs :many
SELECT id
FROM course
WHERE tenant_id = $1 AND teacher_id = $2 AND deleted_at IS NULL
ORDER BY id;

-- name: ListSharedCourses :many
SELECT id, name, description, type, difficulty, semester, credits::float8 AS credits, updated_at
FROM course
WHERE tenant_id <> sqlc.arg(exclude_tenant_id)::bigint AND visibility = 2 AND status <> 1 AND deleted_at IS NULL
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name), lower(sqlc.arg(keyword))) > 0 OR strpos(lower(description), lower(sqlc.arg(keyword))) > 0)
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: CountChaptersOfSharedCourses :many
-- 共享目录预览的章节数:只数此刻仍共享、非草稿、未删除且不属于本校的课程,只返回数量(见 M6 安全设计 §5)。
-- 在受控特权事务里执行:chapter 的行级安全只开放本校。
SELECT ch.course_id, COUNT(*)::bigint AS chapter_count
FROM chapter ch
JOIN course c ON c.id = ch.course_id AND c.tenant_id = ch.tenant_id
WHERE ch.course_id = ANY(sqlc.arg(course_ids)::bigint[])
  AND ch.deleted_at IS NULL
  AND c.visibility = 2 AND c.status <> 1 AND c.deleted_at IS NULL
  AND c.tenant_id <> sqlc.arg(exclude_tenant_id)::bigint
GROUP BY ch.course_id;

-- name: CountSharedCourses :one
SELECT COUNT(*)
FROM course
WHERE tenant_id <> sqlc.arg(exclude_tenant_id)::bigint AND visibility = 2 AND status <> 1 AND deleted_at IS NULL
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name), lower(sqlc.arg(keyword))) > 0 OR strpos(lower(description), lower(sqlc.arg(keyword))) > 0);

-- name: ListTeacherCourses :many
SELECT id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at
FROM course
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND teacher_id = sqlc.arg(teacher_id)::bigint AND deleted_at IS NULL
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_shared)::smallint = 0
    OR (sqlc.arg(is_shared)::smallint = 1 AND visibility = 2)
    OR (sqlc.arg(is_shared)::smallint = 2 AND visibility = 1))
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountTeacherCourses :one
SELECT COUNT(*)::bigint
FROM course
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND teacher_id = sqlc.arg(teacher_id)::bigint AND deleted_at IS NULL
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_shared)::smallint = 0
    OR (sqlc.arg(is_shared)::smallint = 1 AND visibility = 2)
    OR (sqlc.arg(is_shared)::smallint = 2 AND visibility = 1));

-- name: ListStudentCourses :many
SELECT c.id, c.tenant_id, c.teacher_id, c.name, c.description, c.type, c.difficulty, c.cover_ref, c.semester, c.credits::float8 AS credits, c.schedule, c.start_at, c.end_at, c.invite_code, c.status, c.visibility, c.created_at, c.updated_at, c.deleted_at
FROM course c
JOIN course_member m ON m.tenant_id = c.tenant_id AND m.course_id = c.id
WHERE c.tenant_id = sqlc.arg(tenant_id)::bigint AND m.student_id = sqlc.arg(student_id)::bigint AND c.deleted_at IS NULL
  AND (sqlc.arg(status)::smallint = 0 OR c.status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_shared)::smallint = 0
    OR (sqlc.arg(is_shared)::smallint = 1 AND c.visibility = 2)
    OR (sqlc.arg(is_shared)::smallint = 2 AND c.visibility = 1))
ORDER BY c.updated_at DESC, c.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountStudentCourses :one
SELECT COUNT(*)::bigint
FROM course c
JOIN course_member m ON m.tenant_id = c.tenant_id AND m.course_id = c.id
WHERE c.tenant_id = sqlc.arg(tenant_id)::bigint AND m.student_id = sqlc.arg(student_id)::bigint AND c.deleted_at IS NULL
  AND (sqlc.arg(status)::smallint = 0 OR c.status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_shared)::smallint = 0
    OR (sqlc.arg(is_shared)::smallint = 1 AND c.visibility = 2)
    OR (sqlc.arg(is_shared)::smallint = 2 AND c.visibility = 1));

-- name: CountTeacherCoursesByStatus :many
-- 教师课程列表的状态分段计数:套用共享筛选,不套用状态筛选(选中一个分段后其他分段的数字仍可见)。
SELECT status, COUNT(*)::bigint AS count
FROM course
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND teacher_id = sqlc.arg(teacher_id)::bigint AND deleted_at IS NULL
  AND (sqlc.arg(is_shared)::smallint = 0
    OR (sqlc.arg(is_shared)::smallint = 1 AND visibility = 2)
    OR (sqlc.arg(is_shared)::smallint = 2 AND visibility = 1))
GROUP BY status;

-- name: CountStudentCoursesByStatus :many
-- 学生课程列表的状态分段计数,口径同学生课程列表。
SELECT c.status, COUNT(*)::bigint AS count
FROM course c
JOIN course_member m ON m.tenant_id = c.tenant_id AND m.course_id = c.id
WHERE c.tenant_id = sqlc.arg(tenant_id)::bigint AND m.student_id = sqlc.arg(student_id)::bigint AND c.deleted_at IS NULL
  AND (sqlc.arg(is_shared)::smallint = 0
    OR (sqlc.arg(is_shared)::smallint = 1 AND c.visibility = 2)
    OR (sqlc.arg(is_shared)::smallint = 2 AND c.visibility = 1))
GROUP BY c.status;

-- name: UpdateCourse :one
UPDATE course
SET name = $3,
    description = $4,
    type = $5,
    difficulty = $6,
    cover_ref = $7,
    semester = $8,
    credits = $9::text::numeric,
    schedule = $10,
    start_at = $11,
    end_at = $12,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at;

-- name: SetCourseStatus :one
UPDATE course
SET status = $3, updated_at = now(),
    ended_event_pending_at = CASE WHEN status <> $3 AND $3 IN (4, 5) THEN now() ELSE ended_event_pending_at END
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at;

-- name: SetCourseVisibility :one
UPDATE course
SET visibility = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at;

-- name: RefreshCourseInviteCode :one
UPDATE course
SET invite_code = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, teacher_id, name, description, type, difficulty, cover_ref, semester, credits::float8 AS credits, schedule, start_at, end_at, invite_code, status, visibility, created_at, updated_at, deleted_at;

-- name: CountCourseLessons :one
SELECT COUNT(*)::bigint
FROM lesson l
JOIN chapter c ON c.tenant_id = l.tenant_id AND c.id = l.chapter_id
WHERE c.tenant_id = $1 AND c.course_id = $2 AND c.deleted_at IS NULL AND l.deleted_at IS NULL;

-- name: AdvanceCourseStatuses :exec
WITH due AS (
    SELECT id FROM course
    WHERE deleted_at IS NULL AND status IN (2, 3)
      AND (end_at <= sqlc.arg(observed_at)::timestamptz
        OR (status = 2 AND start_at <= sqlc.arg(observed_at)::timestamptz))
    ORDER BY CASE WHEN end_at <= sqlc.arg(observed_at)::timestamptz THEN 0 ELSE 1 END,
      CASE WHEN end_at <= sqlc.arg(observed_at)::timestamptz THEN end_at ELSE start_at END, id
    LIMIT sqlc.arg(batch_size)::int
    FOR UPDATE SKIP LOCKED
)
UPDATE course c
SET status = CASE WHEN end_at <= sqlc.arg(observed_at)::timestamptz THEN 4 ELSE 3 END,
    ended_event_pending_at = CASE WHEN end_at <= sqlc.arg(observed_at)::timestamptz THEN sqlc.arg(observed_at)::timestamptz ELSE NULL END,
    updated_at = now()
FROM due WHERE c.id = due.id;

-- name: ClaimNextCourseEndedEvent :one
SELECT tenant_id, id AS course_id, status, ended_event_pending_at
FROM course
WHERE ended_event_pending_at IS NOT NULL AND deleted_at IS NULL
ORDER BY ended_event_pending_at, id
LIMIT 1
FOR UPDATE SKIP LOCKED;

-- name: MarkCourseEndedEventPublished :execrows
UPDATE course SET ended_event_pending_at = NULL
WHERE tenant_id = $1 AND id = $2 AND ended_event_pending_at IS NOT NULL;

-- name: CreateChapter :one
INSERT INTO chapter (id, tenant_id, course_id, title, sort, created_at, updated_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, now(), now(), NULL)
RETURNING id, tenant_id, course_id, title, sort, created_at, updated_at, deleted_at;

-- name: GetChapter :one
SELECT id, tenant_id, course_id, title, sort, created_at, updated_at, deleted_at
FROM chapter
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL;

-- name: ListChapters :many
SELECT id, tenant_id, course_id, title, sort, created_at, updated_at, deleted_at
FROM chapter
WHERE tenant_id = $1 AND course_id = $2 AND deleted_at IS NULL
ORDER BY sort ASC, id ASC;

-- name: UpdateChapter :one
UPDATE chapter
SET title = $3, sort = $4, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, title, sort, created_at, updated_at, deleted_at;

-- name: SoftDeleteChapter :one
UPDATE chapter
SET deleted_at = now(), updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, title, sort, created_at, updated_at, deleted_at;

-- name: CreateLesson :one
INSERT INTO lesson (id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now(), now(), NULL)
RETURNING id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at;

-- name: GetLesson :one
SELECT id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at
FROM lesson
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL;

-- name: GetLessonForUpdate :one
SELECT id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at
FROM lesson
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: ListLessonsByChapter :many
SELECT id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at
FROM lesson
WHERE tenant_id = $1 AND chapter_id = $2 AND deleted_at IS NULL
ORDER BY sort ASC, id ASC;

-- name: ListLessonsByCourse :many
SELECT l.id, l.tenant_id, l.chapter_id, l.title, l.content_type, l.content_ref, l.sort, l.created_at, l.updated_at, l.deleted_at
FROM lesson l
JOIN chapter c ON c.tenant_id = l.tenant_id AND c.id = l.chapter_id
WHERE c.tenant_id = $1 AND c.course_id = $2 AND c.deleted_at IS NULL AND l.deleted_at IS NULL
ORDER BY c.sort ASC, l.sort ASC, l.id ASC;

-- name: UpdateLesson :one
UPDATE lesson
SET title = $3, content_type = $4, content_ref = $5, sort = $6, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at;

-- name: SoftDeleteLesson :one
UPDATE lesson
SET deleted_at = now(), updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, chapter_id, title, content_type, content_ref, sort, created_at, updated_at, deleted_at;

-- name: CreateCourseMember :one
INSERT INTO course_member (id, tenant_id, course_id, student_id, joined_at, join_mode)
VALUES ($1, $2, $3, $4, now(), $5)
ON CONFLICT (tenant_id, course_id, student_id) DO UPDATE SET joined_at = course_member.joined_at
RETURNING id, tenant_id, course_id, student_id, joined_at, join_mode;

-- name: GetCourseMember :one
SELECT id, tenant_id, course_id, student_id, joined_at, join_mode
FROM course_member
WHERE tenant_id = $1 AND course_id = $2 AND student_id = $3;

-- name: ListCourseMembers :many
SELECT id, tenant_id, course_id, student_id, joined_at, join_mode
FROM course_member
WHERE tenant_id = $1 AND course_id = $2
ORDER BY joined_at DESC, id DESC
LIMIT $3 OFFSET $4;

-- name: CountCourseMembers :one
SELECT COUNT(*)::bigint FROM course_member WHERE tenant_id = $1 AND course_id = $2;

-- name: DeleteCourseMember :exec
DELETE FROM course_member WHERE tenant_id = $1 AND course_id = $2 AND student_id = $3;

-- name: CreateAssignment :one
INSERT INTO assignment (id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty, status, created_at, updated_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now(), now(), NULL)
RETURNING id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty, status, created_at, updated_at, deleted_at;

-- name: GetAssignment :one
SELECT id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty, status, created_at, updated_at, deleted_at
FROM assignment
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL;

-- name: ListAssignmentsByCourse :many
-- published_only=true 只回已发布作业(学生视角),false 回全部含草稿(授课教师与课程克隆)。
-- 只返回作业外壳,题目与题面仍只经 GetAssignment 走 M5 题面接口。
SELECT id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty, status, created_at, updated_at, deleted_at
FROM assignment
WHERE tenant_id = $1
  AND course_id = $2
  AND deleted_at IS NULL
  AND (sqlc.arg(published_only)::boolean = false OR status = 2)
ORDER BY due_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountAssignmentsByCourse :one
SELECT count(*)
FROM assignment
WHERE tenant_id = $1
  AND course_id = $2
  AND deleted_at IS NULL
  AND (sqlc.arg(published_only)::boolean = false OR status = 2);

-- name: UpdateAssignment :one
UPDATE assignment
SET title = $3,
    chapter_id = $4,
    due_at = $5,
    max_attempts = $6,
    late_policy = $7,
    late_penalty = $8,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 1 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty, status, created_at, updated_at, deleted_at;

-- name: PublishAssignment :one
UPDATE assignment
SET status = 2, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 1 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, title, chapter_id, due_at, max_attempts, late_policy, late_penalty, status, created_at, updated_at, deleted_at;

-- name: DeleteAssignmentItems :exec
DELETE FROM assignment_item WHERE tenant_id = $1 AND assignment_id = $2;

-- name: CreateAssignmentItem :one
INSERT INTO assignment_item (id, tenant_id, assignment_id, item_code, item_version, score, seq, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
RETURNING id, tenant_id, assignment_id, item_code, item_version, score, seq, created_at;

-- name: ListAssignmentItems :many
SELECT id, tenant_id, assignment_id, item_code, item_version, score, seq, created_at
FROM assignment_item
WHERE tenant_id = $1 AND assignment_id = $2
ORDER BY seq ASC;

-- name: CountAssignmentSubmissions :one
SELECT COUNT(*)::bigint FROM submission WHERE tenant_id = $1 AND assignment_id = $2;

-- name: CountStudentAttempts :one
SELECT COUNT(*)::bigint FROM submission WHERE tenant_id = $1 AND assignment_id = $2 AND student_id = $3;

-- name: CountMembersByCourses :many
-- 课程卡片的选课人数:一次按当前页课程编号聚合,不逐门课取统计。
SELECT course_id, COUNT(*)::bigint AS member_count
FROM course_member
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND course_id = ANY(sqlc.arg(course_ids)::bigint[])
GROUP BY course_id;

-- name: CountStudentLessonProgressByCourses :many
-- 学生课程卡片的学习进度:当前页每门课的有效课时数与本人学完的课时数,一次聚合。
-- 只数未删除的章节与课时,与课程大纲同口径。
SELECT c.course_id,
COUNT(l.id)::bigint AS lesson_count,
       COUNT(p.id) FILTER (WHERE p.status = 3)::bigint AS completed_count
FROM chapter c
JOIN lesson l ON l.tenant_id = c.tenant_id AND l.chapter_id = c.id AND l.deleted_at IS NULL
LEFT JOIN lesson_progress p ON p.tenant_id = l.tenant_id AND p.lesson_id = l.id AND p.student_id = sqlc.arg(student_id)::bigint
WHERE c.tenant_id = sqlc.arg(tenant_id)::bigint AND c.course_id = ANY(sqlc.arg(course_ids)::bigint[]) AND c.deleted_at IS NULL
GROUP BY c.course_id;

-- name: SummarizeStudentSubmissionsByAssignments :many
-- 学生作业列表的本人提交情况:当前页每份作业的已用次数与最近一次提交的状态,一次聚合。
SELECT DISTINCT ON (assignment_id)
assignment_id,
       COUNT(*) OVER (PARTITION BY assignment_id)::bigint AS attempts,
       status AS latest_status
FROM submission
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND student_id = sqlc.arg(student_id)::bigint
  AND assignment_id = ANY(sqlc.arg(assignment_ids)::bigint[])
ORDER BY assignment_id, attempt_no DESC;

-- name: CountSubmittersByAssignments :many
-- 教师作业列表的提交统计:当前页每份作业的已交人数,以及最近一次提交在等老师评分的人数(待批改)。
-- 按学生去重:同一学生交过多次只算一人,待批改看他最近一次提交;口径与批改中心「待批改」同为 status = 2,
-- 自动判题还没回来的(status = 1)不算,免得两处数字对不上。
SELECT assignment_id,
       COUNT(*)::bigint AS submitted_count,
       COUNT(*) FILTER (WHERE status = 2)::bigint AS pending_count
FROM (
  SELECT DISTINCT ON (assignment_id, student_id) assignment_id, student_id, status
  FROM submission
  WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND assignment_id = ANY(sqlc.arg(assignment_ids)::bigint[])
  ORDER BY assignment_id, student_id, attempt_no DESC
) latest
GROUP BY assignment_id;

-- name: CreateSubmission :one
INSERT INTO submission (id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at)
VALUES ($1, $2, $3, $4, $5, $6, NULL, NULL, $7, NULL, $8, $9, now())
RETURNING id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at;

-- name: GetSubmission :one
SELECT id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at
FROM submission
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ReadSubmission :one
SELECT s.* FROM submission s
WHERE s.tenant_id = $1 AND s.id = $2;

-- name: GetSubmissionBySourceRef :one
SELECT s.id, s.tenant_id, s.assignment_id, s.student_id, s.attempt_no, s.content_ref, s.auto_score, s.manual_score, s.final_score, s.comment, s.is_late, s.status, s.submitted_at
FROM submission s
JOIN submission_judge_outbox o ON o.tenant_id = s.tenant_id AND o.submission_id = s.id
WHERE o.tenant_id = $1 AND o.source_ref = $2
FOR UPDATE OF s;

-- name: ListJudgeOutboxBySubmission :many
SELECT id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until
FROM submission_judge_outbox
WHERE tenant_id = $1 AND submission_id = $2
ORDER BY id ASC;

-- name: ListSubmissionsByAssignment :many
-- student_id 传 0 回该作业全部学生提交(授课教师批改视角);传具体学生只回其本人提交
-- (学生自读视角,student_id 由服务端填会话账号,不接受客户端传参)。
-- status 传 0 不按状态过滤;传具体状态供批改台按「待批改/已出分」取数与计数。
SELECT id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at
FROM submission
WHERE tenant_id = $1
  AND assignment_id = $2
  AND (sqlc.arg(student_id)::bigint = 0 OR submission.student_id = sqlc.arg(student_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR submission.status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_late)::smallint = 0 OR submission.is_late = (sqlc.arg(is_late)::smallint = 1))
ORDER BY submitted_at DESC, id DESC
LIMIT $3 OFFSET $4;

-- name: CountSubmissionsByAssignment :one
SELECT COUNT(*)::bigint
FROM submission
WHERE tenant_id = $1
  AND assignment_id = $2
  AND (sqlc.arg(student_id)::bigint = 0 OR submission.student_id = sqlc.arg(student_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR submission.status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_late)::smallint = 0 OR submission.is_late = (sqlc.arg(is_late)::smallint = 1));

-- name: CountSubmissionsByStatusAndLate :many
-- 批改台的分段计数(待批改 / 已出分 / 迟交 是同一组分段):按状态与是否迟交分组,两列都不套用本组筛选。
SELECT status, is_late, COUNT(*)::bigint AS count
FROM submission
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND assignment_id = sqlc.arg(assignment_id)::bigint
  AND (sqlc.arg(student_id)::bigint = 0 OR student_id = sqlc.arg(student_id)::bigint)
GROUP BY status, is_late;

-- name: UpdateSubmissionManualGrade :one
UPDATE submission
SET manual_score = @manual_score,
    final_score = sqlc.narg(final_score)::integer,
    comment = @comment,
    status = CASE WHEN sqlc.narg(final_score)::integer IS NULL THEN status ELSE 3 END
WHERE tenant_id = @tenant_id AND id = @submission_id
RETURNING id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at;

-- name: UpdateSubmissionAutoScore :one
UPDATE submission
SET auto_score = @auto_score,
    final_score = sqlc.narg(final_score)::integer,
    status = CASE WHEN sqlc.narg(final_score)::integer IS NULL THEN 2 ELSE 3 END
WHERE tenant_id = @tenant_id AND id = @submission_id
RETURNING id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at;

-- name: RevokeSubmissionAutoScore :one
UPDATE submission
SET auto_score = NULL,
    final_score = NULL,
    status = 1
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, assignment_id, student_id, attempt_no, content_ref, auto_score, manual_score, final_score, comment, is_late, status, submitted_at;

-- name: CreateJudgeOutbox :one
INSERT INTO submission_judge_outbox (id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 1, 0, NULL, NULL, NULL, now(), now(), '', NULL)
RETURNING id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until;

-- name: ClaimJudgeOutbox :many
UPDATE submission_judge_outbox
SET status = 2, retry_count = retry_count + 1, updated_at = now(), lease_token = @lease_token, lease_until = @lease_until::timestamptz
WHERE id IN (
    SELECT o.id FROM submission_judge_outbox o
    WHERE o.tenant_id = $1
      AND (o.status = 1 OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz))
      AND o.retry_count < @max_attempts
    ORDER BY o.created_at ASC
    LIMIT $2
    FOR UPDATE SKIP LOCKED
)
RETURNING id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until;

-- name: ClaimJudgeOutboxAcrossTenants :many
UPDATE submission_judge_outbox
SET status = 2, retry_count = retry_count + 1, updated_at = now(), lease_token = @lease_token, lease_until = @lease_until::timestamptz
WHERE id IN (
    SELECT o.id FROM submission_judge_outbox o
    WHERE (o.status = 1 OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz))
      AND o.retry_count < @max_attempts
    ORDER BY o.created_at ASC
    LIMIT $1
    FOR UPDATE SKIP LOCKED
)
RETURNING id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until;

-- name: CompleteJudgeOutbox :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until, owned.status
    FROM submission_judge_outbox AS owned
    WHERE (owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $3)
       OR (owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 3)
    FOR UPDATE OF owned
)
UPDATE submission_judge_outbox AS t
SET status = 3,
    last_error = CASE WHEN t.status = 2 THEN NULL ELSE t.last_error END,
    updated_at = now(),
    lease_token = '',
    lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND (l.lease_until > clock_timestamp() OR l.status = 3)
RETURNING t.id, t.tenant_id, t.submission_id, t.assignment_item_id, t.assignment_id, t.source_owner_id, t.source_course_id, t.source_scope, t.student_id, t.item_code, t.item_version, t.extra_input, t.source_ref, t.status, t.retry_count, t.last_error, t.score, t.completed_at, t.created_at, t.updated_at, t.lease_token, t.lease_until;

-- name: RetryJudgeOutbox :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM submission_judge_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $4
    FOR UPDATE OF owned
)
UPDATE submission_judge_outbox AS t
SET status = CASE WHEN t.retry_count >= @max_attempts THEN 4 ELSE 1 END,
    last_error = $3, updated_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id, t.tenant_id, t.submission_id, t.assignment_item_id, t.assignment_id, t.source_owner_id, t.source_course_id, t.source_scope, t.student_id, t.item_code, t.item_version, t.extra_input, t.source_ref, t.status, t.retry_count, t.last_error, t.score, t.completed_at, t.created_at, t.updated_at, t.lease_token, t.lease_until;

-- name: ExhaustExpiredJudgeOutbox :execrows
UPDATE submission_judge_outbox
SET status = 4,
    last_error = 'dispatch lease expired after retry limit',
    updated_at = now(),
    lease_token = '',
    lease_until = NULL
WHERE tenant_id = $1
  AND status = 2
  AND lease_until <= @stale_before::timestamptz
  AND retry_count >= @max_attempts;

-- name: ExhaustExpiredJudgeOutboxAcrossTenants :execrows
UPDATE submission_judge_outbox
SET status = 4,
    last_error = 'dispatch lease expired after retry limit',
    updated_at = now(),
    lease_token = '',
    lease_until = NULL
WHERE status = 2
  AND lease_until <= @stale_before::timestamptz
  AND retry_count >= @max_attempts;

-- name: MarkJudgeOutboxResult :one
UPDATE submission_judge_outbox
SET score = $3, last_error = NULL, completed_at = $4, status = 3, updated_at = now(), lease_token = '', lease_until = NULL
WHERE tenant_id = $1 AND source_ref = $2 AND status IN (2, 3, 4)
  AND (completed_at IS NULL OR completed_at < $4 OR (completed_at = $4 AND score = $3 AND last_error IS NULL))
RETURNING id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until;

-- name: MarkJudgeOutboxFailedResult :one
UPDATE submission_judge_outbox
SET last_error = $3, completed_at = $4, status = 3, updated_at = now(), lease_token = '', lease_until = NULL
WHERE tenant_id = $1 AND source_ref = $2 AND status IN (2, 3, 4)
  AND (completed_at IS NULL OR completed_at < $4 OR (completed_at = $4 AND last_error = $3))
RETURNING id, tenant_id, submission_id, assignment_item_id, assignment_id, source_owner_id, source_course_id, source_scope, student_id, item_code, item_version, extra_input, source_ref, status, retry_count, last_error, score, completed_at, created_at, updated_at, lease_token, lease_until;

-- name: UpsertSubmissionDraft :one
INSERT INTO submission_draft (id, tenant_id, assignment_id, student_id, content, updated_at)
VALUES ($1, $2, $3, $4, $5, now())
ON CONFLICT (tenant_id, assignment_id, student_id) DO UPDATE SET content = EXCLUDED.content, updated_at = now()
RETURNING id, tenant_id, assignment_id, student_id, content, updated_at;

-- name: GetSubmissionDraft :one
SELECT id, tenant_id, assignment_id, student_id, content, updated_at
FROM submission_draft
WHERE tenant_id = $1 AND assignment_id = $2 AND student_id = $3;

-- name: DeleteSubmissionDraft :exec
DELETE FROM submission_draft WHERE tenant_id = $1 AND assignment_id = $2 AND student_id = $3;

-- name: UpsertLessonProgress :one
INSERT INTO lesson_progress (id, tenant_id, lesson_id, student_id, status, video_pos, duration_sec, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
ON CONFLICT (tenant_id, lesson_id, student_id) DO UPDATE
SET status = GREATEST(lesson_progress.status, EXCLUDED.status),
    video_pos = EXCLUDED.video_pos,
    duration_sec = lesson_progress.duration_sec + EXCLUDED.duration_sec,
    updated_at = now()
RETURNING id, tenant_id, lesson_id, student_id, status, video_pos, duration_sec, updated_at;

-- name: GetLessonProgress :one
SELECT id, tenant_id, lesson_id, student_id, status, video_pos, duration_sec, updated_at
FROM lesson_progress
WHERE tenant_id = $1 AND lesson_id = $2 AND student_id = $3;

-- name: ListProgressByCourse :many
SELECT p.id, p.tenant_id, p.lesson_id, p.student_id, p.status, p.video_pos, p.duration_sec, p.updated_at
FROM lesson_progress p
JOIN lesson l ON l.tenant_id = p.tenant_id AND l.id = p.lesson_id
JOIN chapter c ON c.tenant_id = l.tenant_id AND c.id = l.chapter_id
WHERE p.tenant_id = $1 AND c.course_id = $2 AND c.deleted_at IS NULL AND l.deleted_at IS NULL;

-- name: ListStudentProgressByCourse :many
SELECT p.id, p.tenant_id, p.lesson_id, p.student_id, p.status, p.video_pos, p.duration_sec, p.updated_at
FROM lesson_progress p
JOIN lesson l ON l.tenant_id = p.tenant_id AND l.id = p.lesson_id
JOIN chapter c ON c.tenant_id = l.tenant_id AND c.id = l.chapter_id
WHERE p.tenant_id = $1 AND c.course_id = $2 AND p.student_id = $3 AND c.deleted_at IS NULL AND l.deleted_at IS NULL;

-- name: CreateDiscussionPost :one
INSERT INTO discussion_post (id, tenant_id, course_id, parent_id, author_id, content, is_pinned, like_count, created_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, $6, false, 0, now(), NULL)
RETURNING id, tenant_id, course_id, parent_id, author_id, content, is_pinned, like_count, created_at, deleted_at;

-- name: ListDiscussionPosts :many
SELECT post.id, post.tenant_id, post.course_id, post.parent_id, post.author_id, post.content,
       post.is_pinned, post.like_count, post.created_at, post.deleted_at,
       parent.content AS parent_content
FROM discussion_post AS post
LEFT JOIN discussion_post AS parent ON parent.id = post.parent_id
    AND parent.tenant_id = post.tenant_id AND parent.course_id = post.course_id
    AND parent.deleted_at IS NULL
WHERE post.tenant_id = $1 AND post.course_id = $2 AND post.deleted_at IS NULL
ORDER BY post.is_pinned DESC, post.created_at DESC, post.id DESC
LIMIT $3 OFFSET $4;

-- name: CountDiscussionPosts :one
SELECT count(*)::bigint
FROM discussion_post
WHERE tenant_id = $1 AND course_id = $2 AND deleted_at IS NULL;

-- name: GetDiscussionPost :one
SELECT id, tenant_id, course_id, parent_id, author_id, content, is_pinned, like_count, created_at, deleted_at
FROM discussion_post
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: LikeDiscussionPost :one
UPDATE discussion_post
SET like_count = like_count + 1
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, parent_id, author_id, content, is_pinned, like_count, created_at, deleted_at;

-- name: PinDiscussionPost :one
UPDATE discussion_post
SET is_pinned = $3
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, parent_id, author_id, content, is_pinned, like_count, created_at, deleted_at;

-- name: SoftDeleteDiscussionPost :one
UPDATE discussion_post
SET deleted_at = now()
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, parent_id, author_id, content, is_pinned, like_count, created_at, deleted_at;

-- name: CreateAnnouncement :one
INSERT INTO announcement (id, tenant_id, course_id, title, content, is_pinned, created_at, deleted_at)
VALUES ($1, $2, $3, $4, $5, $6, now(), NULL)
RETURNING id, tenant_id, course_id, title, content, is_pinned, created_at, deleted_at;

-- name: ListAnnouncements :many
SELECT id, tenant_id, course_id, title, content, is_pinned, created_at, deleted_at
FROM announcement
WHERE tenant_id = $1 AND course_id = $2 AND deleted_at IS NULL
ORDER BY is_pinned DESC, created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountCourseAnnouncements :one
SELECT count(*)
FROM announcement
WHERE tenant_id = $1 AND course_id = $2 AND deleted_at IS NULL;

-- name: PinAnnouncement :one
UPDATE announcement
SET is_pinned = $3
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
RETURNING id, tenant_id, course_id, title, content, is_pinned, created_at, deleted_at;

-- name: GetCourseReview :one
SELECT id, tenant_id, course_id, student_id, rating, comment, created_at
FROM course_review
WHERE tenant_id = $1 AND course_id = $2 AND student_id = $3;

-- name: UpsertCourseReview :one
INSERT INTO course_review (id, tenant_id, course_id, student_id, rating, comment, created_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT (tenant_id, course_id, student_id) DO UPDATE SET rating = EXCLUDED.rating, comment = EXCLUDED.comment, created_at = now()
RETURNING id, tenant_id, course_id, student_id, rating, comment, created_at;

-- name: LockCourseGradeWrites :one
SELECT grades_locked FROM course
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: DeleteGradeWeights :exec
DELETE FROM grade_weight WHERE tenant_id = $1 AND course_id = $2;


-- name: CreateGradeWeight :one
INSERT INTO grade_weight (id, tenant_id, course_id, source_type, source_ref, weight, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6::text::numeric, now(), now())
RETURNING id, tenant_id, course_id, source_type, source_ref, weight::float8 AS weight, created_at, updated_at;


-- name: ListGradeWeights :many
SELECT id, tenant_id, course_id, source_type, source_ref, weight::float8 AS weight, created_at, updated_at
FROM grade_weight
WHERE tenant_id = $1 AND course_id = $2
ORDER BY source_type ASC, source_ref ASC;

-- name: UpsertCourseGrade :one
INSERT INTO course_grade (id, tenant_id, course_id, student_id, auto_total, override_total, is_overridden, updated_at)
VALUES ($1, $2, $3, $4, $5::text::numeric, NULL, false, now())
ON CONFLICT (tenant_id, course_id, student_id) DO UPDATE
SET auto_total = EXCLUDED.auto_total, updated_at = now()
RETURNING id, tenant_id, course_id, student_id, auto_total::float8 AS auto_total, COALESCE(override_total::float8, 0)::float8 AS override_total, is_overridden, false::boolean AS is_locked, updated_at;


-- name: GetCourseGrade :one
SELECT g.id, g.tenant_id, g.course_id, g.student_id, g.auto_total::float8 AS auto_total, COALESCE(g.override_total::float8, 0)::float8 AS override_total, g.is_overridden, c.grades_locked AS is_locked, g.updated_at
FROM course_grade g
JOIN course c ON c.tenant_id = g.tenant_id AND c.id = g.course_id
WHERE g.tenant_id = $1 AND g.course_id = $2 AND g.student_id = $3;

-- name: ListCourseGrades :many
SELECT g.id, g.tenant_id, g.course_id, c.semester, g.student_id, g.auto_total::float8 AS auto_total, COALESCE(g.override_total::float8, 0)::float8 AS override_total, g.is_overridden, c.grades_locked AS is_locked, g.updated_at, c.credits::float8 AS credits
FROM course_grade g
JOIN course c ON c.tenant_id = g.tenant_id AND c.id = g.course_id
WHERE g.tenant_id = $1 AND g.course_id = $2
ORDER BY g.student_id ASC
LIMIT $3 OFFSET $4;

-- name: CountCourseGrades :one
SELECT count(*)
FROM course_grade
WHERE tenant_id = $1 AND course_id = $2;

-- name: ListStudentGrades :many
SELECT g.id, g.tenant_id, g.course_id, c.semester, g.student_id, g.auto_total::float8 AS auto_total, COALESCE(g.override_total::float8, 0)::float8 AS override_total, g.is_overridden, c.grades_locked AS is_locked, g.updated_at, c.credits::float8 AS credits
FROM course_grade g
JOIN course c ON c.tenant_id = g.tenant_id AND c.id = g.course_id
WHERE g.tenant_id = $1 AND g.student_id = $2 AND (sqlc.arg(semester)::text = '' OR c.semester = sqlc.arg(semester)::text)
ORDER BY c.semester DESC, g.course_id ASC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountStudentGrades :one
SELECT count(*)
FROM course_grade g
JOIN course c ON c.tenant_id = g.tenant_id AND c.id = g.course_id
WHERE g.tenant_id = $1 AND g.student_id = $2 AND (sqlc.arg(semester)::text = '' OR c.semester = sqlc.arg(semester)::text);

-- name: OverrideCourseGrade :one
UPDATE course_grade
SET override_total = $4::text::numeric, is_overridden = true, updated_at = now()
WHERE tenant_id = $1 AND course_id = $2 AND student_id = $3
RETURNING id, tenant_id, course_id, student_id, auto_total::float8 AS auto_total, COALESCE(override_total::float8, 0)::float8 AS override_total, is_overridden, false::boolean AS is_locked, updated_at;


-- name: SetCourseGradesLock :execrows
UPDATE course
SET grades_locked = $3, grade_lock_revision = $4
WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
  AND $4::bigint > 0 AND grade_lock_revision < $4;

-- name: CreateTeachingGradeEventOutbox :one
INSERT INTO teaching_grade_event_outbox (id, tenant_id, course_id, student_id, trace_id, event_updated_at, lock_revision, status, retry_count, next_attempt_at, last_error, created_at, updated_at, lease_token, lease_until)
SELECT $1, $2, $3, $4, $5, $6, c.grade_lock_revision, 1, 0, now(), NULL, now(), now(), '', NULL
FROM course AS c
WHERE c.tenant_id = $2 AND c.id = $3 AND c.deleted_at IS NULL AND NOT c.grades_locked
RETURNING id, revision, lock_revision, tenant_id, course_id, student_id, trace_id, event_updated_at, status, retry_count, next_attempt_at, last_error, created_at, updated_at, lease_token, lease_until;

-- name: ClaimPendingTeachingGradeEventOutbox :many
WITH expired AS (
    UPDATE teaching_grade_event_outbox AS item
    SET status = 4, updated_at = now(), lease_token = '', lease_until = NULL, next_attempt_at = now()
    WHERE item.status = 2 AND item.lease_until <= @stale_before::timestamptz
    RETURNING item.id
), candidates AS (
    SELECT o.id
    FROM teaching_grade_event_outbox o
    WHERE ((o.status IN (1, 4) AND o.next_attempt_at <= now())
       OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz))
    ORDER BY o.created_at ASC, o.id ASC
    LIMIT @page_limit
    FOR UPDATE SKIP LOCKED
)
UPDATE teaching_grade_event_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, updated_at = now(), lease_token = @lease_token, lease_until = @lease_until::timestamptz
FROM candidates
WHERE outbox.id = candidates.id
RETURNING outbox.id, outbox.revision, outbox.lock_revision, outbox.tenant_id, outbox.course_id, outbox.student_id, outbox.trace_id, outbox.event_updated_at, outbox.status, outbox.retry_count, outbox.next_attempt_at, outbox.last_error, outbox.created_at, outbox.updated_at, outbox.lease_token, outbox.lease_until;

-- name: MarkTeachingGradeEventOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM teaching_grade_event_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $3
    FOR UPDATE OF owned
)
UPDATE teaching_grade_event_outbox AS t
SET status = 3, last_error = NULL, updated_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id, t.revision, t.lock_revision, t.tenant_id, t.course_id, t.student_id, t.trace_id, t.event_updated_at, t.status, t.retry_count, t.next_attempt_at, t.last_error, t.created_at, t.updated_at, t.lease_token, t.lease_until;

-- name: MarkTeachingGradeEventOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM teaching_grade_event_outbox AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $4
    FOR UPDATE OF owned
)
UPDATE teaching_grade_event_outbox AS t
SET status = 4, last_error = $3, updated_at = now(), lease_token = '', lease_until = NULL,
    next_attempt_at = now() + LEAST(interval '1 hour', power(2::numeric, LEAST(retry_count, 10)) * interval '1 second')
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id, t.revision, t.lock_revision, t.tenant_id, t.course_id, t.student_id, t.trace_id, t.event_updated_at, t.status, t.retry_count, t.next_attempt_at, t.last_error, t.created_at, t.updated_at, t.lease_token, t.lease_until;

-- name: TeachingStats :one
SELECT
    COUNT(*)::bigint AS course_count,
    COUNT(*) FILTER (WHERE status IN (2, 3))::bigint AS active_course_count,
    COALESCE((SELECT SUM(p.duration_sec)::bigint FROM lesson_progress p WHERE p.tenant_id = $1), 0)::bigint AS learning_duration_sec
FROM course c
WHERE c.tenant_id = $1 AND c.deleted_at IS NULL;

-- name: CreateCourseGradeExportRequest :one
INSERT INTO course_grade_export_request (transfer_task_id, tenant_id, account_id, course_id, next_check_at, created_at, updated_at)
VALUES ($1, $2, $3, $4, now(), now(), now())
RETURNING transfer_task_id, tenant_id, account_id, course_id, next_check_at, created_at, updated_at;

-- name: ListDueCourseGradeExportRequests :many
SELECT transfer_task_id, tenant_id, account_id, course_id, next_check_at, created_at, updated_at
FROM course_grade_export_request
WHERE next_check_at <= $1
ORDER BY next_check_at ASC, created_at ASC
LIMIT $2;

-- name: SetCourseGradeExportRequestNextCheck :one
UPDATE course_grade_export_request
SET next_check_at = $3, updated_at = now()
WHERE transfer_task_id = $1 AND tenant_id = $2
RETURNING transfer_task_id, tenant_id, account_id, course_id, next_check_at, created_at, updated_at;

-- name: DeleteCourseGradeExportRequest :exec
DELETE FROM course_grade_export_request
WHERE transfer_task_id = $1 AND tenant_id = $2;

-- name: UpsertCourseExperimentSource :exec
-- 来源修订按定义单调递增；乱序得分事件不能恢复已下架或改绑的来源。
INSERT INTO course_experiment_source (tenant_id, experiment_id, course_id, title, max_score, available, source_revision)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (tenant_id, experiment_id) DO UPDATE SET course_id = EXCLUDED.course_id, title = EXCLUDED.title,
    max_score = EXCLUDED.max_score, available = EXCLUDED.available, source_revision = EXCLUDED.source_revision
WHERE EXCLUDED.source_revision > course_experiment_source.source_revision;

-- name: UpsertCourseExperimentScore :exec
INSERT INTO course_experiment_score (tenant_id, experiment_id, instance_id, student_id, score, max_score, score_revision, pending)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (tenant_id, instance_id, student_id) DO UPDATE SET score = EXCLUDED.score, max_score = EXCLUDED.max_score, score_revision = EXCLUDED.score_revision, pending = EXCLUDED.pending
WHERE course_experiment_score.experiment_id = EXCLUDED.experiment_id AND EXCLUDED.score_revision > course_experiment_score.score_revision;

-- name: GetCourseExperimentScoreRevision :one
SELECT COALESCE(MAX(score_revision), 0)::bigint FROM course_experiment_score WHERE tenant_id = $1 AND instance_id = $2;

-- name: DeleteCourseExperimentScoresBeforeRevision :exec
DELETE FROM course_experiment_score WHERE tenant_id = $1 AND instance_id = $2 AND score_revision < $3;

-- name: ListCourseGradeSources :many
-- 三类来源共用真实对象；作业与考试复用同一提交执行路径。
WITH assignment_sources AS (
    SELECT a.id, a.title, sum(i.score)::float8 AS max_score
    FROM assignment a JOIN assignment_item i ON i.tenant_id = a.tenant_id AND i.assignment_id = a.id
    WHERE a.tenant_id = $1 AND a.course_id = $2 AND a.status = 2 AND a.deleted_at IS NULL
    GROUP BY a.id, a.title HAVING sum(i.score) > 0
)
SELECT 1::smallint AS source_type, a.id AS source_id, a.title, a.max_score FROM assignment_sources a
UNION ALL SELECT 3::smallint, a.id, a.title, a.max_score FROM assignment_sources a
UNION ALL SELECT 2::smallint, e.experiment_id, e.title, e.max_score FROM course_experiment_source e
WHERE e.tenant_id = $1 AND e.course_id = $2 AND e.available AND e.max_score > 0
ORDER BY source_type, title, source_id;

-- name: ListAssignmentGradeSourceScores :many
-- 每名学生取已出分提交的最高分，待评分提交阻断计算，未提交才计零。
SELECT student_id, MAX(final_score)::float8 AS score, bool_or(status <> 3) AS pending
FROM submission WHERE tenant_id = $1 AND assignment_id = $2 GROUP BY student_id ORDER BY student_id;

-- name: ListExperimentGradeSourceScores :many
SELECT student_id, COALESCE(MAX(score * 100.0 / NULLIF(max_score, 0)) FILTER (WHERE NOT pending), 0)::float8 AS score, bool_or(pending)::boolean AS pending
FROM course_experiment_score WHERE tenant_id = $1 AND experiment_id = $2 GROUP BY student_id ORDER BY student_id;
