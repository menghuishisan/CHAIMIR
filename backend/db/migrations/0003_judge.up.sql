CREATE TABLE IF NOT EXISTS judger (
    id BIGINT PRIMARY KEY,
    code VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    type SMALLINT NOT NULL CHECK (type IN (1, 2, 3, 4, 5, 6, 7)),
    runtime_required BOOLEAN NOT NULL DEFAULT false,
    timeout_sec INT NOT NULL CHECK (timeout_sec > 0),
    resource_spec JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (
        jsonb_typeof(resource_spec) = 'object'
        AND NOT (resource_spec ?| ARRAY['composition', 'composition_snapshot', 'timeout_sec', 'execution_sidecars'])
    ),
    composition_digest VARCHAR(71) REFERENCES sandbox_composition(composition_digest),
    selftest_status SMALLINT NOT NULL CHECK (selftest_status IN (1, 2, 3)),
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((type <> 7 AND (runtime_required OR type IN (1, 2, 4))) OR (composition_digest IS NULL AND NOT (resource_spec ? 'pending_composition'))),
    CHECK (composition_digest IS NULL OR NOT (resource_spec ? 'pending_composition')),
    CHECK (NOT (resource_spec ? 'pending_composition') OR (jsonb_typeof(resource_spec->'pending_composition') = 'object' AND jsonb_typeof(resource_spec->'pending_composition'->'spec') IS NOT DISTINCT FROM 'object'))
);

CREATE TABLE IF NOT EXISTS judge_task (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    judger_id BIGINT NOT NULL REFERENCES judger(id),
    source_ref VARCHAR(128) NOT NULL,
    source_owner_id BIGINT NOT NULL CHECK (source_owner_id > 0),
    source_course_id BIGINT NOT NULL CHECK (source_course_id >= 0),
    source_scope SMALLINT NOT NULL CHECK (source_scope IN (1, 2, 3)),
    submitter_tenant_id BIGINT NOT NULL,
    submitter_id BIGINT NOT NULL,
    problem_ref VARCHAR(128) NOT NULL,
    code_storage_key VARCHAR(255) NOT NULL DEFAULT '',
    code_hash BYTEA,
    sim_vector JSONB CHECK (sim_vector IS NULL OR jsonb_typeof(sim_vector) = 'object'),
    input_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (
        jsonb_typeof(input_snapshot) = 'object'
        AND NOT (input_snapshot ?| ARRAY['composition_snapshot', 'execution_sidecars', 'judger_version', 'code_hash'])
    ),
    composition_digest VARCHAR(71) REFERENCES sandbox_composition(composition_digest),
    target_sandbox_id BIGINT CHECK (target_sandbox_id IS NULL OR target_sandbox_id > 0),
    priority SMALLINT NOT NULL DEFAULT 1,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5)),
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    max_retries INT NOT NULL DEFAULT 0 CHECK (max_retries >= 0),
    last_error VARCHAR(255),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, source_ref, problem_ref),
    CONSTRAINT chk_judge_task_code_digest CHECK (
        (code_storage_key = '' AND code_hash IS NULL)
        OR (code_storage_key <> '' AND code_hash IS NOT NULL AND octet_length(code_hash) = 32)
    ),
    FOREIGN KEY (tenant_id, target_sandbox_id) REFERENCES sandbox(tenant_id, id),
    FOREIGN KEY (submitter_tenant_id, submitter_id) REFERENCES account(tenant_id, id)
);

CREATE FUNCTION enforce_judge_task_composition_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.composition_digest IS DISTINCT FROM OLD.composition_digest THEN
        RAISE EXCEPTION 'accepted judge task composition is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER judge_task_composition_identity BEFORE UPDATE OF composition_digest ON judge_task
    FOR EACH ROW EXECUTE FUNCTION enforce_judge_task_composition_identity();

CREATE TABLE IF NOT EXISTS judge_result (
    task_id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    version INT NOT NULL CHECK (version > 0),
    passed BOOLEAN NOT NULL,
    score INT NOT NULL CHECK (score >= 0),
    max_score INT NOT NULL CHECK (max_score >= 0),
    details JSONB NOT NULL DEFAULT '[]'::jsonb,
    replay_trace JSONB NOT NULL DEFAULT '{"actions": []}'::jsonb,
    judge_sandbox_id BIGINT CHECK (judge_sandbox_id IS NULL OR judge_sandbox_id > 0),
    judged_at TIMESTAMPTZ NOT NULL,
    is_rejudge BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, task_id, version),
    FOREIGN KEY (tenant_id, task_id) REFERENCES judge_task(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, judge_sandbox_id) REFERENCES sandbox(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS judge_event_outbox (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    task_id BIGINT NOT NULL,
    subject SMALLINT NOT NULL CHECK (subject IN (1, 2)),
    payload JSONB NOT NULL,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4)),
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error VARCHAR(255),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    FOREIGN KEY (tenant_id, task_id) REFERENCES judge_task(tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_judger_status ON judger(status, selftest_status);
CREATE INDEX IF NOT EXISTS idx_judge_task_lease ON judge_task(status, lease_until) WHERE status = 2;
CREATE INDEX IF NOT EXISTS idx_judge_event_outbox_lease ON judge_event_outbox(status, lease_until) WHERE status = 2;
CREATE INDEX IF NOT EXISTS idx_judge_task_queue ON judge_task(tenant_id, status, priority DESC, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_judge_task_alert_window ON judge_task(tenant_id, updated_at DESC) WHERE status IN (3,4);
CREATE INDEX IF NOT EXISTS idx_judge_task_submitter ON judge_task(tenant_id, submitter_tenant_id, submitter_id);
CREATE INDEX IF NOT EXISTS idx_judge_task_owner ON judge_task(tenant_id, source_owner_id, source_ref);
CREATE INDEX IF NOT EXISTS idx_judge_event_outbox_status ON judge_event_outbox(status, next_attempt_at ASC, id ASC);

CREATE INDEX IF NOT EXISTS idx_judge_task_fingerprint ON judge_task(tenant_id, problem_ref, code_hash) WHERE sim_vector IS NOT NULL;

ALTER TABLE judge_task ENABLE ROW LEVEL SECURITY;
ALTER TABLE judge_task FORCE ROW LEVEL SECURITY;
ALTER TABLE judge_result ENABLE ROW LEVEL SECURITY;
ALTER TABLE judge_result FORCE ROW LEVEL SECURITY;
ALTER TABLE judge_event_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE judge_event_outbox FORCE ROW LEVEL SECURITY;

CREATE POLICY judge_task_tenant_rls ON judge_task USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY judge_result_tenant_rls ON judge_result USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY judge_event_outbox_tenant_rls ON judge_event_outbox USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
