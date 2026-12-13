-- name: CreateLevelConfig :one
INSERT INTO grade_level_config (id, tenant_id, name, mapping, fail_count, min_gpa, is_default)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id, tenant_id, name, mapping, fail_count, min_gpa, is_default;

-- name: ListLevelConfigs :many
SELECT id, tenant_id, name, mapping, fail_count, min_gpa, is_default
FROM grade_level_config
ORDER BY is_default DESC, name ASC, id ASC;

-- name: GetDefaultLevelConfig :one
SELECT id, tenant_id, name, mapping, fail_count, min_gpa, is_default
FROM grade_level_config
WHERE is_default = true
LIMIT 1;

-- name: LockGradeConfigScope :exec
SELECT pg_advisory_xact_lock(sqlc.arg(lock_key)::bigint);

-- name: ClearDefaultLevelConfigs :exec
UPDATE grade_level_config
SET is_default = false
WHERE is_default = true;

-- name: UpdateLevelConfig :one
UPDATE grade_level_config
SET name = $2, mapping = $3, fail_count = $4, min_gpa = $5, is_default = $6
WHERE id = $1
RETURNING id, tenant_id, name, mapping, fail_count, min_gpa, is_default;

-- name: UpdateDefaultWarningRules :one
UPDATE grade_level_config
SET fail_count = $1, min_gpa = $2
WHERE is_default = true
RETURNING fail_count, min_gpa;

-- name: CreateSemester :one
INSERT INTO semester (id, tenant_id, name, date_range, is_current)
VALUES (sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(name),
        daterange(sqlc.arg(start_date)::date, sqlc.arg(end_date)::date, '[]'), sqlc.arg(is_current))
RETURNING id, tenant_id, name, lower(date_range)::date AS start_date,
          (upper(date_range) - 1)::date AS end_date, is_current;

-- name: ListSemesters :many
SELECT id, tenant_id, name, lower(date_range)::date AS start_date,
       (upper(date_range) - 1)::date AS end_date, is_current
FROM semester
ORDER BY lower(date_range) DESC;

-- name: GetCurrentSemester :one
SELECT id, tenant_id, name, lower(date_range)::date AS start_date,
       (upper(date_range) - 1)::date AS end_date, is_current
FROM semester
WHERE is_current = true
LIMIT 1;

-- name: ClearCurrentSemesters :exec
UPDATE semester SET is_current = false WHERE is_current = true;

-- name: LockGradeCourseScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('grade.course:' || $1::bigint::text || ':' || $2::bigint::text, 0));

-- name: LockGradeStudentScope :exec
SELECT pg_advisory_xact_lock(hashtextextended('grade.student:' || $1::bigint::text || ':' || $2::bigint::text, 0));

-- name: ApplyGradeEventRevision :one
INSERT INTO grade_update_cursor (tenant_id, course_id, student_id, revision)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, course_id, student_id) DO UPDATE
SET revision = EXCLUDED.revision
WHERE grade_update_cursor.revision < EXCLUDED.revision
RETURNING revision;

-- name: GetLatestGradeLockOutboxByCourse :one
SELECT revision, tenant_id, review_id, course_id, locked, reason, trace_id, status, retry_count, last_error, created_at, failed_at, lease_token, lease_until
FROM grade_lock_outbox WHERE course_id = $1 ORDER BY revision DESC LIMIT 1;

-- name: HasAcceptedAppealsByCourse :one
SELECT EXISTS (SELECT 1 FROM grade_appeal WHERE course_id = $1 AND status = 2)::boolean;

-- name: ListGradePublications :many
SELECT o.course_id, COALESCE(r.semester_id, 0)::bigint AS semester_id,
       COALESCE(o.locked AND r.status = 2, false)::boolean AS published
FROM (SELECT DISTINCT ON (course_id) tenant_id, course_id, review_id, revision, locked
      FROM grade_lock_outbox ORDER BY course_id, revision DESC) o
JOIN grade_review r ON r.tenant_id = o.tenant_id AND r.id = o.review_id
ORDER BY o.course_id;

