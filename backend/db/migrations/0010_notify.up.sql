CREATE TABLE IF NOT EXISTS notification (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    receiver_id BIGINT NOT NULL,
    type VARCHAR(64) NOT NULL,
    title VARCHAR(255) NOT NULL,
    content TEXT NOT NULL,
    link VARCHAR(255) NULL,
    source_ref VARCHAR(128) NOT NULL CHECK (source_ref <> ''),
    is_read BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    is_deleted BOOLEAN NOT NULL DEFAULT false,
    CONSTRAINT fk_notification_receiver FOREIGN KEY (tenant_id, receiver_id)
        REFERENCES account(tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_notification_inbox ON notification(tenant_id, receiver_id, created_at DESC, id DESC) WHERE is_deleted = false;
CREATE INDEX IF NOT EXISTS idx_notification_unread ON notification(tenant_id, receiver_id) WHERE is_read = FALSE AND is_deleted = false;
CREATE UNIQUE INDEX IF NOT EXISTS uk_notification_receiver_source ON notification(tenant_id, receiver_id, source_ref);

CREATE TABLE IF NOT EXISTS notification_preference (
    tenant_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    type VARCHAR(64) NOT NULL,
    CONSTRAINT pk_notification_preference PRIMARY KEY (tenant_id, account_id, type),
    FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id) ON DELETE CASCADE
);


CREATE TABLE IF NOT EXISTS system_announcement (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NULL REFERENCES tenant(id),
    title VARCHAR(255) NOT NULL,
    content TEXT NOT NULL,
    target_roles SMALLINT[] NULL,
    publisher_id BIGINT NOT NULL,
    published_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expire_at TIMESTAMPTZ NULL,
    CONSTRAINT chk_system_announcement_audience CHECK (
        (tenant_id IS NULL AND target_roles IS NULL)
        OR (tenant_id IS NOT NULL AND (target_roles IS NULL OR cardinality(target_roles) > 0))
   )
);

CREATE INDEX IF NOT EXISTS idx_system_announcement_visible ON system_announcement(tenant_id, published_at DESC);

CREATE TABLE IF NOT EXISTS announcement_read (
    tenant_id BIGINT NOT NULL,
    announcement_id BIGINT NOT NULL REFERENCES system_announcement(id),
    account_id BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, announcement_id, account_id),
    FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id) ON DELETE CASCADE
);


ALTER TABLE notification ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification FORCE ROW LEVEL SECURITY;
ALTER TABLE notification_preference ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_preference FORCE ROW LEVEL SECURITY;
ALTER TABLE system_announcement ENABLE ROW LEVEL SECURITY;
ALTER TABLE system_announcement FORCE ROW LEVEL SECURITY;
ALTER TABLE announcement_read ENABLE ROW LEVEL SECURITY;
ALTER TABLE announcement_read FORCE ROW LEVEL SECURITY;

CREATE POLICY notification_tenant_rls ON notification
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT);
CREATE POLICY notification_preference_tenant_rls ON notification_preference
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT);
CREATE POLICY system_announcement_tenant_rls ON system_announcement
    USING (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT);
CREATE POLICY announcement_read_tenant_rls ON announcement_read
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT);
