CREATE TABLE IF NOT EXISTS runtime (
    id BIGINT PRIMARY KEY,
    code VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    eco VARCHAR(32) NOT NULL,
    adapter_level SMALLINT NOT NULL CHECK (adapter_level IN (1, 2, 3)),
    adapter_spec JSONB NOT NULL,
    capability_impl VARCHAR(128),
    plugin_ref VARCHAR(128),
    execution_digest BYTEA NOT NULL CHECK (octet_length(execution_digest) = 32),
    status SMALLINT NOT NULL CHECK (status IN (1, 3))
);

CREATE TABLE IF NOT EXISTS runtime_image (
    id BIGINT PRIMARY KEY,
    runtime_id BIGINT NOT NULL REFERENCES runtime(id),
    image_url VARCHAR(255) NOT NULL,
    version VARCHAR(64) NOT NULL,
    status SMALLINT NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
    UNIQUE (runtime_id, version),
    UNIQUE (runtime_id, image_url),
    UNIQUE (id, runtime_id)
);

CREATE TABLE IF NOT EXISTS runtime_verification (
    runtime_id BIGINT NOT NULL,
    image_id BIGINT NOT NULL,
    execution_digest BYTEA NOT NULL CHECK (octet_length(execution_digest) = 32),
    selftest_status SMALLINT NOT NULL DEFAULT 1 CHECK (selftest_status IN (1, 2, 3)),
    selftest_detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (runtime_id, image_id, execution_digest),
    FOREIGN KEY (image_id, runtime_id) REFERENCES runtime_image(id, runtime_id)
);

CREATE VIEW runtime_image_readiness WITH (security_invoker = true) AS
SELECT i.*, encode(r.execution_digest, 'hex') AS execution_digest,
       coalesce(v.selftest_status, 1)::smallint AS selftest_status
FROM runtime_image i
JOIN runtime r ON r.id = i.runtime_id
LEFT JOIN runtime_verification v
  ON (v.runtime_id, v.image_id, v.execution_digest) = (r.id, i.id, r.execution_digest);

CREATE VIEW runtime_readiness WITH (security_invoker = true) AS
SELECT r.id, r.code, r.name, r.eco, r.adapter_level, r.adapter_spec, r.capability_impl, r.plugin_ref,
       encode(r.execution_digest, 'hex') AS execution_digest, coalesce(v.selftest_status, 1)::smallint AS selftest_status,
       CASE WHEN r.status = 3 THEN 3 WHEN v.selftest_status = 2 THEN 1 ELSE 2 END::smallint AS status
FROM runtime r
LEFT JOIN LATERAL (
    SELECT proof.selftest_status
    FROM runtime_verification proof
    JOIN runtime_image image ON (image.id, image.runtime_id) = (proof.image_id, proof.runtime_id)
    WHERE proof.runtime_id = r.id AND proof.execution_digest = r.execution_digest AND image.status = 1
    ORDER BY (proof.selftest_status = 2) DESC, proof.updated_at DESC, image.id
    LIMIT 1
) v ON true;

CREATE TABLE IF NOT EXISTS sandbox_composition (
    composition_digest VARCHAR(71) PRIMARY KEY CHECK (composition_digest ~ '^sha256:[0-9a-f]{64}$'),
    snapshot JSONB NOT NULL
);

CREATE FUNCTION enforce_sandbox_composition_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW IS DISTINCT FROM OLD THEN
        RAISE EXCEPTION 'frozen sandbox composition is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER sandbox_composition_immutable BEFORE UPDATE ON sandbox_composition
    FOR EACH ROW EXECUTE FUNCTION enforce_sandbox_composition_immutable();

CREATE TABLE IF NOT EXISTS sandbox_composition_prepull (
    target_key BYTEA NOT NULL CHECK (octet_length(target_key) = 32),
    composition_digest VARCHAR(71) NOT NULL REFERENCES sandbox_composition(composition_digest),
    status SMALLINT NOT NULL CHECK (status IN (2, 3, 4)),
    attempt_id VARCHAR(64) NOT NULL,
    desired_nodes INT NOT NULL DEFAULT 0 CHECK (desired_nodes >= 0),
    ready_nodes INT NOT NULL DEFAULT 0 CHECK (ready_nodes >= 0),
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (target_key, composition_digest),
    UNIQUE (attempt_id),
    CHECK (status <> 2 OR (desired_nodes > 0 AND ready_nodes = desired_nodes))
);

CREATE TABLE IF NOT EXISTS tool (
    id BIGINT PRIMARY KEY,
    code VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    kind SMALLINT NOT NULL CHECK (kind IN (1, 2, 3, 4, 5)),
    eco_tags TEXT[] NOT NULL DEFAULT '{}'::text[],
    resource_spec JSONB NOT NULL DEFAULT '{}'::jsonb,
    status SMALLINT NOT NULL CHECK (status IN (1, 2))
);

