-- 0008_contest.up.sql 创建 M8 竞赛模块自有表、索引和租户级 RLS 策略。
CREATE TABLE IF NOT EXISTS contest (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    organizer_id BIGINT NOT NULL,
    name VARCHAR(255) NOT NULL,
    mode SMALLINT NOT NULL CHECK (mode > 0),
    match_mode SMALLINT CHECK (match_mode IS NULL OR match_mode IN (1, 2)),
    team_mode SMALLINT NOT NULL CHECK (team_mode IN (1, 2)),
    signup_start TIMESTAMPTZ NOT NULL,
    signup_end TIMESTAMPTZ NOT NULL,
    start_at TIMESTAMPTZ NOT NULL,
    end_at TIMESTAMPTZ NOT NULL,
    freeze_minutes INT NOT NULL DEFAULT 0 CHECK (freeze_minutes >= 0),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5, 6)),
    safety_pause_started_at TIMESTAMPTZ,
    safety_pause_event_id VARCHAR(128) NOT NULL DEFAULT '',
    frozen_ranking JSONB,
    frozen_at TIMESTAMPTZ,
    archived_ranking JSONB,
    archived_at TIMESTAMPTZ,
    CHECK ((frozen_ranking IS NULL AND frozen_at IS NULL)
        OR (frozen_ranking IS NOT NULL AND frozen_at IS NOT NULL AND jsonb_typeof(frozen_ranking) = 'array')),
    CHECK ((archived_ranking IS NULL AND archived_at IS NULL)
        OR (archived_ranking IS NOT NULL AND archived_at IS NOT NULL AND jsonb_typeof(archived_ranking) = 'array')),
    is_leaderboard_push_pending BOOLEAN NOT NULL DEFAULT false,
    archive_lease_token VARCHAR(64) NOT NULL DEFAULT '',
    archive_lease_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, organizer_id) REFERENCES account(tenant_id, id),
    CHECK (signup_start < signup_end AND signup_end <= start_at AND start_at < end_at),
    CHECK ((safety_pause_started_at IS NULL AND safety_pause_event_id = '')
        OR (safety_pause_started_at IS NOT NULL AND safety_pause_event_id <> ''))
);

CREATE INDEX IF NOT EXISTS idx_contest_leaderboard_pending ON contest(id)
    WHERE is_leaderboard_push_pending;

CREATE TABLE IF NOT EXISTS contest_safety_incident (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    event_id VARCHAR(128) NOT NULL CHECK (event_id <> ''),
    contest_id BIGINT NOT NULL,
    sandbox_id BIGINT NOT NULL CHECK (sandbox_id > 0),
    source_ref VARCHAR(128) NOT NULL CHECK (source_ref <> ''),
    scope_ref VARCHAR(128) NOT NULL CHECK (scope_ref <> ''),
    occurred_at TIMESTAMPTZ NOT NULL,
    resolved_at TIMESTAMPTZ,
    resolution SMALLINT CHECK (resolution IS NULL OR resolution IN (1, 2)),
    resolved_by BIGINT,
    paused_seconds NUMERIC(20,9) CHECK (paused_seconds IS NULL OR (paused_seconds >= 0 AND paused_seconds < 'Infinity'::numeric)),
    PRIMARY KEY (tenant_id, event_id),
    UNIQUE (tenant_id, contest_id, event_id),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, resolved_by) REFERENCES account(tenant_id, id),
    CHECK ((resolved_at IS NULL AND resolution IS NULL AND resolved_by IS NULL AND paused_seconds IS NULL)
        OR (resolved_at IS NOT NULL AND resolution IS NOT NULL AND resolved_by IS NOT NULL AND paused_seconds IS NOT NULL))
);

CREATE INDEX IF NOT EXISTS idx_contest_safety_incident_open ON contest_safety_incident(tenant_id, contest_id, occurred_at)
    WHERE resolved_at IS NULL;