-- name: AcceptGradeAppeal :one
UPDATE grade_appeal
SET status = 2, handler_id = $2, result_comment = $3, handled_at = now(), unlock_revision = $4
WHERE grade_appeal.id = $1 AND grade_appeal.status = 1 AND $4::bigint > 0
  AND EXISTS (SELECT 1 FROM grade_lock_outbox o WHERE o.revision = $4 AND o.tenant_id = grade_appeal.tenant_id AND o.course_id = grade_appeal.course_id AND NOT o.locked)
RETURNING grade_appeal.id, grade_appeal.tenant_id, grade_appeal.student_id, grade_appeal.course_id, grade_appeal.reason, grade_appeal.status, grade_appeal.handler_id, grade_appeal.result_comment, grade_appeal.created_at, grade_appeal.handled_at, grade_appeal.unlock_revision;

-- name: CreateGradeReview :one
INSERT INTO grade_review (id, tenant_id, course_id, semester_id, submitter_id, status, comment, submitted_at)
VALUES ($1, $2, $3, $4, $5, 1, $6, now())
RETURNING id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at;

-- name: GetGradeReview :one
SELECT id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at
FROM grade_review
WHERE id = $1;

-- name: GetLatestApprovedReviewByCourse :one
SELECT id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at
FROM grade_review
WHERE course_id = $1 AND status = 2
ORDER BY reviewed_at DESC
LIMIT 1;

-- name: GetLatestReviewByCourse :one
SELECT id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at
FROM grade_review
WHERE course_id = $1
ORDER BY reviewed_at DESC NULLS LAST, submitted_at DESC
LIMIT 1;

-- name: ListAcceptedAppealsByCourseStudent :many
SELECT id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, created_at, handled_at, unlock_revision
FROM grade_appeal
WHERE course_id = $1 AND student_id = $2 AND status = 2
ORDER BY created_at DESC;

-- name: ListGradeReviews :many
SELECT id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at
FROM grade_review
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_locked)::smallint = 0 OR (status = 2) = (sqlc.arg(is_locked)::smallint = 1))
  AND (sqlc.arg(semester_id)::bigint = 0 OR semester_id = sqlc.arg(semester_id)::bigint)
ORDER BY submitted_at DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountGradeReviewsByStatus :many
-- 成绩审核队列的状态分段计数:套用锁定筛选,不套用状态筛选。
SELECT status, count(*)::bigint AS count
FROM grade_review
WHERE (sqlc.arg(is_locked)::smallint = 0 OR (status = 2) = (sqlc.arg(is_locked)::smallint = 1))
  AND (sqlc.arg(semester_id)::bigint = 0 OR semester_id = sqlc.arg(semester_id)::bigint)
GROUP BY status;

-- name: CountGradeReviews :one
SELECT count(*)::bigint
FROM grade_review
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(is_locked)::smallint = 0 OR (status = 2) = (sqlc.arg(is_locked)::smallint = 1))
  AND (sqlc.arg(semester_id)::bigint = 0 OR semester_id = sqlc.arg(semester_id)::bigint);

-- name: ListOwnGradeReviews :many
SELECT id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at
FROM grade_review
WHERE submitter_id = sqlc.arg(submitter_id)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
ORDER BY submitted_at DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountOwnGradeReviews :one
SELECT count(*)::bigint
FROM grade_review
WHERE submitter_id = sqlc.arg(submitter_id)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint);

-- name: ApproveGradeReview :one
UPDATE grade_review
SET status = 2, reviewer_id = $2, semester_id = $3, comment = $4, reviewed_at = now()
WHERE id = $1 AND status = 1
RETURNING id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at;

-- name: RejectGradeReview :one
UPDATE grade_review
SET status = 3, reviewer_id = $2, comment = $3, reviewed_at = now()
WHERE id = $1 AND status = 1
RETURNING id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at;

-- name: UnlockGradeReview :one
UPDATE grade_review
SET status = 1, reviewer_id = $2, comment = $3, reviewed_at = now()
WHERE id = $1 AND status = 2
RETURNING id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at;

