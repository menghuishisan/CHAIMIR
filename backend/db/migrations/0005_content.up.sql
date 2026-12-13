CREATE TABLE IF NOT EXISTS content_category (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    parent_id BIGINT,
    name VARCHAR(128) NOT NULL,
    sort INT NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, parent_id) REFERENCES content_category(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS content_item (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    code VARCHAR(96) NOT NULL,
    version VARCHAR(32) NOT NULL,
    type SMALLINT NOT NULL CHECK (type IN (1, 2, 3)),
    title VARCHAR(255) NOT NULL,
    category_id BIGINT,
    difficulty SMALLINT NOT NULL CHECK (difficulty IN (1, 2, 3, 4)),
    tags TEXT[] NOT NULL DEFAULT '{}',
    knowledge_points TEXT[] NOT NULL DEFAULT '{}',
    author_id BIGINT NOT NULL,
    author_type SMALLINT NOT NULL CHECK (author_type IN (1, 2, 3)),
    visibility SMALLINT NOT NULL CHECK (visibility IN (1, 2, 3)),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3)),
    version_hash BYTEA NOT NULL CHECK (octet_length(version_hash) = 32),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    body JSONB NOT NULL DEFAULT '{}'::jsonb,
    sensitive_fields TEXT[] NOT NULL DEFAULT '{}',
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, author_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, category_id) REFERENCES content_category(tenant_id, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_content_item_code_version ON content_item(tenant_id, code, version);

CREATE TABLE IF NOT EXISTS content_usage_ref (
    tenant_id BIGINT NOT NULL,
    item_id BIGINT NOT NULL,
    source_scope VARCHAR(32) NOT NULL CHECK (source_scope <> ''),
    source_ref VARCHAR(128) NOT NULL CHECK (source_ref <> ''),
    PRIMARY KEY (tenant_id, source_scope, source_ref, item_id),
    FOREIGN KEY (tenant_id, item_id) REFERENCES content_item(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS paper (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    name VARCHAR(255) NOT NULL,
    author_id BIGINT NOT NULL,
    gen_mode SMALLINT NOT NULL CHECK (gen_mode IN (1, 2)),
    gen_criteria JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, author_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS paper_item (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    paper_id BIGINT NOT NULL,
    item_id BIGINT NOT NULL,
    score INT NOT NULL CHECK (score > 0),
    seq INT NOT NULL CHECK (seq > 0),
    PRIMARY KEY (tenant_id, paper_id, seq),
    FOREIGN KEY (tenant_id, paper_id) REFERENCES paper(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, item_id) REFERENCES content_item(tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_content_category_parent ON content_category(tenant_id, parent_id, sort);
CREATE INDEX IF NOT EXISTS idx_content_item_type_status ON content_item(tenant_id, type, status);
CREATE INDEX IF NOT EXISTS idx_content_item_author ON content_item(tenant_id, author_id);
CREATE INDEX IF NOT EXISTS idx_content_item_visibility ON content_item(visibility);
CREATE INDEX IF NOT EXISTS idx_content_item_tags ON content_item USING GIN(tags);
CREATE INDEX IF NOT EXISTS idx_content_item_kps ON content_item USING GIN(knowledge_points);
CREATE INDEX IF NOT EXISTS idx_content_usage_ref_item ON content_usage_ref(tenant_id, item_id);
CREATE INDEX IF NOT EXISTS idx_paper_author ON paper(tenant_id, author_id);
CREATE INDEX IF NOT EXISTS idx_paper_item_content ON paper_item(tenant_id, item_id);

ALTER TABLE content_category ENABLE ROW LEVEL SECURITY;
ALTER TABLE content_category FORCE ROW LEVEL SECURITY;
ALTER TABLE content_item ENABLE ROW LEVEL SECURITY;
ALTER TABLE content_item FORCE ROW LEVEL SECURITY;
ALTER TABLE content_usage_ref ENABLE ROW LEVEL SECURITY;
ALTER TABLE content_usage_ref FORCE ROW LEVEL SECURITY;
ALTER TABLE paper ENABLE ROW LEVEL SECURITY;
ALTER TABLE paper FORCE ROW LEVEL SECURITY;
ALTER TABLE paper_item ENABLE ROW LEVEL SECURITY;
ALTER TABLE paper_item FORCE ROW LEVEL SECURITY;

CREATE POLICY content_category_tenant_rls ON content_category USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY content_item_select_tenant_or_shared_rls ON content_item FOR SELECT USING (
    tenant_id = current_setting('app.tenant_id')::BIGINT OR (visibility = 3 AND status = 2)
);
CREATE POLICY content_item_insert_tenant_rls ON content_item FOR INSERT WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY content_item_update_tenant_rls ON content_item FOR UPDATE USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY content_item_delete_tenant_rls ON content_item FOR DELETE USING (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY content_usage_ref_tenant_rls ON content_usage_ref USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY paper_tenant_rls ON paper USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY paper_item_tenant_rls ON paper_item USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