CREATE TABLE IF NOT EXISTS contest_safety_notification (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    event_id VARCHAR(128) NOT NULL,
    notice_kind SMALLINT NOT NULL CHECK (notice_kind IN (1, 2)),
    recipient_tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    audience SMALLINT NOT NULL CHECK (audience IN (1, 2)),
    payload JSONB NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    attempt_count INT NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error VARCHAR(255) NOT NULL DEFAULT '',
    published_at TIMESTAMPTZ,
    UNIQUE (tenant_id, event_id, notice_kind, recipient_tenant_id, audience),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, event_id) REFERENCES contest_safety_incident(tenant_id, contest_id, event_id)
);

CREATE INDEX IF NOT EXISTS idx_contest_safety_notification_pending
    ON contest_safety_notification(tenant_id, contest_id, recipient_tenant_id, audience, id)
    WHERE published_at IS NULL;

CREATE TABLE IF NOT EXISTS contest_problem (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    item_id BIGINT NOT NULL,
    score INT NOT NULL CHECK (score > 0),
    min_score INT,
    decay_per_solve INT,
    CHECK ((min_score IS NULL AND decay_per_solve IS NULL)
        OR (min_score IS NOT NULL AND decay_per_solve IS NOT NULL AND min_score BETWEEN 1 AND score AND decay_per_solve > 0)),
    battle_rule SMALLINT CHECK (battle_rule IS NULL OR battle_rule > 0),
    seq INT NOT NULL CHECK (seq > 0),
    composition_digest VARCHAR(71) REFERENCES sandbox_composition(composition_digest),
    PRIMARY KEY (tenant_id, contest_id, seq),
    UNIQUE (tenant_id, contest_id, item_id),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, item_id) REFERENCES content_item(tenant_id, id)
);

CREATE FUNCTION enforce_contest_problem_editable() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    target_tenant BIGINT;
    target_contest BIGINT;
    contest_status SMALLINT;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF (NEW.tenant_id, NEW.contest_id) IS DISTINCT FROM (OLD.tenant_id, OLD.contest_id) THEN
            RAISE EXCEPTION 'contest problem ownership is immutable' USING ERRCODE = '23514';
        END IF;
    END IF;
    IF TG_OP = 'DELETE' THEN
        target_tenant := OLD.tenant_id;
        target_contest := OLD.contest_id;
    ELSE
        target_tenant := NEW.tenant_id;
        target_contest := NEW.contest_id;
    END IF;
    SELECT c.status INTO contest_status FROM contest c
    WHERE c.tenant_id = target_tenant AND c.id = target_contest FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'contest problem parent unavailable' USING ERRCODE = '23503';
    END IF;
    IF contest_status <> 1 THEN
        RAISE EXCEPTION 'published contest problems are immutable' USING ERRCODE = '23514';
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER contest_problems_editable
BEFORE INSERT OR UPDATE OR DELETE ON contest_problem
FOR EACH ROW EXECUTE FUNCTION enforce_contest_problem_editable();