-- name: RelockGradeReview :one
UPDATE grade_review
SET status = 2, reviewer_id = $2, comment = $3, reviewed_at = now()
WHERE id = $1 AND status = 1
RETURNING id, tenant_id, course_id, semester_id, submitter_id, reviewer_id, status, comment, submitted_at, reviewed_at;

-- name: CreateGradeLockOutbox :one
INSERT INTO grade_lock_outbox (tenant_id, review_id, course_id, locked, reason, trace_id, status, retry_count, last_error, created_at, failed_at, lease_token, lease_until)
VALUES (sqlc.arg(tenant_id), sqlc.arg(review_id), sqlc.arg(course_id), sqlc.arg(locked), sqlc.arg(reason), sqlc.arg(trace_id), 1, 0, NULL, now(), NULL, '', NULL)
RETURNING revision, tenant_id, review_id, course_id, locked, reason, trace_id, status, retry_count, last_error, created_at, failed_at, lease_token, lease_until;

-- name: ClaimPendingGradeLockOutbox :many
WITH exhausted AS (
    UPDATE grade_lock_outbox AS expired
    SET status = 4, last_error = 'grade lock lease expired after retry limit', failed_at = now(), lease_token = '', lease_until = NULL
    WHERE expired.status = 2 AND expired.lease_until <= @stale_before::timestamptz AND expired.retry_count >= @max_attempts
    RETURNING expired.revision
), candidates AS (
    SELECT o.revision
    FROM grade_lock_outbox o
    WHERE (o.status IN (1, 4) OR (o.status = 2 AND o.lease_until <= @stale_before::timestamptz))
      AND o.retry_count < @max_attempts
    ORDER BY o.created_at ASC, o.revision ASC
    LIMIT @page_limit
    FOR UPDATE SKIP LOCKED
)
UPDATE grade_lock_outbox AS outbox
SET status = 2, retry_count = outbox.retry_count + 1, failed_at = NULL, lease_token = @lease_token, lease_until = @lease_until::timestamptz
FROM candidates
WHERE outbox.revision = candidates.revision
RETURNING outbox.revision, outbox.tenant_id, outbox.review_id, outbox.course_id, outbox.locked, outbox.reason, outbox.trace_id, outbox.status, outbox.retry_count, outbox.last_error, outbox.created_at, outbox.failed_at, outbox.lease_token, outbox.lease_until;

-- name: RequeueExhaustedGradeLockOutbox :execrows
UPDATE grade_lock_outbox
SET status = 1,
    retry_count = 0,
    last_error = NULL,
    failed_at = NULL,
    lease_token = '',
    lease_until = NULL
WHERE status = 4
  AND failed_at <= now() - ($1::bigint * interval '1 second');

-- name: MarkGradeLockOutboxPublished :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.revision, owned.lease_until
    FROM grade_lock_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.revision = sqlc.arg(revision) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE grade_lock_outbox AS t
SET status = 3, last_error = NULL, failed_at = NULL, lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.revision = l.revision AND l.lease_until > clock_timestamp()
RETURNING t.revision, t.tenant_id, t.review_id, t.course_id, t.locked, t.reason, t.trace_id, t.status, t.retry_count, t.last_error, t.created_at, t.failed_at, t.lease_token, t.lease_until;

-- name: MarkGradeLockOutboxFailed :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.revision, owned.lease_until
    FROM grade_lock_outbox AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.revision = sqlc.arg(revision) AND owned.status = 2 AND owned.lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE grade_lock_outbox AS t
SET status = 4, last_error = sqlc.arg(last_error), failed_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.revision = l.revision AND l.lease_until > clock_timestamp()
RETURNING t.revision, t.tenant_id, t.review_id, t.course_id, t.locked, t.reason, t.trace_id, t.status, t.retry_count, t.last_error, t.created_at, t.failed_at, t.lease_token, t.lease_until;

-- name: CreateGradeAppeal :one
INSERT INTO grade_appeal (id, tenant_id, student_id, course_id, reason, status, created_at)
VALUES ($1, $2, $3, $4, $5, 1, now())
RETURNING id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, created_at, handled_at, unlock_revision;

