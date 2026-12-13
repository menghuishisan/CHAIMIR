-- identity 基线迁移创建身份、租户、组织、会话、导入与审计数据结构。
CREATE TABLE IF NOT EXISTS platform_admin (
    id BIGINT PRIMARY KEY,
    username VARCHAR(64) NOT NULL UNIQUE,
    password_hash VARCHAR(255) NOT NULL,
    name VARCHAR(64) NOT NULL,
    status SMALLINT NOT NULL CHECK (status IN (1, 2))
);

CREATE TABLE IF NOT EXISTS platform_auth_session (
    id BIGINT PRIMARY KEY,
    platform_admin_id BIGINT NOT NULL REFERENCES platform_admin(id),
    refresh_token_hash BYTEA NOT NULL CHECK (octet_length(refresh_token_hash) = 32) UNIQUE,
    device_info VARCHAR(255),
    ip INET CHECK (masklen(ip) = CASE family(ip) WHEN 4 THEN 32 ELSE 128 END),
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    expire_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_platform_auth_session_admin_status ON platform_auth_session(platform_admin_id, status);

CREATE FUNCTION tenant_modules_valid(modules TEXT[]) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE PARALLEL SAFE
SET search_path = pg_catalog
AS $$
    SELECT cardinality(modules) > 0 AND array_ndims(modules) = 1 AND array_lower(modules, 1) = 1
        AND modules = ARRAY(
            SELECT module FROM unnest(ARRAY['teaching','experiment','contest','sim','grade']) AS module
            WHERE module = ANY(modules)
        );
$$;

CREATE TABLE IF NOT EXISTS tenant (
    id BIGINT PRIMARY KEY,
    code VARCHAR(32) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    type SMALLINT NOT NULL CHECK (type BETWEEN 1 AND 4),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3)),
    deploy_mode SMALLINT NOT NULL CHECK (deploy_mode IN (1, 2)),
    expire_at TIMESTAMPTZ,
    logo_ref VARCHAR(255),
    display_name VARCHAR(128),
    enabled_modules TEXT[] NOT NULL DEFAULT ARRAY['teaching','experiment','contest','sim','grade'] CHECK (tenant_modules_valid(enabled_modules)),
    auth_mode SMALLINT NOT NULL DEFAULT 1 CHECK (auth_mode IN (1, 2, 3)),
    enable_activation_code BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE FUNCTION enforce_tenant_deploy_mode_immutable() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
BEGIN
    IF NEW.deploy_mode IS DISTINCT FROM OLD.deploy_mode THEN
        RAISE EXCEPTION 'tenant deployment mode is immutable' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tenant_deploy_mode_immutable
    BEFORE UPDATE OF deploy_mode ON tenant
    FOR EACH ROW EXECUTE FUNCTION enforce_tenant_deploy_mode_immutable();