CREATE TABLE IF NOT EXISTS team (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    name VARCHAR(128) NOT NULL,
    invite_code VARCHAR(16),
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, contest_id, invite_code),
    UNIQUE (tenant_id, contest_id, id),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS team_member (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    team_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    member_tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    is_leader BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, team_id, member_tenant_id, account_id),
    FOREIGN KEY (tenant_id, team_id) REFERENCES team(tenant_id, id),
    FOREIGN KEY (member_tenant_id, account_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS contest_access_grant (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    team_id BIGINT NOT NULL,
    sandbox_id BIGINT NOT NULL,
    member_tenant_id BIGINT NOT NULL,
    member_account_id BIGINT NOT NULL,
    capabilities TEXT[] NOT NULL DEFAULT '{}'::text[] CHECK (
        array_position(capabilities, NULL) IS NULL
        AND capabilities <@ ARRAY['workspace.read', 'workspace.write', 'terminal', 'command_tools', 'chain', 'web_tools']::text[]
   ),
    source_ref VARCHAR(128) NOT NULL,
    grant_version BIGINT NOT NULL DEFAULT 1 CHECK (grant_version > 0),
    status SMALLINT NOT NULL CHECK (status IN (1, 2)),
    expires_at TIMESTAMPTZ NOT NULL,
    UNIQUE (tenant_id, sandbox_id, member_tenant_id, member_account_id),
    FOREIGN KEY (tenant_id, sandbox_id) REFERENCES sandbox(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, team_id) REFERENCES team(tenant_id, contest_id, id),
    FOREIGN KEY (tenant_id, team_id, member_tenant_id, member_account_id) REFERENCES team_member(tenant_id, team_id, member_tenant_id, account_id)
);

CREATE TABLE IF NOT EXISTS solve_submission (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    problem_seq INT NOT NULL,
    team_id BIGINT NOT NULL,
    submitter_tenant_id BIGINT NOT NULL,
    submitter_id BIGINT NOT NULL,
    content_ref JSONB NOT NULL DEFAULT '{}'::jsonb,
    judge_task_id BIGINT CHECK (judge_task_id IS NULL OR judge_task_id > 0),
    judge_status SMALLINT NOT NULL DEFAULT 1 CHECK (judge_status IN (1, 2, 3)),
    passed BOOLEAN NOT NULL DEFAULT false,
    score INT NOT NULL DEFAULT 0 CHECK (score >= 0),
    sandbox_id BIGINT CHECK (sandbox_id IS NULL OR sandbox_id > 0),
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, problem_seq) REFERENCES contest_problem(tenant_id, contest_id, seq),
    FOREIGN KEY (tenant_id, contest_id, team_id) REFERENCES team(tenant_id, contest_id, id),
    FOREIGN KEY (submitter_tenant_id, submitter_id) REFERENCES account(tenant_id, id),
    FOREIGN KEY (tenant_id, team_id, submitter_tenant_id, submitter_id) REFERENCES team_member(tenant_id, team_id, member_tenant_id, account_id),
    FOREIGN KEY (tenant_id, judge_task_id) REFERENCES judge_task(tenant_id, id),
    FOREIGN KEY (tenant_id, sandbox_id) REFERENCES sandbox(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS battle_entry (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    problem_seq INT NOT NULL,
    team_id BIGINT NOT NULL,
    role SMALLINT NOT NULL CHECK (role IN (0, 1, 2)),
    artifact_ref VARCHAR(255) NOT NULL,
    artifact_hash BYTEA NOT NULL CHECK (octet_length(artifact_hash) = 32),
    version_no INT NOT NULL CHECK (version_no > 0),
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, contest_id, problem_seq, id),
    UNIQUE (tenant_id, contest_id, problem_seq, team_id, role, version_no),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, problem_seq) REFERENCES contest_problem(tenant_id, contest_id, seq),
    FOREIGN KEY (tenant_id, contest_id, team_id) REFERENCES team(tenant_id, contest_id, id)
);