-- name: HasOpenGradeAppeal :one
SELECT EXISTS (
    SELECT 1
    FROM grade_appeal
    WHERE course_id = $1 AND student_id = $2 AND status IN (1, 2)
)::boolean;

-- name: GetGradeAppeal :one
SELECT id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, created_at, handled_at, unlock_revision
FROM grade_appeal
WHERE id = $1;

-- name: ListGradeAppeals :many
SELECT id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, created_at, handled_at, unlock_revision
FROM grade_appeal
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(all_courses)::boolean OR course_id = ANY(sqlc.arg(course_ids)::bigint[]))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountGradeAppealsByStatus :many
-- 申诉列表的状态分段计数:范围与列表一致(学生只数本人,教师按任教课程,校管全校),不套用状态筛选。
SELECT status, count(*)::bigint AS count
FROM grade_appeal
WHERE (sqlc.arg(student_id)::bigint = 0 OR student_id = sqlc.arg(student_id)::bigint)
  AND (sqlc.arg(student_id)::bigint <> 0 OR sqlc.arg(all_courses)::boolean OR course_id = ANY(sqlc.arg(course_ids)::bigint[]))
GROUP BY status;

-- name: CountGradeAppeals :one
SELECT count(*)::bigint
FROM grade_appeal
WHERE (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(all_courses)::boolean OR course_id = ANY(sqlc.arg(course_ids)::bigint[]));

-- name: ListStudentGradeAppeals :many
-- 学生本人的申诉:成绩中心按课程显示处理状态与处理意见;student_id 由服务端填会话账号。
SELECT id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, created_at, handled_at, unlock_revision
FROM grade_appeal
WHERE student_id = sqlc.arg(student_id)::bigint
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountStudentGradeAppeals :one
SELECT count(*)::bigint
FROM grade_appeal
WHERE student_id = sqlc.arg(student_id)::bigint
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint);

-- name: UpdateGradeAppealStatus :one
UPDATE grade_appeal
SET status = sqlc.arg(to_status)::smallint,
    handler_id = sqlc.arg(handler_id)::bigint,
    result_comment = sqlc.arg(result_comment)::text,
    handled_at = now()
WHERE id = sqlc.arg(id)::bigint AND status = sqlc.arg(from_status)::smallint
RETURNING id, tenant_id, student_id, course_id, reason, status, handler_id, result_comment, created_at, handled_at, unlock_revision;

-- name: CreateAcademicWarning :one
INSERT INTO academic_warning (tenant_id, student_id, semester_id, type, failed_count, gpa, status, created_at, notify_trace_id)
VALUES ($1, $2, $3, $4, $5, $6, 1, now(), $7)
ON CONFLICT (tenant_id, student_id, semester_id, type) DO NOTHING
RETURNING tenant_id, student_id, semester_id, type, failed_count, gpa, status, created_at, notify_trace_id, notify_status, notify_attempts, notify_lease_token, notify_lease_until, notify_next_attempt_at, notify_last_error;

-- name: UpdateAcademicWarningMetrics :one
UPDATE academic_warning SET failed_count = $5, gpa = $6
WHERE tenant_id = $1 AND student_id = $2 AND semester_id = $3 AND type = $4
RETURNING tenant_id, student_id, semester_id, type, failed_count, gpa, status, created_at, notify_trace_id, notify_status, notify_attempts, notify_lease_token, notify_lease_until, notify_next_attempt_at, notify_last_error;

