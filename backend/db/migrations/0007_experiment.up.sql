-- 0007_experiment.up.sql 创建 M7 实验模块自有表、索引和租户级 RLS 策略。
CREATE TABLE IF NOT EXISTS experiment (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    course_id BIGINT,
    author_id BIGINT NOT NULL,
    template_item_id BIGINT CHECK (template_item_id IS NULL OR template_item_id > 0),
    name VARCHAR(255) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    components JSONB NOT NULL DEFAULT '{"envs":[],"sims":[],"checkpoints":[],"stages":[]}'::jsonb,
    collab_mode SMALLINT NOT NULL CHECK (collab_mode IN (1, 2)),
    group_config JSONB,
    require_report BOOLEAN NOT NULL DEFAULT false,
    wizard_step SMALLINT NOT NULL DEFAULT 1 CHECK (wizard_step BETWEEN 1 AND 4),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, author_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, course_id) REFERENCES course(tenant_id, id),
    FOREIGN KEY (tenant_id, template_item_id) REFERENCES content_item(tenant_id, id)
);

CREATE INDEX idx_experiment_template ON experiment(tenant_id, template_item_id) WHERE template_item_id IS NOT NULL;

CREATE FUNCTION validate_experiment_composition_references() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
DECLARE
    env jsonb;
    digest text;
    component_id text;
    seen_ids text[] := '{}'::text[];
BEGIN
    IF jsonb_typeof(NEW.components) IS DISTINCT FROM 'object'
       OR jsonb_typeof(NEW.components->'envs') IS DISTINCT FROM 'array' THEN
        RAISE EXCEPTION 'invalid experiment environment references' USING ERRCODE = 'check_violation';
    END IF;
    FOR env IN SELECT value FROM jsonb_array_elements(NEW.components->'envs') LOOP
        digest := env->>'composition_digest';
        IF jsonb_typeof(env) IS DISTINCT FROM 'object'
           OR env ?| ARRAY['id', 'composition_snapshot']
           OR digest IS NULL OR digest !~ '^sha256:[0-9a-f]{64}$' THEN
            RAISE EXCEPTION 'invalid experiment composition reference' USING ERRCODE = 'check_violation';
        END IF;
        SELECT snapshot->'spec'->>'id' INTO component_id
          FROM public.sandbox_composition WHERE composition_digest = digest FOR KEY SHARE;
        IF component_id IS NULL OR component_id = '' THEN
            RAISE EXCEPTION 'experiment composition reference is not registered' USING ERRCODE = 'foreign_key_violation';
        END IF;
        IF component_id = ANY(seen_ids) THEN
            RAISE EXCEPTION 'duplicate experiment environment id' USING ERRCODE = 'unique_violation';
        END IF;
        seen_ids := array_append(seen_ids, component_id);
    END LOOP;
    RETURN NEW;
END;
$$;
CREATE TRIGGER experiment_composition_references
    BEFORE INSERT OR UPDATE OF components ON experiment
    FOR EACH ROW EXECUTE FUNCTION validate_experiment_composition_references();

-- JSON component references need the same deletion protection as relational foreign keys.
CREATE FUNCTION restrict_experiment_composition_delete() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog
AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM public.experiment e
        WHERE e.components->'envs' @> jsonb_build_array(jsonb_build_object('composition_digest', OLD.composition_digest))
   ) THEN
        RAISE EXCEPTION 'composition is referenced by an experiment' USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN OLD;
END;
$$;
REVOKE ALL ON FUNCTION restrict_experiment_composition_delete() FROM PUBLIC;
CREATE TRIGGER experiment_composition_delete_restrict
    BEFORE DELETE ON sandbox_composition
    FOR EACH ROW EXECUTE FUNCTION restrict_experiment_composition_delete();

CREATE TABLE IF NOT EXISTS experiment_group (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    experiment_id BIGINT NOT NULL,
    name VARCHAR(128) NOT NULL,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, experiment_id, id),
    FOREIGN KEY (tenant_id, experiment_id) REFERENCES experiment(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS group_member (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    group_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    role VARCHAR(64) NOT NULL,
    PRIMARY KEY (tenant_id, group_id, student_id),
    FOREIGN KEY (tenant_id, group_id) REFERENCES experiment_group(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS experiment_instance (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    experiment_id BIGINT NOT NULL,
    owner_account_id BIGINT NOT NULL,
    group_id BIGINT,
    generation_id BIGINT NOT NULL CHECK (generation_id > 0),
    sandbox_refs JSONB NOT NULL DEFAULT '[]'::jsonb,
    sim_session_refs JSONB NOT NULL DEFAULT '[]'::jsonb,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5, 6, 7, 8)),
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ,
    last_active_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, experiment_id) REFERENCES experiment(tenant_id, id),
    FOREIGN KEY (tenant_id, owner_account_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, experiment_id, group_id) REFERENCES experiment_group(tenant_id, experiment_id, id)
);