CREATE TABLE IF NOT EXISTS battle_match (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    problem_seq INT NOT NULL,
    entry_a_id BIGINT NOT NULL,
    entry_b_id BIGINT NOT NULL,
    sandbox_id BIGINT CHECK (sandbox_id IS NULL OR sandbox_id > 0),
    judge_task_id BIGINT CHECK (judge_task_id IS NULL OR judge_task_id > 0),
    result SMALLINT CHECK (result IS NULL OR result IN (1, 2, 3)),
    rating_a_before DOUBLE PRECISION CHECK (rating_a_before > '-Infinity'::float8 AND rating_a_before < 'Infinity'::float8),
    rating_b_before DOUBLE PRECISION CHECK (rating_b_before > '-Infinity'::float8 AND rating_b_before < 'Infinity'::float8),
    rating_delta DOUBLE PRECISION CHECK (rating_delta > '-Infinity'::float8 AND rating_delta < 'Infinity'::float8),
    k_factor DOUBLE PRECISION CHECK (k_factor > '-Infinity'::float8 AND k_factor < 'Infinity'::float8),
    CHECK (k_factor IS NULL OR (k_factor > 0 AND abs(rating_delta) <= k_factor)),
    replay_ref VARCHAR(255),
    status SMALLINT NOT NULL CHECK (status IN (1, 2, 3, 4, 5)),
    matched_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ,
    lease_token VARCHAR(64) NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    attempt_count INT NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    finalized_at TIMESTAMPTZ,
    CHECK ((rating_a_before IS NULL AND rating_b_before IS NULL AND rating_delta IS NULL AND k_factor IS NULL AND result IS NULL)
        OR (rating_a_before IS NOT NULL AND rating_b_before IS NOT NULL AND rating_delta IS NOT NULL AND k_factor IS NOT NULL AND result IS NOT NULL)),
    CHECK ((status = 3) = (result IS NOT NULL)),
    CHECK ((status IN (3,4,5)) = (finished_at IS NOT NULL)),
    CHECK (finished_at IS NULL OR finished_at >= matched_at),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, problem_seq) REFERENCES contest_problem(tenant_id, contest_id, seq),
    FOREIGN KEY (tenant_id, contest_id, problem_seq, entry_a_id) REFERENCES battle_entry(tenant_id, contest_id, problem_seq, id),
    FOREIGN KEY (tenant_id, contest_id, problem_seq, entry_b_id) REFERENCES battle_entry(tenant_id, contest_id, problem_seq, id),
    FOREIGN KEY (tenant_id, judge_task_id) REFERENCES judge_task(tenant_id, id),
    FOREIGN KEY (tenant_id, sandbox_id) REFERENCES sandbox(tenant_id, id)
);
CREATE INDEX IF NOT EXISTS idx_solve_submission_judge_task ON solve_submission(tenant_id, judge_task_id) WHERE judge_task_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_battle_match_judge_task ON battle_match(tenant_id, judge_task_id) WHERE judge_task_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_battle_match_lease ON battle_match(status, lease_until) WHERE status = 2;
CREATE INDEX IF NOT EXISTS idx_battle_match_finalization ON battle_match(id) WHERE status IN (3, 4, 5) AND finalized_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_contest_archive_lease ON contest(status, archive_lease_until) WHERE status = 5;

CREATE TABLE IF NOT EXISTS battle_rating (
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    team_id BIGINT NOT NULL,
    score DOUBLE PRECISION NOT NULL CHECK (score > '-Infinity'::float8 AND score < 'Infinity'::float8),
    PRIMARY KEY (tenant_id, contest_id, team_id),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, team_id) REFERENCES team(tenant_id, contest_id, id)
);