-- name: ListAcademicWarnings :many
SELECT tenant_id, student_id, semester_id, type, failed_count, gpa, status, created_at, notify_trace_id, notify_status, notify_attempts, notify_lease_token, notify_lease_until, notify_next_attempt_at, notify_last_error
FROM academic_warning
WHERE (sqlc.arg(student_id)::bigint = 0 OR student_id = sqlc.arg(student_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(semester_id)::bigint = 0 OR semester_id = sqlc.arg(semester_id)::bigint)
ORDER BY created_at DESC, student_id, semester_id, type
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountAcademicWarningsByStatus :many
-- 学业预警的状态分段计数:套用学生筛选,不套用状态筛选。
SELECT status, count(*)::bigint AS count
FROM academic_warning
WHERE (sqlc.arg(student_id)::bigint = 0 OR student_id = sqlc.arg(student_id)::bigint)
  AND (sqlc.arg(semester_id)::bigint = 0 OR semester_id = sqlc.arg(semester_id)::bigint)
GROUP BY status;

-- name: CountAcademicWarnings :one
SELECT count(*)::bigint
FROM academic_warning
WHERE (sqlc.arg(student_id)::bigint = 0 OR student_id = sqlc.arg(student_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(semester_id)::bigint = 0 OR semester_id = sqlc.arg(semester_id)::bigint);

-- name: AckAcademicWarning :one
UPDATE academic_warning
SET status = 2
WHERE tenant_id = $1 AND student_id = $2 AND semester_id = $3 AND type = $4
RETURNING tenant_id, student_id, semester_id, type, failed_count, gpa, status, created_at, notify_trace_id, notify_status, notify_attempts, notify_lease_token, notify_lease_until, notify_next_attempt_at, notify_last_error;

-- name: CreateTranscriptRecord :one
INSERT INTO transcript_record (id, tenant_id, student_id, semester_id, pdf_ref, generated_at)
VALUES ($1, $2, $3, $4, $5, now())
RETURNING id, tenant_id, student_id, semester_id, pdf_ref, generated_at;

-- name: GetTranscriptRecord :one
SELECT id, tenant_id, student_id, semester_id, pdf_ref, generated_at
FROM transcript_record
WHERE id = $1;

-- name: ClaimGradeWarningNotifications :many
WITH candidates AS (
 SELECT tenant_id, student_id, semester_id, type FROM academic_warning
 WHERE (notify_status IN (1,4) AND notify_next_attempt_at <= sqlc.arg(now_at)::timestamptz)
    OR (notify_status = 2 AND notify_lease_until <= sqlc.arg(now_at)::timestamptz)
 ORDER BY created_at, tenant_id, student_id, semester_id, type
 LIMIT sqlc.arg(page_limit)::int FOR UPDATE SKIP LOCKED
)
UPDATE academic_warning AS w
SET notify_status=2, notify_attempts=w.notify_attempts+1,
    notify_lease_token=sqlc.arg(lease_token), notify_lease_until=sqlc.arg(lease_until)::timestamptz
FROM candidates
WHERE (w.tenant_id, w.student_id, w.semester_id, w.type) =
      (candidates.tenant_id, candidates.student_id, candidates.semester_id, candidates.type)
RETURNING w.tenant_id, w.student_id, w.semester_id, w.type, w.created_at, w.notify_trace_id,
          w.notify_lease_token, w.gpa::text AS gpa_text;

-- name: MarkGradeWarningNotificationPublished :execrows
UPDATE academic_warning
SET notify_status=3, notify_last_error=NULL, notify_lease_token='', notify_lease_until=NULL
WHERE tenant_id=$1 AND student_id=$2 AND semester_id=$3 AND type=$4
  AND notify_status=2 AND notify_lease_token=$5 AND notify_lease_until > clock_timestamp();

-- name: MarkGradeWarningNotificationFailed :execrows
UPDATE academic_warning
SET notify_status=4, notify_last_error=$6, notify_lease_token='', notify_lease_until=NULL,
    notify_next_attempt_at=sqlc.arg(next_at)::timestamptz
WHERE tenant_id=$1 AND student_id=$2 AND semester_id=$3 AND type=$4
  AND notify_status=2 AND notify_lease_token=$5 AND notify_lease_until > clock_timestamp();

-- name: CountCurrentUnackedWarnings :one
SELECT count(*)::bigint FROM academic_warning w
JOIN semester s ON s.id=w.semester_id AND s.tenant_id=w.tenant_id
WHERE s.is_current AND w.status=1;
