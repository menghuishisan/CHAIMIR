CREATE TABLE IF NOT EXISTS alert_rule (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NULL REFERENCES tenant(id) CHECK (tenant_id IS NULL OR tenant_id > 0),
    rule_tenant_key BIGINT GENERATED ALWAYS AS (COALESCE(tenant_id, 0)) STORED,
    name VARCHAR(128) NOT NULL,
    metric VARCHAR(64) NOT NULL CHECK (metric IN (
        'sandbox.active_count', 'sandbox.pending_seconds', 'sandbox.failed_rate',
        'judge.queue_length', 'judge.failed_rate', 'account.login_failed_count',
        'transfer.failed_count', 'grade.warning_count'
    )),
    operator VARCHAR(3) NOT NULL CHECK (operator IN ('gt', 'gte', 'lt', 'lte')),
    threshold DOUBLE PRECISION NOT NULL CHECK (threshold > '-Infinity'::float8 AND threshold < 'Infinity'::float8),
    duration_seconds INT NOT NULL CHECK (duration_seconds >= 0),
    level SMALLINT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT true,
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT chk_alert_rule_level CHECK (level BETWEEN 1 AND 4),
    UNIQUE (id, rule_tenant_key)
);

CREATE INDEX IF NOT EXISTS idx_alert_rule_tenant_enabled ON alert_rule(tenant_id, enabled);

CREATE TABLE IF NOT EXISTS alert_evaluation (
    rule_id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id) CHECK (tenant_id > 0),
    rule_tenant_key BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    breach_since TIMESTAMPTZ NULL,
    fired BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (rule_id, tenant_id),
    FOREIGN KEY (rule_id, rule_tenant_key) REFERENCES alert_rule(id, rule_tenant_key),
    CHECK (rule_tenant_key = 0 OR rule_tenant_key = tenant_id)
);

CREATE TABLE IF NOT EXISTS alert_event (
    id BIGINT PRIMARY KEY,
    rule_id BIGINT NOT NULL,
    rule_tenant_key BIGINT NOT NULL,
    tenant_id BIGINT NULL REFERENCES tenant(id),
    level SMALLINT NOT NULL,
    message VARCHAR(500) NOT NULL,
    status SMALLINT NOT NULL,
    handler_id BIGINT NULL,
    triggered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    handled_at TIMESTAMPTZ NULL,
    notify_attempts INTEGER NOT NULL DEFAULT 0 CHECK (notify_attempts >= 0),
    notify_lease_token BIGINT NOT NULL DEFAULT 0,
    notify_next_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    notify_published_at TIMESTAMPTZ NULL,
    notify_last_error VARCHAR(255) NOT NULL DEFAULT '',
    CONSTRAINT chk_alert_event_level CHECK (level BETWEEN 1 AND 4),
    CONSTRAINT chk_alert_event_status CHECK (status IN (1,2,3)),
    FOREIGN KEY (rule_id, rule_tenant_key) REFERENCES alert_rule(id, rule_tenant_key),
    CHECK (rule_tenant_key = 0 OR (tenant_id IS NOT NULL AND rule_tenant_key = tenant_id))
);

CREATE INDEX IF NOT EXISTS idx_alert_event_tenant_status ON alert_event(tenant_id, status, triggered_at DESC);

CREATE TABLE IF NOT EXISTS platform_statistics (
    tenant_id BIGINT NULL REFERENCES tenant(id),
    stat_date DATE NOT NULL,
    tenant_count BIGINT NULL,
    account_count BIGINT NOT NULL,
    active_account_count BIGINT NOT NULL,
    course_count BIGINT NOT NULL,
    active_course_count BIGINT NOT NULL,
    experiment_count BIGINT NOT NULL,
    active_instance_count BIGINT NOT NULL,
    contest_count BIGINT NOT NULL,
    active_contest_count BIGINT NOT NULL,
    active_sandbox_count BIGINT NOT NULL,
    learning_duration_sec BIGINT NOT NULL,
    CONSTRAINT chk_platform_statistics_scope CHECK (
        (tenant_id IS NULL AND tenant_count IS NOT NULL) OR
        (tenant_id IS NOT NULL AND tenant_count IS NULL)
    ),
    CONSTRAINT chk_platform_statistics_nonnegative CHECK (
        (tenant_count IS NULL OR tenant_count >= 0) AND
        account_count >= 0 AND active_account_count >= 0 AND
        course_count >= 0 AND active_course_count >= 0 AND
        experiment_count >= 0 AND active_instance_count >= 0 AND
        contest_count >= 0 AND active_contest_count >= 0 AND
        active_sandbox_count >= 0 AND learning_duration_sec >= 0
    ),
    CONSTRAINT uk_platform_statistics_tenant_date UNIQUE NULLS NOT DISTINCT (tenant_id, stat_date)
);

CREATE TABLE IF NOT EXISTS backup_record (
    id BIGINT PRIMARY KEY,
    storage_ref VARCHAR(255) NOT NULL,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    status SMALLINT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT chk_backup_record_status CHECK (status IN (1,2)),
    CONSTRAINT chk_backup_record_interval CHECK (finished_at >= started_at),
    CONSTRAINT chk_backup_record_size CHECK (size_bytes >= 0),
    CONSTRAINT chk_backup_record_ref CHECK ((status = 1 AND btrim(storage_ref) <> '') OR (status = 2 AND storage_ref = ''))
);


CREATE INDEX IF NOT EXISTS idx_backup_record_started ON backup_record(started_at DESC);

CREATE INDEX IF NOT EXISTS idx_alert_event_notify_due ON alert_event(notify_next_at, id) WHERE notify_published_at IS NULL;

ALTER TABLE alert_evaluation ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_evaluation FORCE ROW LEVEL SECURITY;
CREATE POLICY alert_evaluation_tenant_rls ON alert_evaluation
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT);

ALTER TABLE alert_rule ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_rule FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_event ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_event FORCE ROW LEVEL SECURITY;
ALTER TABLE platform_statistics ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform_statistics FORCE ROW LEVEL SECURITY;

CREATE POLICY alert_rule_tenant_rls ON alert_rule
    USING (NULLIF(current_setting('app.admin_platform', true), '')::boolean IS TRUE OR tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (
        tenant_id IS NULL
        OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT
    );
CREATE POLICY alert_event_tenant_rls ON alert_event
    USING (NULLIF(current_setting('app.admin_platform', true), '')::boolean IS TRUE OR tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (
        NULLIF(current_setting('app.admin_platform', true), '')::boolean IS TRUE OR tenant_id IS NULL
        OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT
    );
CREATE POLICY platform_statistics_tenant_rls ON platform_statistics
    USING (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (
        tenant_id IS NULL
        OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT
    );
