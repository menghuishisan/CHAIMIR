CREATE TABLE IF NOT EXISTS sim_package (
    id BIGINT PRIMARY KEY,
    code VARCHAR(96) NOT NULL,
    version VARCHAR(32) NOT NULL,
    name VARCHAR(128) NOT NULL,
    category VARCHAR(32) NOT NULL,
    max_nodes INT NOT NULL CHECK (max_nodes BETWEEN 1 AND 10000),
    max_tick INT NOT NULL CHECK (max_tick BETWEEN 1 AND 100000),
    max_events INT NOT NULL CHECK (max_events BETWEEN 1 AND 100000),
    bundle_key VARCHAR(255) NOT NULL,
    bundle_hash BYTEA NOT NULL CHECK (octet_length(bundle_hash) = 32),
    -- entry 是归档内入口模块相对路径,供隔离容器装配;内置包由 sim-sdk registry 按 code 装配故为 NULL。
    entry VARCHAR(255),
    backend_adapter VARCHAR(96),
    interaction_schema JSONB NOT NULL DEFAULT '{"events":{}}'::jsonb,
    author_type SMALLINT NOT NULL CHECK (author_type IN (1, 2, 3)),
    author_id BIGINT,
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- 作者类型决定命名空间、执行位置与装配方式三者,合成一条约束表达它们的绑定关系:
    -- 平台内置 → builtin__ 前缀、浏览器执行、无入口模块、无运行能力;
    -- 教师/第三方 → 各自前缀、隔离容器执行、必须有入口模块与已注册运行能力。
    -- 三者拆成独立约束会让"内置包带 entry"这类矛盾组合通过校验。
    CHECK ((author_type = 1
            AND substring(code FROM 1 FOR 9) = 'builtin__'
            AND author_id IS NULL
            AND entry IS NULL
            AND backend_adapter IS NULL)
        OR (author_type = 2
            AND author_id IS NOT NULL
            AND substring(code FROM 1 FOR length('teacher_' || author_id::TEXT || '__')) = ('teacher_' || author_id::TEXT || '__')
            AND entry IS NOT NULL
            AND backend_adapter IS NOT NULL)
        OR (author_type = 3
            AND code ~ '^org_[a-z0-9_]+__'
            AND entry IS NOT NULL
            AND backend_adapter IS NOT NULL)),
    UNIQUE (code, version)
);

CREATE TABLE IF NOT EXISTS sim_package_review (
    id BIGINT PRIMARY KEY,
    package_id BIGINT NOT NULL REFERENCES sim_package(id) ON DELETE CASCADE,
    submitter_id BIGINT NOT NULL,
    preview_report JSONB NOT NULL DEFAULT '{}'::jsonb,
    reviewer_id BIGINT,
    result SMALLINT NOT NULL CHECK (result IN (1, 2, 3)),
    comment VARCHAR(500),
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_at TIMESTAMPTZ,
    preview_attempt_count INT NOT NULL DEFAULT 0 CHECK (preview_attempt_count >= 0),
    preview_lease_token VARCHAR(64) NOT NULL DEFAULT '',
    preview_lease_until TIMESTAMPTZ,
    CONSTRAINT chk_sim_review_decision CHECK (
        (result = 1 AND reviewer_id IS NULL AND reviewed_at IS NULL)
        OR (result IN (2,3) AND reviewer_id IS NOT NULL AND reviewed_at IS NOT NULL AND reviewed_at >= submitted_at)
    ),
    CONSTRAINT chk_sim_review_preview_lease CHECK (
        (preview_lease_token = '' AND preview_lease_until IS NULL)
        OR (result = 1 AND btrim(preview_lease_token) <> '' AND preview_lease_until IS NOT NULL)
    )
);
CREATE INDEX IF NOT EXISTS idx_sim_package_review_preview_lease ON sim_package_review(result, preview_lease_until) WHERE result = 1;

CREATE TABLE IF NOT EXISTS sim_session (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    package_id BIGINT NOT NULL REFERENCES sim_package(id),
    source_ref VARCHAR(128) NOT NULL,
    scope_ref VARCHAR(128) NOT NULL,
    owner_account_id BIGINT NOT NULL,
    seed BIGINT NOT NULL,
    init_params JSONB NOT NULL DEFAULT '{}'::jsonb,
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    UNIQUE (tenant_id, id),
    CHECK (source_ref ~ '^[a-z]+:[0-9]{4}:[a-z][a-z0-9_-]*:[0-9A-Za-z_-]+$'),
    FOREIGN KEY (tenant_id, owner_account_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS sim_session_access_grant (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    session_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, session_id, account_id),
    FOREIGN KEY (tenant_id, session_id) REFERENCES sim_session(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS sim_action_log (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    session_id BIGINT NOT NULL,
    seq INT NOT NULL CHECK (seq > 0),
    at_tick INT NOT NULL CHECK (at_tick >= 0),
    event_type VARCHAR(64) NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    PRIMARY KEY (tenant_id, session_id, seq),
    FOREIGN KEY (tenant_id, session_id) REFERENCES sim_session(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS sim_share (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    session_id BIGINT NOT NULL,
    code VARCHAR(48) PRIMARY KEY,
    expire_at TIMESTAMPTZ,
    FOREIGN KEY (tenant_id, session_id) REFERENCES sim_session(tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_sim_package_status_category ON sim_package(status, category);
CREATE INDEX IF NOT EXISTS idx_sim_package_review_result ON sim_package_review(result, submitted_at ASC);
CREATE INDEX IF NOT EXISTS idx_sim_session_owner ON sim_session(tenant_id, owner_account_id);
CREATE INDEX IF NOT EXISTS idx_sim_session_access_grant_account ON sim_session_access_grant(tenant_id, account_id, session_id);
CREATE INDEX IF NOT EXISTS idx_sim_session_source_ref ON sim_session(tenant_id, source_ref);
CREATE INDEX IF NOT EXISTS idx_sim_session_scope_ref ON sim_session(tenant_id, scope_ref);
CREATE INDEX IF NOT EXISTS idx_sim_session_active_package ON sim_session(tenant_id, package_id)
    WHERE status = 1;
CREATE INDEX IF NOT EXISTS idx_sim_share_session ON sim_share(tenant_id, session_id);

ALTER TABLE sim_session ENABLE ROW LEVEL SECURITY;
ALTER TABLE sim_session FORCE ROW LEVEL SECURITY;
ALTER TABLE sim_session_access_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE sim_session_access_grant FORCE ROW LEVEL SECURITY;
ALTER TABLE sim_action_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE sim_action_log FORCE ROW LEVEL SECURITY;
ALTER TABLE sim_share ENABLE ROW LEVEL SECURITY;
ALTER TABLE sim_share FORCE ROW LEVEL SECURITY;

CREATE POLICY sim_session_tenant_rls ON sim_session USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY sim_session_access_grant_tenant_rls ON sim_session_access_grant USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY sim_action_log_tenant_rls ON sim_action_log USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY sim_share_tenant_rls ON sim_share USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