CREATE TABLE IF NOT EXISTS sandbox (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    source_ref VARCHAR(128) NOT NULL,
    scope_ref VARCHAR(128) NOT NULL,
    composition_digest VARCHAR(71) NOT NULL REFERENCES sandbox_composition(composition_digest),
    access_profile SMALLINT NOT NULL CHECK (access_profile IN (1, 2, 3, 4, 5)),
    owner_account_id BIGINT NOT NULL,
    phase SMALLINT NOT NULL CHECK (phase IN (1, 2, 3, 4)),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5, 6, 7, 8)),
    preparation_outcome SMALLINT CHECK (preparation_outcome IN (1, 2)),
    preparation_finished_at TIMESTAMPTZ,
    snapshot_enabled BOOLEAN NOT NULL DEFAULT false,
    code_storage_key VARCHAR(255) NOT NULL,
    code_hash BYTEA,
    recycle_saved BOOLEAN NOT NULL DEFAULT false,
    image_security_revoked BOOLEAN NOT NULL DEFAULT false,
    workspace_revision BIGINT NOT NULL DEFAULT 1 CHECK (workspace_revision > 0),
    init_code_ref VARCHAR(255),
    init_script_ref VARCHAR(255),
    snapshot_ref VARCHAR(255),
    snapshot_domains JSONB NOT NULL DEFAULT '[]'::jsonb,
    snapshot_created_at TIMESTAMPTZ,
    snapshot_expire_at TIMESTAMPTZ,
    keep_alive_until TIMESTAMPTZ,
    last_active_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expire_at TIMESTAMPTZ NOT NULL,
    resource_lease_token VARCHAR(64) NOT NULL DEFAULT '',
    resource_lease_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    CONSTRAINT chk_sandbox_revoked_status CHECK (NOT image_security_revoked OR status IN (4, 5, 6)),
    CONSTRAINT chk_sandbox_preparation_result CHECK (
        (preparation_outcome IS NULL AND preparation_finished_at IS NULL)
        OR (preparation_outcome IS NOT NULL AND preparation_finished_at IS NOT NULL)
    ),
    CONSTRAINT chk_sandbox_resource_lease CHECK (
        (resource_lease_token = '') = (resource_lease_until IS NULL)
        AND (status IN (1, 2, 4, 5, 6, 7, 8) OR resource_lease_token = '')
    ),
    CONSTRAINT chk_sandbox_code_digest CHECK (
        (code_storage_key = '' AND code_hash IS NULL)
        OR (code_storage_key <> '' AND code_hash IS NOT NULL AND octet_length(code_hash) = 32)
    ),
    FOREIGN KEY (tenant_id, owner_account_id) REFERENCES account(tenant_id, id)
);

CREATE FUNCTION enforce_sandbox_source_immutable() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
BEGIN
    IF (NEW.source_ref, NEW.scope_ref) IS DISTINCT FROM (OLD.source_ref, OLD.scope_ref) THEN
        RAISE EXCEPTION 'sandbox lifecycle source is immutable' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER sandbox_source_immutable
    BEFORE UPDATE OF source_ref, scope_ref ON sandbox
    FOR EACH ROW EXECUTE FUNCTION enforce_sandbox_source_immutable();

CREATE FUNCTION enforce_sandbox_composition_profile() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
DECLARE
    expected_profile SMALLINT;
BEGIN
    SELECT CASE c.snapshot->'spec'->>'access_profile'
        WHEN 'experiment' THEN 1 WHEN 'contest-solve' THEN 2 WHEN 'contest-battle' THEN 3
        WHEN 'vulnerability-prevalidate' THEN 4 WHEN 'judge-private' THEN 5 END
    INTO expected_profile
    FROM public.sandbox_composition c WHERE c.composition_digest = NEW.composition_digest;
    IF FOUND AND NEW.access_profile IS DISTINCT FROM expected_profile THEN
        RAISE EXCEPTION 'sandbox access profile must match its frozen composition'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER sandbox_composition_profile
BEFORE INSERT OR UPDATE OF composition_digest, access_profile ON sandbox
FOR EACH ROW EXECUTE FUNCTION enforce_sandbox_composition_profile();

CREATE OR REPLACE FUNCTION enforce_sandbox_preparation_result_immutable() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
BEGIN
    IF OLD.preparation_outcome IS NOT NULL AND
       (NEW.preparation_outcome IS DISTINCT FROM OLD.preparation_outcome OR
        NEW.preparation_finished_at IS DISTINCT FROM OLD.preparation_finished_at) THEN
        RAISE EXCEPTION 'sandbox preparation result is immutable once recorded'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER sandbox_preparation_result_immutable
BEFORE UPDATE OF preparation_outcome, preparation_finished_at ON sandbox
FOR EACH ROW EXECUTE FUNCTION enforce_sandbox_preparation_result_immutable();

