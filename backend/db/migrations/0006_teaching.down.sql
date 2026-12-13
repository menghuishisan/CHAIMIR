DROP VIEW IF EXISTS submission_projection;
DROP POLICY IF EXISTS course_experiment_score_tenant_rls ON course_experiment_score;
DROP POLICY IF EXISTS course_experiment_source_tenant_rls ON course_experiment_source;
DROP TABLE IF EXISTS course_experiment_score;
DROP TABLE IF EXISTS course_experiment_source;
DROP POLICY IF EXISTS teaching_grade_event_outbox_tenant_rls ON teaching_grade_event_outbox;
DROP POLICY IF EXISTS course_grade_tenant_rls ON course_grade;
DROP POLICY IF EXISTS announcement_tenant_rls ON announcement;
DROP POLICY IF EXISTS discussion_post_tenant_rls ON discussion_post;
DROP POLICY IF EXISTS lesson_progress_tenant_rls ON lesson_progress;
DROP POLICY IF EXISTS submission_draft_tenant_rls ON submission_draft;
DROP POLICY IF EXISTS submission_judge_outbox_tenant_rls ON submission_judge_outbox;
DROP POLICY IF EXISTS submission_tenant_rls ON submission;
DROP POLICY IF EXISTS assignment_item_tenant_rls ON assignment_item;
DROP POLICY IF EXISTS assignment_tenant_rls ON assignment;
DROP POLICY IF EXISTS course_member_tenant_rls ON course_member;
DROP POLICY IF EXISTS lesson_tenant_rls ON lesson;
DROP POLICY IF EXISTS chapter_tenant_rls ON chapter;
DROP POLICY IF EXISTS course_tenant_rls ON course;
DROP POLICY IF EXISTS semester_tenant_rls ON semester;

DROP TABLE IF EXISTS teaching_grade_event_outbox;
DROP TABLE IF EXISTS course_grade;
DROP TABLE IF EXISTS announcement;
DROP TABLE IF EXISTS discussion_post;
DROP TABLE IF EXISTS lesson_progress;
DROP TABLE IF EXISTS submission_draft;
DROP TABLE IF EXISTS submission_judge_outbox;
DROP TABLE IF EXISTS submission;
DROP TABLE IF EXISTS assignment_item;
DROP TABLE IF EXISTS assignment;
DROP TABLE IF EXISTS course_member;
DROP TABLE IF EXISTS lesson;
DROP TABLE IF EXISTS chapter;
DROP TABLE IF EXISTS course;
DROP TABLE IF EXISTS semester;

DROP FUNCTION IF EXISTS enforce_course_grades_writable();
DROP FUNCTION IF EXISTS prevent_published_assignment_due_change();
DROP FUNCTION IF EXISTS enforce_assignment_items_editable();

DROP FUNCTION IF EXISTS enforce_course_weight_write();
DROP FUNCTION IF EXISTS valid_course_grade_weights(JSONB);
DROP FUNCTION IF EXISTS valid_course_schedule(JSONB);
DROP FUNCTION IF EXISTS semester_name(BIGINT, BIGINT);
DROP EXTENSION IF EXISTS btree_gist;

DROP FUNCTION IF EXISTS prevent_submission_identity_change();
