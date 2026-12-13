CREATE EXTENSION IF NOT EXISTS btree_gist;

-- 学期是课程与成绩审核共同依赖的租户级事实，先于课程建立，避免课程重复保存学期名称。
CREATE TABLE IF NOT EXISTS semester (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    name VARCHAR(64) NOT NULL,
    date_range DATERANGE NOT NULL,
    is_current BOOLEAN NOT NULL DEFAULT false,
    CONSTRAINT chk_semester_date_range_finite CHECK (
        NOT isempty(date_range) AND NOT lower_inf(date_range) AND NOT upper_inf(date_range)
        AND isfinite(lower(date_range)) AND isfinite(upper(date_range))
   ),
    CONSTRAINT ex_semester_tenant_date_range EXCLUDE USING gist
        (tenant_id WITH =, date_range WITH &&),
    UNIQUE (tenant_id, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_semester_name ON semester(tenant_id, name);
CREATE UNIQUE INDEX IF NOT EXISTS uk_semester_current ON semester(tenant_id) WHERE is_current;

CREATE FUNCTION semester_name(p_tenant_id BIGINT, p_semester_id BIGINT)
RETURNS VARCHAR(64)
LANGUAGE SQL
STABLE
AS $$
    SELECT name FROM semester WHERE tenant_id = p_tenant_id AND id = p_semester_id
$$;

CREATE FUNCTION valid_course_grade_weights(config JSONB) RETURNS BOOLEAN
LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
DECLARE
    item JSONB;
    source_key TEXT;
    source_keys TEXT[] := '{}';
    percentage NUMERIC;
    total NUMERIC := 0;
BEGIN
    IF config IS NULL OR jsonb_typeof(config) <> 'array' THEN RETURN false; END IF;
    IF config = '[]'::jsonb THEN RETURN true; END IF;
    FOR item IN SELECT value FROM jsonb_array_elements(config) LOOP
        IF jsonb_typeof(item) <> 'object'
           OR NOT (item ?& ARRAY['source_type', 'source_ref', 'weight'])
           OR item - ARRAY['source_type', 'source_ref', 'weight'] <> '{}'::jsonb
           OR item->'source_type' NOT IN ('1'::jsonb, '2'::jsonb, '3'::jsonb)
           OR jsonb_typeof(item->'source_ref') <> 'string'
           OR (item->>'source_ref') !~ '^[1-9][0-9]{0,18}$'
           OR jsonb_typeof(item->'weight') <> 'number' THEN
            RETURN false;
        END IF;
        IF (item->>'source_ref')::numeric > 9223372036854775807 THEN RETURN false; END IF;
        percentage := (item->>'weight')::numeric;
        IF percentage <= 0 OR percentage > 100 OR percentage * 100 <> trunc(percentage * 100) THEN
            RETURN false;
        END IF;
        source_key := CASE WHEN item->'source_type' = '2'::jsonb THEN 'experiment:' ELSE 'assignment:' END || (item->>'source_ref');
        IF source_key = ANY(source_keys) THEN RETURN false; END IF;
        source_keys := array_append(source_keys, source_key);
        total := total + percentage;
    END LOOP;
    RETURN total = 100;
END;
$$;

CREATE FUNCTION valid_course_schedule(schedule JSONB) RETURNS BOOLEAN
LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE
SET search_path = pg_catalog
AS $$
DECLARE slot JSONB;
BEGIN
    IF schedule IS NULL OR jsonb_typeof(schedule) <> 'array' THEN RETURN false; END IF;
    FOR slot IN SELECT value FROM jsonb_array_elements(schedule) LOOP
        IF jsonb_typeof(slot) <> 'object'
           OR NOT (slot ?& ARRAY['weekday','period'])
           OR slot - ARRAY['weekday','period','room'] <> '{}'::jsonb
           OR slot->'weekday' NOT IN ('1'::jsonb,'2'::jsonb,'3'::jsonb,'4'::jsonb,'5'::jsonb,'6'::jsonb,'7'::jsonb)
           OR jsonb_typeof(slot->'period') <> 'string'
           OR length(btrim(slot->>'period')) NOT BETWEEN 1 AND 64
           OR (slot ? 'room' AND (jsonb_typeof(slot->'room') <> 'string' OR length(slot->>'room') > 128)) THEN
            RETURN false;
        END IF;
    END LOOP;
    RETURN true;
END;
$$;

CREATE TABLE IF NOT EXISTS course (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    teacher_id BIGINT NOT NULL,
    name VARCHAR(255) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    type SMALLINT NOT NULL CHECK (type IN (1, 2, 3, 4)),
    difficulty SMALLINT NOT NULL CHECK (difficulty IN (1, 2, 3, 4)),
    cover_ref VARCHAR(255),
    semester_id BIGINT NOT NULL,
    credits NUMERIC NOT NULL CHECK (credits BETWEEN 0 AND 99),
    grades_locked BOOLEAN NOT NULL DEFAULT false,
    grade_lock_revision BIGINT NOT NULL DEFAULT 0 CHECK (grade_lock_revision >= 0),
    grade_weights JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (valid_course_grade_weights(grade_weights)),
    schedule JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (valid_course_schedule(schedule)),
    start_at TIMESTAMPTZ NOT NULL,
    end_at TIMESTAMPTZ NOT NULL,
    invite_code VARCHAR(16) NOT NULL,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5)),
    ended_event_pending_at TIMESTAMPTZ,
    visibility SMALLINT NOT NULL CHECK (visibility IN (1, 2)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, teacher_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, semester_id) REFERENCES semester(tenant_id, id),
    CHECK (ended_event_pending_at IS NULL OR status IN (4, 5))
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_course_invite_code_active ON course(invite_code);
CREATE INDEX IF NOT EXISTS idx_course_pending_end_event ON course(ended_event_pending_at, id)
WHERE ended_event_pending_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS chapter (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    title VARCHAR(255) NOT NULL,
    sort INT NOT NULL DEFAULT 0,
    is_deleted BOOLEAN NOT NULL DEFAULT false,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, course_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS lesson (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    chapter_id BIGINT NOT NULL,
    title VARCHAR(255) NOT NULL,
    content_type SMALLINT NOT NULL CHECK (content_type IN (1, 2, 3, 4, 5)),
    content_ref JSONB NOT NULL DEFAULT '{}'::jsonb,
    sort INT NOT NULL DEFAULT 0,
    is_deleted BOOLEAN NOT NULL DEFAULT false,
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, chapter_id) REFERENCES chapter(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS course_member (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    review_rating SMALLINT,
    review_comment TEXT,
    reviewed_at TIMESTAMPTZ,
    CONSTRAINT chk_course_member_review CHECK (
        (review_rating IS NULL AND review_comment IS NULL AND reviewed_at IS NULL)
        OR (review_rating IS NOT NULL AND review_rating BETWEEN 1 AND 5 AND reviewed_at IS NOT NULL)
   ),
    joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    join_mode SMALLINT NOT NULL CHECK (join_mode IN (1, 2)),
    PRIMARY KEY (tenant_id, course_id, student_id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS assignment (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    title VARCHAR(255) NOT NULL,
    chapter_id BIGINT,
    due_at TIMESTAMPTZ NOT NULL,
    max_attempts INT NOT NULL CHECK (max_attempts > 0),
    late_policy SMALLINT NOT NULL CHECK (late_policy IN (1, 2, 3)),
    late_penalty_kind SMALLINT NULL,
    late_penalty_value NUMERIC NULL,
    CONSTRAINT chk_assignment_late_penalty CHECK (
        (late_policy <> 2 AND late_penalty_kind IS NULL AND late_penalty_value IS NULL)
        OR (late_policy = 2 AND late_penalty_kind IS NOT NULL AND late_penalty_value IS NOT NULL AND (
            (late_penalty_kind = 1 AND late_penalty_value BETWEEN 0 AND 2147483647)
            OR (late_penalty_kind = 2 AND late_penalty_value BETWEEN 0 AND 100)
        ))
    ),
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, course_id, chapter_id) REFERENCES chapter(tenant_id, course_id, id)
);

CREATE FUNCTION prevent_published_assignment_due_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status = 2 AND (NEW.status IS DISTINCT FROM OLD.status
        OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id OR NEW.course_id IS DISTINCT FROM OLD.course_id
        OR NEW.due_at IS DISTINCT FROM OLD.due_at
        OR NEW.late_policy IS DISTINCT FROM OLD.late_policy OR NEW.late_penalty_kind IS DISTINCT FROM OLD.late_penalty_kind
        OR NEW.late_penalty_value IS DISTINCT FROM OLD.late_penalty_value) THEN
        RAISE EXCEPTION 'published assignment grading rules are immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER assignment_due_time_immutable
BEFORE UPDATE OF status, tenant_id, course_id, due_at, late_policy, late_penalty_kind, late_penalty_value ON assignment
FOR EACH ROW EXECUTE FUNCTION prevent_published_assignment_due_change();

CREATE TABLE IF NOT EXISTS assignment_item (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    assignment_id BIGINT NOT NULL,
    item_id BIGINT NOT NULL,
    score INT NOT NULL CHECK (score > 0),
    seq INT NOT NULL CHECK (seq > 0),
    PRIMARY KEY (tenant_id, assignment_id, seq),
    FOREIGN KEY (tenant_id, assignment_id) REFERENCES assignment(tenant_id, id),
    FOREIGN KEY (tenant_id, item_id) REFERENCES content_item(tenant_id, id)
);

CREATE FUNCTION enforce_assignment_items_editable() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    target_tenant BIGINT;
    target_assignment BIGINT;
    parent_status SMALLINT;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW IS NOT DISTINCT FROM OLD THEN RETURN NEW; END IF;
        IF (NEW.tenant_id, NEW.assignment_id) IS DISTINCT FROM (OLD.tenant_id, OLD.assignment_id) THEN
            RAISE EXCEPTION 'assignment item ownership is immutable' USING ERRCODE = '23514';
        END IF;
    END IF;
    IF TG_OP = 'DELETE' THEN
        target_tenant := OLD.tenant_id;
        target_assignment := OLD.assignment_id;
    ELSE
        target_tenant := NEW.tenant_id;
        target_assignment := NEW.assignment_id;
    END IF;
    SELECT a.status INTO parent_status FROM assignment a
    WHERE a.tenant_id = target_tenant AND a.id = target_assignment FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'assignment item parent unavailable' USING ERRCODE = '23503';
    END IF;
    IF parent_status <> 1 THEN
        RAISE EXCEPTION 'published assignment items are immutable' USING ERRCODE = '23514';
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER assignment_items_editable
AFTER INSERT OR UPDATE OR DELETE ON assignment_item
FOR EACH ROW EXECUTE FUNCTION enforce_assignment_items_editable();

CREATE TABLE IF NOT EXISTS submission (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    assignment_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    attempt_no INT NOT NULL CHECK (attempt_no > 0),
    content_ref JSONB NOT NULL CHECK (jsonb_typeof(content_ref)='object'
        AND COALESCE(jsonb_typeof(content_ref->'answers')='object',false)
        AND content_ref - 'answers'='{}'::jsonb),
    manual_score INT CHECK (manual_score IS NULL OR manual_score >= 0),
    comment TEXT,
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, id, assignment_id),
    UNIQUE (tenant_id, assignment_id, student_id, attempt_no),
    FOREIGN KEY (tenant_id, assignment_id) REFERENCES assignment(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS submission_judge_outbox (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    submission_id BIGINT NOT NULL,
    assignment_item_seq INT NOT NULL CHECK (assignment_item_seq > 0),
    assignment_id BIGINT NOT NULL,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4)),
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    last_error TEXT,
    score INT CHECK (score IS NULL OR score >= 0),
    completed_at TIMESTAMPTZ,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, submission_id, assignment_item_seq),
    FOREIGN KEY (tenant_id, submission_id, assignment_id) REFERENCES submission(tenant_id, id, assignment_id),
    FOREIGN KEY (tenant_id, assignment_id, assignment_item_seq) REFERENCES assignment_item(tenant_id, assignment_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_submission_judge_outbox_lease ON submission_judge_outbox(status, lease_until) WHERE status = 2;

CREATE INDEX IF NOT EXISTS idx_submission_judge_outbox_due ON submission_judge_outbox(next_attempt_at, submission_id, assignment_item_seq) WHERE status = 1;

CREATE FUNCTION prevent_submission_identity_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(NEW.assignment_id,NEW.student_id,NEW.attempt_no,NEW.content_ref,NEW.submitted_at)
       IS DISTINCT FROM ROW(OLD.assignment_id,OLD.student_id,OLD.attempt_no,OLD.content_ref,OLD.submitted_at) THEN
        RAISE EXCEPTION 'submitted identity and grading input are immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER submission_identity_immutable
BEFORE UPDATE OF assignment_id,student_id,attempt_no,content_ref,submitted_at ON submission
FOR EACH ROW EXECUTE FUNCTION prevent_submission_identity_change();

CREATE VIEW submission_projection WITH (security_invoker = true) AS
SELECT s.id,s.tenant_id,s.assignment_id,s.student_id,s.attempt_no,s.content_ref,
       auto.score AS auto_score,s.manual_score,
       (CASE WHEN raw.auto_pending OR raw.manual_pending THEN NULL::integer
        ELSE GREATEST(raw.total_score - CASE
            WHEN s.submitted_at <= a.due_at OR a.late_policy <> 2 THEN 0
            WHEN a.late_penalty_kind = 1 THEN ceil(a.late_penalty_value)
            ELSE ceil(raw.total_score * a.late_penalty_value / 100)
        END,0)::integer END)::integer AS final_score,
       s.comment, s.submitted_at > a.due_at AS is_late,
       (CASE WHEN raw.auto_pending THEN 1 WHEN raw.manual_pending THEN 2 ELSE 3 END)::smallint AS status,
       s.submitted_at,(items.max_score-auto.max_score)::integer AS manual_max_score
FROM submission s
JOIN assignment a ON a.tenant_id=s.tenant_id AND a.id=s.assignment_id
LEFT JOIN LATERAL (
    SELECT CASE WHEN count(*)>0 AND bool_and(o.completed_at IS NOT NULL AND o.score IS NOT NULL
            AND COALESCE(btrim(o.last_error),'')='' AND o.status<>4)
        THEN sum(o.score)::integer ELSE NULL::integer END AS score,
        COALESCE(sum(ai.score),0)::bigint AS max_score
    FROM submission_judge_outbox o JOIN assignment_item ai ON ai.tenant_id=o.tenant_id AND ai.assignment_id=o.assignment_id AND ai.seq=o.assignment_item_seq
    WHERE o.tenant_id=s.tenant_id AND o.submission_id=s.id
) auto ON true
CROSS JOIN LATERAL (
    SELECT COALESCE(sum(ai.score),0)::bigint AS max_score FROM assignment_item ai
    WHERE ai.tenant_id=s.tenant_id AND ai.assignment_id=s.assignment_id
) items
CROSS JOIN LATERAL (
    SELECT auto.max_score>0 AND auto.score IS NULL AS auto_pending,
        items.max_score>auto.max_score AND s.manual_score IS NULL AS manual_pending,
        (COALESCE(auto.score,0)::bigint+COALESCE(s.manual_score,0)::bigint)::numeric AS total_score
) raw;

CREATE TABLE IF NOT EXISTS submission_draft (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    assignment_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    content JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, assignment_id, student_id),
    FOREIGN KEY (tenant_id, assignment_id) REFERENCES assignment(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS lesson_progress (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    lesson_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3)),
    video_pos INT,
    duration_sec INT NOT NULL DEFAULT 0 CHECK (duration_sec >= 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, lesson_id, student_id),
    FOREIGN KEY (tenant_id, lesson_id) REFERENCES lesson(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS discussion_post (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    parent_id BIGINT,
    author_id BIGINT NOT NULL,
    content TEXT NOT NULL,
    is_pinned BOOLEAN NOT NULL DEFAULT false,
    like_count INT NOT NULL DEFAULT 0 CHECK (like_count >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    is_deleted BOOLEAN NOT NULL DEFAULT false,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, course_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, course_id, parent_id) REFERENCES discussion_post(tenant_id, course_id, id),
    FOREIGN KEY (tenant_id, author_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS announcement (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    title VARCHAR(255) NOT NULL,
    content TEXT NOT NULL,
    is_pinned BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS course_grade (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    auto_total NUMERIC(5,2) NOT NULL DEFAULT 0 CHECK (auto_total BETWEEN 0 AND 100),
    override_total NUMERIC(5,2) CHECK (override_total IS NULL OR override_total BETWEEN 0 AND 100),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, course_id, student_id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

-- 权重与成绩统一锁课程行,保护现有/未来成绩及直接SQL写入口。
CREATE FUNCTION enforce_course_grades_writable() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    target_tenant BIGINT;
    target_course BIGINT;
    locked BOOLEAN;
BEGIN
    IF TG_OP = 'DELETE' THEN
        target_tenant := OLD.tenant_id;
        target_course := OLD.course_id;
    ELSE
        target_tenant := NEW.tenant_id;
        target_course := NEW.course_id;
        IF TG_OP = 'UPDATE' AND (NEW.tenant_id, NEW.course_id) IS DISTINCT FROM (OLD.tenant_id, OLD.course_id) THEN
            RAISE EXCEPTION 'grade course ownership is immutable' USING ERRCODE = '23514';
        END IF;
    END IF;
    SELECT c.grades_locked INTO locked FROM course c
    WHERE c.tenant_id = target_tenant AND c.id = target_course
    FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'grade course unavailable' USING ERRCODE = '23503';
    END IF;
    IF locked THEN
        RAISE EXCEPTION 'course grades are locked' USING ERRCODE = '55000';
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER course_grade_write_guard BEFORE INSERT OR UPDATE OR DELETE ON course_grade
FOR EACH ROW EXECUTE FUNCTION enforce_course_grades_writable();
CREATE FUNCTION enforce_course_weight_write() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.grade_weights IS DISTINCT FROM NEW.grade_weights AND OLD.grades_locked THEN
        RAISE EXCEPTION 'course grades are locked' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER course_weight_write_guard BEFORE UPDATE OF grade_weights ON course
FOR EACH ROW EXECUTE FUNCTION enforce_course_weight_write();

CREATE TABLE IF NOT EXISTS teaching_grade_event_outbox (
    revision BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY CHECK (revision > 0),
    lock_revision BIGINT NOT NULL CHECK (lock_revision >= 0),
    tenant_id BIGINT NOT NULL,
    course_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    trace_id VARCHAR(128) NOT NULL,
    event_updated_at TIMESTAMPTZ NOT NULL,
    status SMALLINT NOT NULL DEFAULT 1,
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error VARCHAR(255),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    CONSTRAINT chk_teaching_grade_event_outbox_status CHECK (status IN (1,2,3,4)),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);
CREATE INDEX IF NOT EXISTS idx_teaching_grade_event_outbox_lease ON teaching_grade_event_outbox(status, lease_until) WHERE status = 2;

CREATE INDEX IF NOT EXISTS idx_course_teacher_status ON course(tenant_id, teacher_id, status);
CREATE INDEX IF NOT EXISTS idx_course_status ON course(tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_chapter_course_sort ON chapter(tenant_id, course_id, sort) WHERE is_deleted = false;
CREATE INDEX IF NOT EXISTS idx_lesson_chapter_sort ON lesson(tenant_id, chapter_id, sort) WHERE is_deleted = false;
CREATE INDEX IF NOT EXISTS idx_course_member_student ON course_member(tenant_id, student_id);
CREATE INDEX IF NOT EXISTS idx_assignment_course ON assignment(tenant_id, course_id, status);
CREATE INDEX IF NOT EXISTS idx_submission_outbox_status ON submission_judge_outbox(tenant_id, next_attempt_at, submission_id, assignment_item_seq) WHERE status = 1;
CREATE INDEX IF NOT EXISTS idx_lesson_progress_student ON lesson_progress(tenant_id, student_id);
CREATE INDEX IF NOT EXISTS idx_discussion_course_parent ON discussion_post(tenant_id, course_id, parent_id) WHERE is_deleted = false;
CREATE INDEX IF NOT EXISTS idx_announcement_course ON announcement(tenant_id, course_id, is_pinned, created_at);
CREATE INDEX IF NOT EXISTS idx_course_grade_student ON course_grade(tenant_id, student_id);
CREATE INDEX IF NOT EXISTS idx_teaching_grade_event_outbox_status ON teaching_grade_event_outbox(status, next_attempt_at ASC, revision ASC);

ALTER TABLE course ENABLE ROW LEVEL SECURITY;
ALTER TABLE course FORCE ROW LEVEL SECURITY;
ALTER TABLE semester ENABLE ROW LEVEL SECURITY;
ALTER TABLE semester FORCE ROW LEVEL SECURITY;
ALTER TABLE chapter ENABLE ROW LEVEL SECURITY;
ALTER TABLE chapter FORCE ROW LEVEL SECURITY;
ALTER TABLE lesson ENABLE ROW LEVEL SECURITY;
ALTER TABLE lesson FORCE ROW LEVEL SECURITY;
ALTER TABLE course_member ENABLE ROW LEVEL SECURITY;
ALTER TABLE course_member FORCE ROW LEVEL SECURITY;
ALTER TABLE assignment ENABLE ROW LEVEL SECURITY;
ALTER TABLE assignment FORCE ROW LEVEL SECURITY;
ALTER TABLE assignment_item ENABLE ROW LEVEL SECURITY;
ALTER TABLE assignment_item FORCE ROW LEVEL SECURITY;
ALTER TABLE submission ENABLE ROW LEVEL SECURITY;
ALTER TABLE submission FORCE ROW LEVEL SECURITY;
ALTER TABLE submission_judge_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE submission_judge_outbox FORCE ROW LEVEL SECURITY;
ALTER TABLE submission_draft ENABLE ROW LEVEL SECURITY;
ALTER TABLE submission_draft FORCE ROW LEVEL SECURITY;
ALTER TABLE lesson_progress ENABLE ROW LEVEL SECURITY;
ALTER TABLE lesson_progress FORCE ROW LEVEL SECURITY;
ALTER TABLE discussion_post ENABLE ROW LEVEL SECURITY;
ALTER TABLE discussion_post FORCE ROW LEVEL SECURITY;
ALTER TABLE announcement ENABLE ROW LEVEL SECURITY;
ALTER TABLE announcement FORCE ROW LEVEL SECURITY;
ALTER TABLE course_grade ENABLE ROW LEVEL SECURITY;
ALTER TABLE course_grade FORCE ROW LEVEL SECURITY;
ALTER TABLE teaching_grade_event_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE teaching_grade_event_outbox FORCE ROW LEVEL SECURITY;

CREATE POLICY course_tenant_rls ON course USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY semester_tenant_rls ON semester USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY chapter_tenant_rls ON chapter USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY lesson_tenant_rls ON lesson USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY course_member_tenant_rls ON course_member USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY assignment_tenant_rls ON assignment USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY assignment_item_tenant_rls ON assignment_item USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY submission_tenant_rls ON submission USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY submission_judge_outbox_tenant_rls ON submission_judge_outbox USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY submission_draft_tenant_rls ON submission_draft USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY lesson_progress_tenant_rls ON lesson_progress USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY discussion_post_tenant_rls ON discussion_post USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY announcement_tenant_rls ON announcement USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY course_grade_tenant_rls ON course_grade USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY teaching_grade_event_outbox_tenant_rls ON teaching_grade_event_outbox USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);

-- 实验事件由 M6 消费后写入本模块投影。
CREATE TABLE course_experiment_source (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    experiment_id BIGINT NOT NULL,
    course_id BIGINT,
    title VARCHAR(255) NOT NULL,
    max_score NUMERIC NOT NULL CHECK (max_score >= 0 AND max_score < 'Infinity'::numeric),
    available BOOLEAN NOT NULL,
    source_revision BIGINT NOT NULL CHECK (source_revision > 0),
    PRIMARY KEY (tenant_id, experiment_id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id)
);
CREATE INDEX idx_course_experiment_source_course ON course_experiment_source(tenant_id, course_id) WHERE available;
CREATE TABLE course_experiment_score (
    tenant_id BIGINT NOT NULL,
    experiment_id BIGINT NOT NULL,
    instance_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    score NUMERIC NOT NULL CHECK (score >= 0 AND score < 'Infinity'::numeric),
    max_score NUMERIC NOT NULL CHECK (max_score > 0 AND max_score < 'Infinity'::numeric),
    score_revision BIGINT NOT NULL CHECK (score_revision > 0),
    pending BOOLEAN NOT NULL,
    PRIMARY KEY (tenant_id, instance_id, student_id),
    FOREIGN KEY (tenant_id, experiment_id) REFERENCES course_experiment_source(tenant_id, experiment_id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id),
    CHECK (score <= max_score)
);
CREATE INDEX idx_course_experiment_score_source ON course_experiment_score(tenant_id, experiment_id, student_id);
ALTER TABLE course_experiment_source ENABLE ROW LEVEL SECURITY;
ALTER TABLE course_experiment_source FORCE ROW LEVEL SECURITY;
ALTER TABLE course_experiment_score ENABLE ROW LEVEL SECURITY;
ALTER TABLE course_experiment_score FORCE ROW LEVEL SECURITY;
CREATE POLICY course_experiment_source_tenant_rls ON course_experiment_source USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY course_experiment_score_tenant_rls ON course_experiment_score USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);

CREATE INDEX IF NOT EXISTS idx_assignment_item_content ON assignment_item(tenant_id, item_id);
