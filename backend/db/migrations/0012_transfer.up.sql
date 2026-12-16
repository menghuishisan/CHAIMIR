CREATE TABLE IF NOT EXISTS transfer_task (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT,
    account_id BIGINT NOT NULL,
    platform_admin_id BIGINT GENERATED ALWAYS AS (CASE WHEN tenant_id IS NULL THEN account_id END) STORED,
    subject VARCHAR(128) NOT NULL,
    status SMALLINT NOT NULL,
    content_type VARCHAR(128) NOT NULL DEFAULT '',
    file_name VARCHAR(255) NOT NULL DEFAULT '',
    attempt_count INT NOT NULL DEFAULT 0,
    max_attempts INT NOT NULL,
    last_error TEXT NOT NULL DEFAULT '',
    artifact_ref TEXT NOT NULL DEFAULT '',
    artifact_size BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ,
    next_attempt_after TIMESTAMPTZ,
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    input JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(input) = 'object'),
    CONSTRAINT transfer_task_status_check CHECK (status IN (1, 2, 3, 4, 5)),
    CONSTRAINT transfer_task_tenant_fk FOREIGN KEY (tenant_id) REFERENCES tenant(id),
    CONSTRAINT transfer_task_account_fk FOREIGN KEY (tenant_id, account_id) REFERENCES account(tenant_id, id),
    CONSTRAINT transfer_task_platform_admin_fk FOREIGN KEY (platform_admin_id) REFERENCES platform_admin(id),
    CONSTRAINT transfer_task_attempts_check CHECK (attempt_count >= 0 AND max_attempts > 0 AND attempt_count <= max_attempts),
    CONSTRAINT transfer_task_artifact_size_check CHECK (artifact_size >= 0),
    CONSTRAINT transfer_task_lease_shape_check CHECK (
        (status = 2 AND btrim(lease_token) <> '' AND lease_until IS NOT NULL)
        OR (status <> 2 AND lease_token = '' AND lease_until IS NULL)
    ),
    CONSTRAINT transfer_task_lifecycle_shape_check CHECK (
        (status = 1 AND attempt_count = 0 AND completed_at IS NULL AND next_attempt_after IS NULL AND artifact_ref = '')
        OR (status = 2 AND attempt_count > 0 AND completed_at IS NULL AND next_attempt_after IS NULL AND artifact_ref = '')
        OR (status = 3 AND attempt_count > 0 AND attempt_count < max_attempts AND completed_at IS NULL AND next_attempt_after IS NOT NULL AND artifact_ref = '')
        OR (status = 4 AND attempt_count > 0 AND completed_at IS NOT NULL AND next_attempt_after IS NULL AND btrim(artifact_ref) <> '')
        OR (status = 5 AND attempt_count = max_attempts AND completed_at IS NOT NULL AND next_attempt_after IS NULL AND artifact_ref = '')
    )
);

CREATE INDEX IF NOT EXISTS idx_transfer_task_tenant_account_status ON transfer_task(tenant_id, account_id, status);
CREATE INDEX IF NOT EXISTS idx_transfer_task_account_created ON transfer_task(tenant_id, account_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_transfer_task_failed_window ON transfer_task(tenant_id, completed_at DESC) WHERE status = 5;

CREATE INDEX IF NOT EXISTS idx_transfer_task_export_due ON transfer_task(subject,
    (CASE WHEN status = 2 THEN lease_until ELSE COALESCE(next_attempt_after, created_at) END), id)
    WHERE status IN (1, 2, 3);

ALTER TABLE transfer_task ENABLE ROW LEVEL SECURITY;
ALTER TABLE transfer_task FORCE ROW LEVEL SECURITY;
CREATE POLICY transfer_task_tenant_rls ON transfer_task
    USING (tenant_id = current_setting('app.tenant_id')::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id')::bigint);