CREATE TABLE IF NOT EXISTS tenant_provision_outbox (
    tenant_id BIGINT PRIMARY KEY REFERENCES tenant(id),
    trace_id VARCHAR(128) NOT NULL,
    status SMALLINT NOT NULL DEFAULT 1 CHECK (status IN (1, 2, 3, 4, 5)),
    retry_count INT NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    last_error VARCHAR(255),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    next_attempt_at TIMESTAMPTZ,
    CONSTRAINT tenant_provision_outbox_retry_time_check CHECK ((status = 4) = (next_attempt_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_tenant_provision_outbox_lease ON tenant_provision_outbox(status, lease_until) WHERE status = 2;

CREATE TABLE IF NOT EXISTS tenant_application (
    id BIGINT PRIMARY KEY,
    school_name VARCHAR(128) NOT NULL,
    school_type SMALLINT NOT NULL CHECK (school_type BETWEEN 1 AND 4),
    contact_name VARCHAR(64) NOT NULL,
    contact_phone_enc BYTEA NOT NULL,
    contact_phone_hash BYTEA NOT NULL CHECK (octet_length(contact_phone_hash) = 32),
    contact_email_enc BYTEA NOT NULL,
    contact_email_hash BYTEA NOT NULL CHECK (octet_length(contact_email_hash) = 32),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3)),
    reject_reason VARCHAR(255),
    reviewed_by BIGINT REFERENCES platform_admin(id),
    tenant_id BIGINT REFERENCES tenant(id),
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_at TIMESTAMPTZ,
    CONSTRAINT tenant_application_review_state_check CHECK (
        (status = 1 AND reviewed_at IS NULL AND reviewed_by IS NULL AND tenant_id IS NULL AND reject_reason IS NULL)
        OR (status = 2 AND reviewed_at IS NOT NULL AND reviewed_by IS NOT NULL AND tenant_id IS NOT NULL AND reject_reason IS NULL)
        OR (status = 3 AND reviewed_at IS NOT NULL AND reviewed_by IS NOT NULL AND tenant_id IS NULL)
   )
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_tenant_application_pending_phone
    ON tenant_application (contact_phone_hash) WHERE status = 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_tenant_application_pending_email
    ON tenant_application (contact_email_hash) WHERE status = 1;

CREATE TABLE IF NOT EXISTS organization_unit (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    kind SMALLINT NOT NULL CHECK (kind IN (1, 2, 3)),
    parent_id BIGINT,
    parent_kind SMALLINT GENERATED ALWAYS AS (
        CASE kind WHEN 2 THEN 1 WHEN 3 THEN 2 ELSE NULL END
   ) STORED,
    name VARCHAR(128) NOT NULL,
    code VARCHAR(32),
    enrollment_year SMALLINT,
    status SMALLINT,
    is_deleted BOOLEAN NOT NULL DEFAULT false,
    CONSTRAINT chk_organization_unit_shape CHECK (
        (kind = 1 AND parent_id IS NULL AND code IS NOT NULL AND btrim(code) <> '' AND enrollment_year IS NULL AND status IS NULL)
        OR (kind = 2 AND parent_id IS NOT NULL AND code IS NULL AND enrollment_year IS NULL AND status IS NULL)
        OR (kind = 3 AND parent_id IS NOT NULL AND code IS NULL AND enrollment_year IS NOT NULL AND enrollment_year > 0 AND status IS NOT NULL AND status IN (1, 2))
   ),
    UNIQUE (tenant_id, kind, id),
    CONSTRAINT fk_organization_unit_parent
        FOREIGN KEY (tenant_id, parent_kind, parent_id) REFERENCES organization_unit(tenant_id, kind, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_organization_unit_name_active
    ON organization_unit(tenant_id, kind, parent_id, name) NULLS NOT DISTINCT
    WHERE is_deleted = false;
CREATE UNIQUE INDEX IF NOT EXISTS uk_organization_unit_department_code_active
    ON organization_unit(tenant_id, code)
    WHERE kind = 1 AND is_deleted = false;
CREATE INDEX IF NOT EXISTS idx_organization_unit_parent
    ON organization_unit(tenant_id, parent_kind, parent_id)
    WHERE parent_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS account (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    phone_enc BYTEA NOT NULL,
    phone_hash BYTEA NOT NULL CHECK (octet_length(phone_hash) = 32),
    password_hash VARCHAR(255),
    name VARCHAR(64) NOT NULL,
    base_identity SMALLINT NOT NULL CHECK (base_identity IN (1, 2)),
    is_school_admin BOOLEAN NOT NULL DEFAULT false CHECK (NOT is_school_admin OR base_identity = 2),
    no VARCHAR(64),
    org_unit_id BIGINT,
    org_unit_kind SMALLINT GENERATED ALWAYS AS (
        CASE base_identity WHEN 1 THEN 3 WHEN 2 THEN 1 ELSE NULL END
   ) STORED,
    title VARCHAR(64),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5)),
    must_change_pwd BOOLEAN NOT NULL DEFAULT false,
    pwd_failed_count SMALLINT NOT NULL DEFAULT 0 CHECK (pwd_failed_count >= 0),
    locked_until TIMESTAMPTZ,
    activated_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    CONSTRAINT account_details_shape CHECK (
        (no IS NULL AND org_unit_id IS NULL AND title IS NULL)
        OR (no IS NOT NULL AND btrim(no) <> '' AND (
            (base_identity = 1 AND org_unit_id IS NOT NULL AND title IS NULL)
            OR (base_identity = 2 AND org_unit_id IS NOT NULL)
       ))
   ),
    UNIQUE (tenant_id, no),
    CONSTRAINT fk_account_org_unit
        FOREIGN KEY (tenant_id, org_unit_kind, org_unit_id) REFERENCES organization_unit(tenant_id, kind, id)
);

CREATE TABLE IF NOT EXISTS auth_session (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    account_id BIGINT NOT NULL,
    login_id BIGINT NOT NULL CHECK (login_id > 0),
    refresh_token_hash BYTEA NOT NULL CHECK (octet_length(refresh_token_hash) = 32) UNIQUE,
    device_info VARCHAR(255),
    ip INET CHECK (masklen(ip) = CASE family(ip) WHEN 4 THEN 32 ELSE 128 END),
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    expire_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS sms_code (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    phone_hash BYTEA NOT NULL CHECK (octet_length(phone_hash) = 32),
    code_hash BYTEA NOT NULL CHECK (octet_length(code_hash) = 32),
    scene SMALLINT NOT NULL CHECK (scene IN (1, 2, 3)),
    expire_at TIMESTAMPTZ NOT NULL,
    verify_attempts SMALLINT NOT NULL DEFAULT 0 CHECK (verify_attempts >= 0),
    PRIMARY KEY (tenant_id, phone_hash, scene)
);

CREATE TABLE IF NOT EXISTS activation_code (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    account_id BIGINT NOT NULL,
    code_hash BYTEA PRIMARY KEY CHECK (octet_length(code_hash) = 32),
    expire_at TIMESTAMPTZ NOT NULL,
    FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS sso_config (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    type SMALLINT NOT NULL CHECK (type IN (1, 2)),
    config JSONB NOT NULL CHECK (jsonb_typeof(config) = 'object'),
    match_field SMALLINT NOT NULL CHECK (match_field IN (1, 2)),
    enabled BOOLEAN NOT NULL,
    PRIMARY KEY (tenant_id, type)
);

CREATE TABLE IF NOT EXISTS import_batch (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    operator_id BIGINT NOT NULL,
    target_type SMALLINT NOT NULL CHECK (target_type IN (1, 2, 3)),
    file_name VARCHAR(255) NOT NULL,
    rows JSONB,
    result JSONB NOT NULL CHECK (jsonb_typeof(result) = 'array'),
    expire_at TIMESTAMPTZ NOT NULL,
    submitted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((submitted_at IS NULL AND rows IS NOT NULL AND jsonb_typeof(rows) = 'array')
        OR (submitted_at IS NOT NULL AND rows IS NULL)),
    FOREIGN KEY (tenant_id, operator_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS audit_log (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenant(id),
    actor_id BIGINT NOT NULL,
    actor_role SMALLINT NOT NULL,
    action VARCHAR(64) NOT NULL,
    target_type VARCHAR(64) NOT NULL,
    target_id BIGINT,
    detail JSONB NOT NULL,
    ip INET CHECK (masklen(ip) = CASE family(ip) WHEN 4 THEN 32 ELSE 128 END),
    trace_id VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_auth_session_tenant_account_status ON auth_session(tenant_id, account_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_session_one_active ON auth_session(tenant_id, account_id) WHERE status = 1;
CREATE UNIQUE INDEX IF NOT EXISTS uk_account_tenant_phone_active ON account(tenant_id, phone_hash) WHERE status <> 5;
CREATE INDEX IF NOT EXISTS idx_sms_code_expire_at ON sms_code(expire_at);
CREATE INDEX IF NOT EXISTS idx_activation_code_expire_at ON activation_code(expire_at);
CREATE INDEX IF NOT EXISTS idx_audit_log_tenant_created ON audit_log(tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_log_actor_created ON audit_log(actor_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_import_batch_pending ON import_batch(tenant_id, operator_id, target_type, created_at DESC, id DESC) WHERE submitted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_import_batch_history ON import_batch(tenant_id, submitted_at DESC, id DESC) WHERE submitted_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tenant_provision_outbox_status ON tenant_provision_outbox(status, created_at ASC);

ALTER TABLE organization_unit ENABLE ROW LEVEL SECURITY;
ALTER TABLE organization_unit FORCE ROW LEVEL SECURITY;
ALTER TABLE account ENABLE ROW LEVEL SECURITY;
ALTER TABLE account FORCE ROW LEVEL SECURITY;
ALTER TABLE auth_session ENABLE ROW LEVEL SECURITY;
ALTER TABLE auth_session FORCE ROW LEVEL SECURITY;
ALTER TABLE sms_code ENABLE ROW LEVEL SECURITY;
ALTER TABLE sms_code FORCE ROW LEVEL SECURITY;
ALTER TABLE activation_code ENABLE ROW LEVEL SECURITY;
ALTER TABLE activation_code FORCE ROW LEVEL SECURITY;
ALTER TABLE sso_config ENABLE ROW LEVEL SECURITY;
ALTER TABLE sso_config FORCE ROW LEVEL SECURITY;
ALTER TABLE import_batch ENABLE ROW LEVEL SECURITY;
ALTER TABLE import_batch FORCE ROW LEVEL SECURITY;
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_log FORCE ROW LEVEL SECURITY;
ALTER TABLE tenant_provision_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_provision_outbox FORCE ROW LEVEL SECURITY;
ALTER TABLE tenant ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_scope_rls ON tenant
    USING (id = current_setting('app.tenant_id')::bigint)
    WITH CHECK (id = current_setting('app.tenant_id')::bigint);
CREATE POLICY organization_unit_tenant_rls ON organization_unit USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY account_tenant_rls ON account USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY auth_session_tenant_rls ON auth_session USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY sms_code_tenant_rls ON sms_code USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY activation_code_tenant_rls ON activation_code USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY sso_config_tenant_rls ON sso_config USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY import_batch_tenant_rls ON import_batch USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY tenant_provision_outbox_tenant_rls ON tenant_provision_outbox USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY audit_log_tenant_rls ON audit_log
    USING (tenant_id = current_setting('app.tenant_id')::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::bigint);

CREATE INDEX IF NOT EXISTS idx_account_org_unit ON account(tenant_id, org_unit_kind, org_unit_id) WHERE org_unit_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_organization_unit_class_year
    ON organization_unit(tenant_id, enrollment_year, id)
    WHERE kind = 3 AND is_deleted = false;
