CREATE TABLE IF NOT EXISTS grade_level_config (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    name VARCHAR(64) NOT NULL,
    mapping JSONB NOT NULL DEFAULT '[]'::jsonb,
    fail_count INT NOT NULL CHECK (fail_count >= 0),
    min_gpa NUMERIC NOT NULL CHECK (min_gpa BETWEEN 0 AND 4),
    is_default BOOLEAN NOT NULL DEFAULT false
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_grade_level_default ON grade_level_config(tenant_id) WHERE is_default;

CREATE TABLE IF NOT EXISTS grade_review (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    course_id BIGINT NOT NULL,
    semester_id BIGINT NOT NULL,
    submitter_id BIGINT NOT NULL,
    reviewer_id BIGINT NULL,
    status SMALLINT NOT NULL,
    comment VARCHAR(500) NULL,
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_at TIMESTAMPTZ NULL,
    CONSTRAINT chk_grade_review_status CHECK (status IN (1,2,3)),
    CONSTRAINT chk_grade_review_decision CHECK (
        (reviewer_id IS NULL) = (reviewed_at IS NULL)
        AND (status NOT IN (2,3) OR (reviewer_id IS NOT NULL AND reviewed_at IS NOT NULL))
    ),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, course_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, semester_id) REFERENCES semester(tenant_id, id),
    FOREIGN KEY (tenant_id, submitter_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, reviewer_id) REFERENCES account(tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_grade_review_course_status ON grade_review(tenant_id, course_id, status);

CREATE TABLE IF NOT EXISTS grade_lock_outbox (
    revision BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY CHECK (revision > 0),
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    review_id BIGINT NOT NULL,
    course_id BIGINT NOT NULL,
    locked BOOLEAN NOT NULL,
    reason VARCHAR(64) NOT NULL,
    trace_id VARCHAR(128) NOT NULL,
    status SMALLINT NOT NULL DEFAULT 1,
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    last_error VARCHAR(255),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    failed_at TIMESTAMPTZ,
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    CONSTRAINT chk_grade_lock_outbox_status CHECK (status IN (1,2,3,4)),
    CONSTRAINT chk_grade_lock_outbox_failed_at CHECK ((status = 4) = (failed_at IS NOT NULL)),
    UNIQUE (tenant_id, revision),
    UNIQUE (tenant_id, course_id, revision),
    FOREIGN KEY (tenant_id, course_id, review_id) REFERENCES grade_review(tenant_id, course_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id)
);
CREATE INDEX IF NOT EXISTS idx_grade_lock_outbox_lease ON grade_lock_outbox(status, lease_until) WHERE status = 2;

CREATE INDEX IF NOT EXISTS idx_grade_lock_outbox_status ON grade_lock_outbox(status, created_at ASC);

CREATE TABLE IF NOT EXISTS grade_update_cursor (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, course_id, student_id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS grade_appeal (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    student_id BIGINT NOT NULL,
    course_id BIGINT NOT NULL,
    reason TEXT NOT NULL,
    status SMALLINT NOT NULL,
    handler_id BIGINT NULL,
    result_comment TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    handled_at TIMESTAMPTZ NULL,
    unlock_revision BIGINT NULL,
    CONSTRAINT chk_grade_appeal_status CHECK (status IN (1,2,3,4)),
    CONSTRAINT chk_grade_appeal_state CHECK (
        (status = 1 AND handler_id IS NULL AND handled_at IS NULL AND unlock_revision IS NULL)
        OR (status IN (2,3) AND handler_id IS NOT NULL AND handled_at IS NOT NULL AND unlock_revision IS NOT NULL AND unlock_revision > 0)
        OR (status = 4 AND handler_id IS NOT NULL AND handled_at IS NOT NULL AND unlock_revision IS NULL)
    ),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, handler_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, course_id, unlock_revision) REFERENCES grade_lock_outbox(tenant_id, course_id, revision)
);

CREATE INDEX IF NOT EXISTS idx_grade_appeal_student_status ON grade_appeal(tenant_id, student_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS uk_grade_appeal_active_course_student
    ON grade_appeal(tenant_id, student_id, course_id)
    WHERE status IN (1, 2);

CREATE TABLE IF NOT EXISTS academic_warning (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    student_id BIGINT NOT NULL,
    semester_id BIGINT NOT NULL,
    type SMALLINT NOT NULL,
    failed_count INT NULL,
    gpa NUMERIC NOT NULL CHECK (gpa BETWEEN 0 AND 4),
    status SMALLINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    notify_trace_id VARCHAR(128) NOT NULL CHECK (btrim(notify_trace_id) <> ''),
    notify_status SMALLINT NOT NULL DEFAULT 1 CHECK (notify_status IN (1,2,3,4)),
    notify_attempts INTEGER NOT NULL DEFAULT 0 CHECK (notify_attempts >= 0),
    notify_lease_token VARCHAR(64) NOT NULL DEFAULT '',
    notify_lease_until TIMESTAMPTZ NULL,
    notify_next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    notify_last_error VARCHAR(255) NULL,
    CONSTRAINT chk_academic_warning_type CHECK (type IN (1,2)),
    CONSTRAINT chk_academic_warning_failed_count CHECK (
        (type = 1 AND failed_count IS NOT NULL AND failed_count > 0)
        OR (type = 2 AND failed_count IS NULL)
    ),
    CONSTRAINT chk_academic_warning_status CHECK (status IN (1,2)),
    PRIMARY KEY (tenant_id, student_id, semester_id, type),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, semester_id) REFERENCES semester(tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_academic_warning_notify_due ON academic_warning(notify_next_attempt_at, created_at) WHERE notify_status IN (1,4);
CREATE INDEX IF NOT EXISTS idx_academic_warning_notify_lease ON academic_warning(notify_lease_until) WHERE notify_status = 2;

CREATE TABLE IF NOT EXISTS transcript_record (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    student_id BIGINT NOT NULL,
    semester_id BIGINT NULL,
    pdf_ref VARCHAR(255) NOT NULL,
    generated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, semester_id) REFERENCES semester(tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_transcript_record_student ON transcript_record(tenant_id, student_id, generated_at DESC);

ALTER TABLE grade_level_config ENABLE ROW LEVEL SECURITY;
ALTER TABLE grade_level_config FORCE ROW LEVEL SECURITY;
ALTER TABLE grade_review ENABLE ROW LEVEL SECURITY;
ALTER TABLE grade_review FORCE ROW LEVEL SECURITY;
ALTER TABLE grade_lock_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE grade_lock_outbox FORCE ROW LEVEL SECURITY;
ALTER TABLE grade_appeal ENABLE ROW LEVEL SECURITY;
ALTER TABLE grade_appeal FORCE ROW LEVEL SECURITY;
ALTER TABLE grade_update_cursor ENABLE ROW LEVEL SECURITY;
ALTER TABLE grade_update_cursor FORCE ROW LEVEL SECURITY;
ALTER TABLE academic_warning ENABLE ROW LEVEL SECURITY;
ALTER TABLE academic_warning FORCE ROW LEVEL SECURITY;
ALTER TABLE transcript_record ENABLE ROW LEVEL SECURITY;
ALTER TABLE transcript_record FORCE ROW LEVEL SECURITY;

CREATE POLICY grade_level_config_tenant_rls ON grade_level_config
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY grade_review_tenant_rls ON grade_review
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY grade_lock_outbox_tenant_rls ON grade_lock_outbox
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY grade_update_cursor_tenant_rls ON grade_update_cursor
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY grade_appeal_tenant_rls ON grade_appeal
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY academic_warning_tenant_rls ON academic_warning
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY transcript_record_tenant_rls ON transcript_record
    USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