CREATE TABLE IF NOT EXISTS sandbox_access_grant (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    sandbox_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, sandbox_id, account_id),
    FOREIGN KEY (tenant_id, sandbox_id) REFERENCES sandbox(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS sandbox_lifecycle_outbox (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    sandbox_id BIGINT NOT NULL,
    reason VARCHAR(64) NOT NULL,
    trace_id VARCHAR(128) NOT NULL,
    event_type SMALLINT NOT NULL CHECK (event_type IN (1, 2)),
    occurred_at TIMESTAMPTZ NOT NULL,
    status SMALLINT NOT NULL DEFAULT 1,
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    last_error VARCHAR(255),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    CONSTRAINT chk_sandbox_lifecycle_outbox_status CHECK (status IN (1,2,3,4)),
    FOREIGN KEY (tenant_id, sandbox_id) REFERENCES sandbox(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_sandbox_lifecycle_outbox_lease ON sandbox_lifecycle_outbox(status, lease_until) WHERE status = 2;

CREATE TABLE IF NOT EXISTS tenant_quota (
    tenant_id BIGINT PRIMARY KEY REFERENCES tenant(id),
    max_concurrent_sandbox INT NOT NULL CHECK (max_concurrent_sandbox > 0),
    max_cpu INT NOT NULL CHECK (max_cpu > 0),
    max_memory_mb INT NOT NULL CHECK (max_memory_mb > 0),
    idle_timeout_min INT NOT NULL CHECK (idle_timeout_min > 0),
    max_lifetime_min INT NOT NULL CHECK (max_lifetime_min > 0),
    max_keepalive_min INT NOT NULL CHECK (max_keepalive_min >= 0),
    max_snapshot_retention_min INT NOT NULL CHECK (max_snapshot_retention_min >= 0)
);

CREATE INDEX IF NOT EXISTS idx_runtime_status ON runtime(status);
CREATE INDEX IF NOT EXISTS idx_runtime_verification_pending ON runtime_verification(updated_at, runtime_id, image_id) WHERE selftest_status = 1 OR selftest_detail->>'result' = 'running';
CREATE INDEX IF NOT EXISTS idx_runtime_image_runtime_status ON runtime_image(runtime_id, status);
CREATE INDEX IF NOT EXISTS idx_tool_status ON tool(status);
CREATE INDEX IF NOT EXISTS idx_sandbox_tenant_status ON sandbox(tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_sandbox_tenant_owner ON sandbox(tenant_id, owner_account_id);
CREATE INDEX IF NOT EXISTS idx_sandbox_last_active ON sandbox(last_active_at);
CREATE INDEX IF NOT EXISTS idx_sandbox_source_ref ON sandbox(tenant_id, source_ref);
CREATE INDEX IF NOT EXISTS idx_sandbox_scope_ref ON sandbox(tenant_id, scope_ref);
-- 稳定单例请求保持幂等；私有对局每次启动独立执行，共用范围仅用于统一回收。
CREATE UNIQUE INDEX IF NOT EXISTS uk_sandbox_same_scope_source_active
ON sandbox(tenant_id, source_ref, scope_ref)
WHERE source_ref = scope_ref AND access_profile <> 3 AND status <> 5;
CREATE INDEX IF NOT EXISTS idx_sandbox_snapshot_cleanup ON sandbox(snapshot_expire_at, resource_lease_until) WHERE status = 5 AND snapshot_expire_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_sandbox_resource_lease ON sandbox(resource_lease_until, updated_at) WHERE status = 4;
CREATE INDEX IF NOT EXISTS idx_sandbox_tenant_preparation_finished ON sandbox(tenant_id, preparation_finished_at)
    WHERE preparation_outcome IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_sandbox_access_grant_account ON sandbox_access_grant(tenant_id, account_id, sandbox_id);
CREATE INDEX IF NOT EXISTS idx_sandbox_lifecycle_outbox_status ON sandbox_lifecycle_outbox(status, occurred_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_sandbox_lifecycle_outbox_tenant_status ON sandbox_lifecycle_outbox(tenant_id, status, occurred_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_sandbox_lifecycle_outbox_tenant_sandbox ON sandbox_lifecycle_outbox(tenant_id, sandbox_id);

ALTER TABLE sandbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox FORCE ROW LEVEL SECURITY;
ALTER TABLE sandbox_access_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_access_grant FORCE ROW LEVEL SECURITY;
ALTER TABLE sandbox_lifecycle_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_lifecycle_outbox FORCE ROW LEVEL SECURITY;
ALTER TABLE tenant_quota ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_quota FORCE ROW LEVEL SECURITY;

CREATE POLICY sandbox_tenant_rls ON sandbox
USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);

CREATE POLICY sandbox_access_grant_tenant_rls ON sandbox_access_grant
USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);

CREATE POLICY sandbox_lifecycle_outbox_tenant_rls ON sandbox_lifecycle_outbox
USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);

CREATE POLICY tenant_quota_tenant_rls ON tenant_quota
USING (tenant_id = current_setting('app.tenant_id')::BIGINT)
WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