CREATE TABLE IF NOT EXISTS cheat_record (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    contest_id BIGINT NOT NULL,
    team_id BIGINT NOT NULL,
    type SMALLINT NOT NULL CHECK (type IN (1, 2, 3)),
    evidence JSONB NOT NULL DEFAULT '{}'::jsonb,
    action SMALLINT NOT NULL CHECK (action IN (1, 2, 3)),
    operator_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, contest_id) REFERENCES contest(tenant_id, id),
    FOREIGN KEY (tenant_id, contest_id, team_id) REFERENCES team(tenant_id, contest_id, id),
    FOREIGN KEY (tenant_id, operator_id) REFERENCES account(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS vuln_source (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenant(id),
    type SMALLINT NOT NULL CHECK (type IN (1, 2, 3)),
    name VARCHAR(128) NOT NULL,
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    default_level SMALLINT NOT NULL CHECK (default_level IN (1, 2, 3)),
    enabled BOOLEAN NOT NULL DEFAULT true,
    last_sync_at TIMESTAMPTZ

);

CREATE TABLE IF NOT EXISTS vuln_problem (
    id BIGINT PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenant(id),
    source_id BIGINT,
    external_ref VARCHAR(128),
    title VARCHAR(255) NOT NULL,
    level SMALLINT NOT NULL CHECK (level IN (1, 2, 3)),
    runtime_mode SMALLINT NOT NULL CHECK (runtime_mode IN (1, 2)),
    draft_body JSONB NOT NULL DEFAULT '{}'::jsonb,
    prevalidate_status SMALLINT NOT NULL CHECK (prevalidate_status IN (1, 2, 3)),
    prevalidate_detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    composition_digest VARCHAR(71) REFERENCES sandbox_composition(composition_digest),
    content_item_id BIGINT CHECK (content_item_id IS NULL OR prevalidate_status = 2),
    CHECK (content_item_id IS NULL OR (draft_body='{}'::jsonb AND composition_digest IS NULL)),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, content_item_id) REFERENCES content_item(tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_contest_status ON contest(tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_team_invite ON team(tenant_id, invite_code);
CREATE INDEX IF NOT EXISTS idx_team_member_account ON team_member(tenant_id, member_tenant_id, account_id);
CREATE INDEX IF NOT EXISTS idx_contest_access_grant_subject ON contest_access_grant(tenant_id, member_tenant_id, member_account_id, status);
CREATE INDEX IF NOT EXISTS idx_contest_access_grant_sandbox ON contest_access_grant(tenant_id, sandbox_id, status);
CREATE INDEX IF NOT EXISTS idx_solve_submission_scope ON solve_submission(tenant_id, contest_id, team_id, problem_seq);
CREATE INDEX IF NOT EXISTS idx_solve_submission_judgement ON solve_submission(id) WHERE judge_status = 1;
CREATE INDEX IF NOT EXISTS idx_battle_match_contest ON battle_match(tenant_id, contest_id, status);
CREATE INDEX IF NOT EXISTS idx_solve_submission_best ON solve_submission(tenant_id, contest_id, team_id, problem_seq, score DESC, submitted_at ASC) WHERE passed;
CREATE INDEX IF NOT EXISTS idx_cheat_record_contest ON cheat_record(tenant_id, contest_id, team_id);
CREATE INDEX IF NOT EXISTS idx_vuln_problem_source ON vuln_problem(tenant_id, source_id);
CREATE INDEX IF NOT EXISTS idx_vuln_problem_status ON vuln_problem(tenant_id, (content_item_id IS NOT NULL), prevalidate_status);
CREATE UNIQUE INDEX IF NOT EXISTS uniq_vuln_problem_source_external ON vuln_problem(tenant_id, COALESCE(source_id, 0), external_ref);

ALTER TABLE contest ENABLE ROW LEVEL SECURITY;
ALTER TABLE contest FORCE ROW LEVEL SECURITY;
ALTER TABLE contest_safety_incident ENABLE ROW LEVEL SECURITY;
ALTER TABLE contest_safety_incident FORCE ROW LEVEL SECURITY;
ALTER TABLE contest_safety_notification ENABLE ROW LEVEL SECURITY;
ALTER TABLE contest_safety_notification FORCE ROW LEVEL SECURITY;
ALTER TABLE contest_problem ENABLE ROW LEVEL SECURITY;
ALTER TABLE contest_problem FORCE ROW LEVEL SECURITY;
ALTER TABLE team ENABLE ROW LEVEL SECURITY;
ALTER TABLE team FORCE ROW LEVEL SECURITY;
ALTER TABLE team_member ENABLE ROW LEVEL SECURITY;
ALTER TABLE team_member FORCE ROW LEVEL SECURITY;
ALTER TABLE contest_access_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE contest_access_grant FORCE ROW LEVEL SECURITY;
ALTER TABLE solve_submission ENABLE ROW LEVEL SECURITY;
ALTER TABLE solve_submission FORCE ROW LEVEL SECURITY;
ALTER TABLE battle_entry ENABLE ROW LEVEL SECURITY;
ALTER TABLE battle_entry FORCE ROW LEVEL SECURITY;
ALTER TABLE battle_match ENABLE ROW LEVEL SECURITY;
ALTER TABLE battle_match FORCE ROW LEVEL SECURITY;
ALTER TABLE battle_rating ENABLE ROW LEVEL SECURITY;
ALTER TABLE battle_rating FORCE ROW LEVEL SECURITY;
ALTER TABLE cheat_record ENABLE ROW LEVEL SECURITY;
ALTER TABLE cheat_record FORCE ROW LEVEL SECURITY;
ALTER TABLE vuln_source ENABLE ROW LEVEL SECURITY;
ALTER TABLE vuln_source FORCE ROW LEVEL SECURITY;
ALTER TABLE vuln_problem ENABLE ROW LEVEL SECURITY;
ALTER TABLE vuln_problem FORCE ROW LEVEL SECURITY;

CREATE POLICY contest_tenant_rls ON contest USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY contest_safety_incident_tenant_rls ON contest_safety_incident USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY contest_safety_notification_tenant_rls ON contest_safety_notification USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY contest_problem_tenant_rls ON contest_problem USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY team_tenant_rls ON team USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY team_member_tenant_rls ON team_member USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY contest_access_grant_tenant_rls ON contest_access_grant USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY solve_submission_tenant_rls ON solve_submission USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY battle_entry_tenant_rls ON battle_entry USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY battle_match_tenant_rls ON battle_match USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY battle_rating_tenant_rls ON battle_rating USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY cheat_record_tenant_rls ON cheat_record USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);
CREATE POLICY vuln_source_read_rls ON vuln_source FOR SELECT
    USING (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT);
CREATE POLICY vuln_source_write_rls ON vuln_source FOR ALL
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT
        OR (tenant_id IS NULL AND NULLIF(current_setting('app.tenant_id', true), '')::BIGINT = 0))
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::BIGINT
        OR (tenant_id IS NULL AND NULLIF(current_setting('app.tenant_id', true), '')::BIGINT = 0));