CREATE TABLE IF NOT EXISTS checkpoint_result (
    submission_id BIGINT NOT NULL CHECK (submission_id > 0),
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    instance_id BIGINT NOT NULL,
    checkpoint_id VARCHAR(64) NOT NULL,
    judge_task_id BIGINT CHECK (judge_task_id IS NULL OR judge_task_id > 0),
    passed BOOLEAN NOT NULL DEFAULT false,
    score NUMERIC NOT NULL DEFAULT 0 CHECK (score >= 0 AND score < 'Infinity'::numeric AND score = trunc(score,2)),
    detail_ref VARCHAR(128),
    binding_output JSONB NOT NULL DEFAULT '{}'::jsonb,
    judged_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, instance_id, checkpoint_id),
    FOREIGN KEY (tenant_id, instance_id) REFERENCES experiment_instance(tenant_id, id),
    FOREIGN KEY (tenant_id, judge_task_id) REFERENCES judge_task(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS experiment_report (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    instance_id BIGINT NOT NULL,
    student_id BIGINT NOT NULL,
    content_ref VARCHAR(255) NOT NULL,
    manual_score NUMERIC(5,2) CHECK (manual_score BETWEEN 0 AND 100),
    comment TEXT,
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (manual_score IS NOT NULL OR comment IS NULL),
    PRIMARY KEY (tenant_id, instance_id, student_id),
    FOREIGN KEY (tenant_id, instance_id) REFERENCES experiment_instance(tenant_id, id),
    FOREIGN KEY (tenant_id, student_id) REFERENCES account(tenant_id, id)
);

CREATE VIEW experiment_instance_score WITH (security_invoker = true) AS
SELECT tenant_id, instance_id, SUM(score) AS score
FROM (
    SELECT tenant_id, instance_id, score FROM checkpoint_result
    UNION ALL
    SELECT tenant_id, instance_id, manual_score FROM experiment_report WHERE manual_score IS NOT NULL
) facts
GROUP BY tenant_id, instance_id;

CREATE TABLE IF NOT EXISTS experiment_event_outbox (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    experiment_id BIGINT NOT NULL,
    aggregate_id BIGINT NOT NULL,
    event_revision BIGINT NOT NULL CHECK (event_revision > 0),
    subject SMALLINT NOT NULL CHECK (subject IN (1, 2)),
    payload JSONB NOT NULL CHECK (COALESCE(jsonb_typeof(payload->'trace_id') = 'string' AND length(payload->>'trace_id') BETWEEN 1 AND 128 AND (payload->>'trace_id') ~ '[^[:space:]]', false)),
    status SMALLINT NOT NULL DEFAULT 1 CHECK (status IN (1, 2, 3, 4)),
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    last_error VARCHAR(255),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    UNIQUE (tenant_id, subject, aggregate_id, event_revision),
    FOREIGN KEY (tenant_id, experiment_id) REFERENCES experiment(tenant_id, id)
);
CREATE INDEX IF NOT EXISTS idx_experiment_event_outbox_lease ON experiment_event_outbox(status, lease_until) WHERE status = 2;

CREATE INDEX IF NOT EXISTS idx_experiment_course_status ON experiment(tenant_id, course_id, status);
CREATE INDEX IF NOT EXISTS idx_experiment_author ON experiment(tenant_id, author_id);
CREATE INDEX IF NOT EXISTS idx_experiment_instance_owner ON experiment_instance(tenant_id, experiment_id, owner_account_id);
CREATE INDEX IF NOT EXISTS idx_experiment_instance_unbound_creation ON experiment_instance(started_at, id)
    WHERE status = 1;
CREATE INDEX IF NOT EXISTS idx_experiment_instance_status_active ON experiment_instance(tenant_id, status, last_active_at);
CREATE INDEX IF NOT EXISTS idx_experiment_instance_group ON experiment_instance(tenant_id, group_id);
CREATE INDEX IF NOT EXISTS idx_group_member_student ON group_member(tenant_id, student_id);
CREATE INDEX IF NOT EXISTS idx_checkpoint_result_judge ON checkpoint_result(tenant_id, judge_task_id);
CREATE INDEX IF NOT EXISTS idx_experiment_event_outbox_status ON experiment_event_outbox(status, id ASC);


ALTER TABLE experiment ENABLE ROW LEVEL SECURITY;
ALTER TABLE experiment FORCE ROW LEVEL SECURITY;
ALTER TABLE experiment_instance ENABLE ROW LEVEL SECURITY;
ALTER TABLE experiment_instance FORCE ROW LEVEL SECURITY;
ALTER TABLE experiment_group ENABLE ROW LEVEL SECURITY;
ALTER TABLE experiment_group FORCE ROW LEVEL SECURITY;
ALTER TABLE group_member ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_member FORCE ROW LEVEL SECURITY;
ALTER TABLE checkpoint_result ENABLE ROW LEVEL SECURITY;
ALTER TABLE checkpoint_result FORCE ROW LEVEL SECURITY;
ALTER TABLE experiment_report ENABLE ROW LEVEL SECURITY;
ALTER TABLE experiment_report FORCE ROW LEVEL SECURITY;
ALTER TABLE experiment_event_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE experiment_event_outbox FORCE ROW LEVEL SECURITY;

CREATE POLICY experiment_tenant_rls ON experiment USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY experiment_instance_tenant_rls ON experiment_instance USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY experiment_group_tenant_rls ON experiment_group USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY group_member_tenant_rls ON group_member USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY checkpoint_result_tenant_rls ON checkpoint_result USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY experiment_report_tenant_rls ON experiment_report USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY experiment_event_outbox_tenant_rls ON experiment_event_outbox USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