CREATE POLICY vuln_problem_tenant_rls ON vuln_problem USING (tenant_id = current_setting('app.tenant_id')::BIGINT) WITH CHECK (tenant_id = current_setting('app.tenant_id')::BIGINT);

CREATE VIEW contest_ladder WITH (security_invoker = true) AS
WITH solve_teams AS (
    SELECT tenant_id, contest_id, team_id FROM solve_submission
    UNION
    SELECT tenant_id, contest_id, team_id FROM cheat_record WHERE action = 2
), best AS (
    SELECT DISTINCT ON (tenant_id, contest_id, team_id, problem_seq)
           tenant_id, contest_id, team_id, problem_seq, score, submitted_at
    FROM solve_submission
    WHERE passed
    ORDER BY tenant_id, contest_id, team_id, problem_seq, score DESC, submitted_at ASC, id ASC
), solved AS (
    SELECT tenant_id, contest_id, team_id, sum(score) AS score,
           count(*)::int AS solved_count, max(submitted_at) AS last_solve_at
    FROM best
    GROUP BY tenant_id, contest_id, team_id
), penalties AS (
    SELECT tenant_id, contest_id, team_id, sum((evidence->>'penalty_score')::numeric) AS score
    FROM cheat_record WHERE action = 2
    GROUP BY tenant_id, contest_id, team_id
), scores AS (
    SELECT t.tenant_id, t.contest_id, t.team_id,
           greatest(coalesce(s.score, 0) - coalesce(p.score, 0), 0)::float8 AS score,
           coalesce(s.solved_count, 0)::int AS solved_count, s.last_solve_at
    FROM solve_teams t
    JOIN contest c ON (c.tenant_id, c.id) = (t.tenant_id, t.contest_id) AND c.mode = 1
    LEFT JOIN solved s ON (s.tenant_id, s.contest_id, s.team_id) = (t.tenant_id, t.contest_id, t.team_id)
    LEFT JOIN penalties p ON (p.tenant_id, p.contest_id, p.team_id) = (t.tenant_id, t.contest_id, t.team_id)
    UNION ALL
    SELECT r.tenant_id, r.contest_id, r.team_id, r.score, 0::int, NULL::timestamptz
    FROM battle_rating r
    JOIN contest c ON (c.tenant_id, c.id) = (r.tenant_id, r.contest_id) AND c.mode = 2
)
SELECT s.tenant_id, s.contest_id, s.team_id, s.score, s.solved_count, s.last_solve_at::timestamptz AS last_solve_at,
       row_number() OVER (PARTITION BY s.tenant_id, s.contest_id
           ORDER BY s.score DESC, s.solved_count DESC, s.last_solve_at ASC NULLS LAST, s.team_id ASC)::int AS rank
FROM scores s
WHERE NOT EXISTS (
    SELECT 1 FROM cheat_record cr
    WHERE (cr.tenant_id, cr.contest_id, cr.team_id) = (s.tenant_id, s.contest_id, s.team_id) AND cr.action = 3
);

CREATE INDEX IF NOT EXISTS idx_contest_problem_content ON contest_problem(tenant_id, item_id);
CREATE INDEX IF NOT EXISTS idx_vuln_problem_content ON vuln_problem(tenant_id, content_item_id) WHERE content_item_id IS NOT NULL;
