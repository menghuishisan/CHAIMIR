-- contest.sql 定义 M8 竞赛模块的 sqlc 查询,仅访问竞赛模块自有表。
-- name: CreateContest :one
INSERT INTO contest (id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 1, now(), now())
RETURNING id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at;

-- name: CompleteAutoArchiveContest :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.archive_lease_until
    FROM contest AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(contest_id) AND owned.status = 5 AND owned.safety_pause_started_at IS NULL
      AND owned.archive_lease_token = sqlc.arg(lease_token)
      AND NOT EXISTS (
          SELECT 1 FROM battle_match m
          WHERE m.tenant_id = owned.tenant_id AND m.contest_id = owned.id
            AND (m.status IN (1, 2) OR (m.status IN (3, 4, 5) AND m.finalized_at IS NULL))
     )
      AND NOT EXISTS (
          SELECT 1 FROM solve_submission s
          WHERE s.tenant_id = owned.tenant_id AND s.contest_id = owned.id AND s.judge_status = 1
     )
    FOR UPDATE OF owned
)
UPDATE contest AS t
SET status = 6, archive_lease_token = '', archive_lease_until = NULL, updated_at = now()
FROM current_lease l
WHERE t.id = l.id AND l.archive_lease_until > clock_timestamp();

-- name: RenewContestArchiveLease :execrows
-- 先取得行锁再读实时时钟；UPDATE 等锁前计算的有效性不能用于续租。
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.archive_lease_until
    FROM contest AS owned
    WHERE owned.tenant_id = sqlc.arg(tenant_id) AND owned.id = sqlc.arg(contest_id) AND owned.status = 5 AND owned.safety_pause_started_at IS NULL
      AND owned.archive_lease_token = sqlc.arg(lease_token)
    FOR UPDATE OF owned
)
UPDATE contest AS c
SET archive_lease_until = sqlc.arg(lease_until)::timestamptz
FROM current_lease l
WHERE c.id = l.id AND l.archive_lease_until > clock_timestamp()
  AND sqlc.arg(lease_until)::timestamptz > clock_timestamp();

-- name: ClaimManualArchiveContest :one
-- 已结束竞赛的人工归档和自动归档共用同一租约栅栏,避免并发生成不同最终快照。
UPDATE contest AS c
SET archive_lease_token = sqlc.arg(lease_token), archive_lease_until = sqlc.arg(lease_until)::timestamptz, updated_at = now()
WHERE c.tenant_id = sqlc.arg(tenant_id) AND c.id = sqlc.arg(contest_id) AND c.status = 5 AND c.safety_pause_started_at IS NULL
  AND (c.archive_lease_until IS NULL OR c.archive_lease_until <= sqlc.arg(stale_before)::timestamptz)
  AND NOT EXISTS (
      SELECT 1 FROM battle_match m
      WHERE m.tenant_id = c.tenant_id AND m.contest_id = c.id
        AND (m.status IN (1, 2) OR (m.status IN (3, 4, 5) AND m.finalized_at IS NULL))
 )
  AND NOT EXISTS (
      SELECT 1 FROM solve_submission s
      WHERE s.tenant_id = c.tenant_id AND s.contest_id = c.id AND s.judge_status = 1
 )
RETURNING c.id, c.tenant_id, c.created_at, c.archive_lease_token, c.archive_lease_until;

-- name: GetContest :one
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest
WHERE tenant_id = $1 AND id = $2;

-- name: GetContestForUpdate :one
-- 编排保存和人工状态流转共用赛事父行锁,读取等待后的最新状态。
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: FindPublishedContestTenant :one
-- 学生入口允许跨校发现已发布竞赛,但只返回竞赛所属租户;后续读写仍必须进入该租户事务。
SELECT tenant_id
FROM contest
WHERE id = $1  AND status BETWEEN 2 AND 6;

-- name: FindContestForSandboxSecurityRevoke :one
-- M2 安全撤销按来源闭包定位赛事并锁住父行；来源可能是解题环境、解题提交或对抗对局。
SELECT c.id, c.tenant_id, c.organizer_id, c.name, c.mode, c.match_mode, c.team_mode, c.signup_start, c.signup_end, c.start_at, c.end_at, c.freeze_minutes, c.status, (c.safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, c.safety_pause_started_at, c.safety_pause_event_id, c.is_leaderboard_push_pending, c.archive_lease_token, c.archive_lease_until, c.created_at, c.updated_at
FROM contest c
WHERE c.tenant_id = sqlc.arg(tenant_id)::bigint  AND c.status BETWEEN 2 AND 5
  AND (EXISTS (SELECT 1 FROM contest_access_grant g WHERE g.tenant_id = c.tenant_id AND g.contest_id = c.id AND (g.source_ref = sqlc.arg(source_ref)::text OR g.source_ref = sqlc.arg(scope_ref)::text))
    OR EXISTS (SELECT 1 FROM solve_submission s WHERE s.tenant_id = c.tenant_id AND s.contest_id = c.id AND s.id = ANY(sqlc.arg(submission_ids)::bigint[]) AND (('contest:' || extract(year FROM s.submitted_at AT TIME ZONE 'UTC')::int || ':submission:' || s.id)::text = sqlc.arg(source_ref)::text OR ('contest:' || extract(year FROM s.submitted_at AT TIME ZONE 'UTC')::int || ':submission:' || s.id)::text = sqlc.arg(scope_ref)::text))
    OR EXISTS (SELECT 1 FROM battle_match m WHERE m.tenant_id = c.tenant_id AND m.contest_id = c.id AND m.id = ANY(sqlc.arg(battle_ids)::bigint[]) AND (('contest:' || extract(year FROM m.matched_at AT TIME ZONE 'UTC')::int || ':battle:' || m.id)::text = sqlc.arg(source_ref)::text OR ('contest:' || extract(year FROM m.matched_at AT TIME ZONE 'UTC')::int || ':battle:' || m.id)::text = sqlc.arg(scope_ref)::text)))
ORDER BY c.id
LIMIT 1
FOR UPDATE;

-- name: PauseContestForSandboxSecurityRevoke :one
UPDATE contest
SET safety_pause_started_at = sqlc.arg(paused_at)::timestamptz, safety_pause_event_id = sqlc.arg(event_id)::text, updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND id = sqlc.arg(contest_id)::bigint  AND safety_pause_started_at IS NULL AND status BETWEEN 2 AND 5
RETURNING id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at;

-- name: RecordContestSafetyIncident :execrows
INSERT INTO contest_safety_incident (tenant_id, event_id, contest_id, sandbox_id, source_ref, scope_ref, occurred_at)
VALUES (sqlc.arg(tenant_id)::bigint, sqlc.arg(event_id)::text, sqlc.arg(contest_id)::bigint, sqlc.arg(sandbox_id)::bigint, sqlc.arg(source_ref)::text, sqlc.arg(scope_ref)::text, sqlc.arg(occurred_at)::timestamptz)
ON CONFLICT (tenant_id, event_id) DO NOTHING;

-- name: ListOpenContestSafetyIncidents :many
SELECT tenant_id, event_id, contest_id, sandbox_id, source_ref, scope_ref, occurred_at
FROM contest_safety_incident
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND contest_id = sqlc.arg(contest_id)::bigint AND resolved_at IS NULL
ORDER BY occurred_at, event_id
FOR UPDATE;

-- name: ResolveOpenContestSafetyIncidents :execrows
UPDATE contest_safety_incident
SET resolved_at = sqlc.arg(resolved_at)::timestamptz, resolution = sqlc.arg(resolution)::smallint, resolved_by = sqlc.arg(resolved_by)::bigint, paused_seconds = sqlc.arg(paused_seconds)::numeric(20,9)
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND contest_id = sqlc.arg(contest_id)::bigint AND resolved_at IS NULL;

-- name: CreateContestSafetyNotification :exec
INSERT INTO contest_safety_notification (tenant_id, contest_id, event_id, notice_kind, recipient_tenant_id, audience, payload)
VALUES (sqlc.arg(tenant_id)::bigint, sqlc.arg(contest_id)::bigint, sqlc.arg(event_id)::text, sqlc.arg(notice_kind)::smallint, sqlc.arg(recipient_tenant_id)::bigint, sqlc.arg(audience)::smallint, sqlc.arg(payload)::jsonb);

-- name: ListPendingContestSafetyNotifications :many
SELECT n.id, n.tenant_id
FROM contest_safety_notification n
WHERE n.published_at IS NULL AND n.attempt_count < sqlc.arg(max_attempts)::int
  AND n.next_attempt_at <= sqlc.arg(now_at)::timestamptz
  AND NOT EXISTS (
      SELECT 1 FROM contest_safety_notification earlier
      WHERE earlier.tenant_id = n.tenant_id AND earlier.contest_id = n.contest_id
        AND earlier.recipient_tenant_id = n.recipient_tenant_id AND earlier.audience = n.audience
        AND earlier.published_at IS NULL AND earlier.id < n.id
 )
ORDER BY n.id LIMIT sqlc.arg(page_limit)::int;

-- name: LockPendingContestSafetyNotification :one
SELECT id, payload FROM contest_safety_notification
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND id = sqlc.arg(id)::bigint
  AND published_at IS NULL AND attempt_count < sqlc.arg(max_attempts)::int
  AND next_attempt_at <= sqlc.arg(now_at)::timestamptz
FOR UPDATE SKIP LOCKED;

-- name: CompleteContestSafetyNotificationAttempt :execrows
UPDATE contest_safety_notification
SET attempt_count = attempt_count + 1, last_error = sqlc.arg(last_error)::text,
    next_attempt_at = sqlc.arg(next_attempt_at)::timestamptz,
    published_at = CASE WHEN sqlc.arg(published)::boolean THEN clock_timestamp() ELSE NULL END
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND id = sqlc.arg(id)::bigint AND published_at IS NULL;

-- name: RetryFailedContestSafetyNotifications :execrows
UPDATE contest_safety_notification
SET attempt_count = 0, next_attempt_at = clock_timestamp()
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND contest_id = sqlc.arg(contest_id)::bigint
  AND published_at IS NULL AND attempt_count >= sqlc.arg(max_attempts)::int;

-- name: ResumeContestAfterSafetyPause :one
UPDATE contest
SET end_at = end_at + (sqlc.arg(compensated_seconds)::double precision * INTERVAL '1 second'),
    status = CASE
        WHEN end_at + (sqlc.arg(compensated_seconds)::double precision * INTERVAL '1 second') <= sqlc.arg(resumed_at)::timestamptz THEN 5
        WHEN freeze_minutes > 0 AND end_at + (sqlc.arg(compensated_seconds)::double precision * INTERVAL '1 second')
             <= sqlc.arg(resumed_at)::timestamptz + freeze_minutes * INTERVAL '1 minute' THEN 4
        ELSE 3
    END,
    safety_pause_started_at = NULL, safety_pause_event_id = '', updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND id = sqlc.arg(contest_id)::bigint AND safety_pause_started_at IS NOT NULL AND status IN (3, 4, 5)
RETURNING id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at;

-- name: FindTeamTenant :one
SELECT tenant_id
FROM team
WHERE id = $1;

-- name: FindBattleMatchTenant :one
SELECT tenant_id
FROM battle_match
WHERE id = $1;

-- name: ListContests :many
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name), lower(sqlc.arg(keyword)::text)) > 0)
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountContests :one
SELECT COUNT(*)::bigint
FROM contest
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name), lower(sqlc.arg(keyword)::text)) > 0);

-- name: ListStudentContests :many
-- 本校或当前成员的跨校正式赛事；调用方绑定会话租户与账号，不接受客户端指定身份。
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest c
WHERE c.status BETWEEN 2 AND 6
  AND (c.tenant_id = sqlc.arg(tenant_id)::bigint OR EXISTS (
    SELECT 1 FROM team t
    JOIN team_member tm ON tm.tenant_id = t.tenant_id AND tm.team_id = t.id
    WHERE t.tenant_id = c.tenant_id AND t.contest_id = c.id
      AND tm.member_tenant_id = sqlc.arg(tenant_id)::bigint
      AND tm.account_id = sqlc.arg(account_id)::bigint
 ))
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name), lower(sqlc.arg(keyword)::text)) > 0)
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountStudentContests :one
SELECT COUNT(*)::bigint
FROM contest c
WHERE c.status BETWEEN 2 AND 6
  AND (c.tenant_id = sqlc.arg(tenant_id)::bigint OR EXISTS (
    SELECT 1 FROM team t
    JOIN team_member tm ON tm.tenant_id = t.tenant_id AND tm.team_id = t.id
    WHERE t.tenant_id = c.tenant_id AND t.contest_id = c.id
      AND tm.member_tenant_id = sqlc.arg(tenant_id)::bigint
      AND tm.account_id = sqlc.arg(account_id)::bigint
 ))
  AND (sqlc.arg(status)::smallint = 0 OR status = sqlc.arg(status)::smallint)
  AND (sqlc.arg(keyword)::text = '' OR strpos(lower(name), lower(sqlc.arg(keyword)::text)) > 0);

-- name: UpdateContest :one
UPDATE contest
SET name = $3,
    mode = $4,
    match_mode = $5,
    team_mode = $6,
    signup_start = $7,
    signup_end = $8,
    start_at = $9,
    end_at = $10,
    freeze_minutes = $11,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status IN (1, 2)
RETURNING id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at;

-- name: SetContestStatus :one
UPDATE contest
SET status = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2  AND safety_pause_started_at IS NULL
RETURNING id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at;

-- name: ListContestLifecycleTenantIDs :many
-- 维护连接只定位学校；状态与审计交由该校普通租户事务提交。
SELECT DISTINCT tenant_id
FROM contest
WHERE (
    (safety_pause_started_at IS NULL AND status IN (2, 3, 4) AND end_at <= $1)
    OR (safety_pause_started_at IS NULL AND status = 2 AND start_at <= $1 AND end_at > $1)
    OR (safety_pause_started_at IS NULL AND status = 3 AND freeze_minutes > 0 AND end_at > $1
        AND end_at - (freeze_minutes * INTERVAL '1 minute') <= $1)
)
ORDER BY tenant_id;

-- name: ListContestsDueToRun :many
-- 后台生命周期扫描只推进仍处于报名中的赛事;已越过结束时间的赛事由结束扫描直接收口。
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest
WHERE safety_pause_started_at IS NULL AND status = 2 AND start_at <= $1 AND end_at > $1
ORDER BY start_at ASC, id ASC
FOR UPDATE SKIP LOCKED;

-- name: ListContestsDueToFreeze :many
-- 封榜窗口由服务端按 freeze_minutes 计算,不接受前端自行推进状态。
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest
WHERE safety_pause_started_at IS NULL AND status = 3 AND freeze_minutes > 0
  AND end_at > $1
  AND end_at - (freeze_minutes * INTERVAL '1 minute') <= $1
ORDER BY end_at ASC, id ASC
FOR UPDATE SKIP LOCKED;

-- name: ListContestsDueToEnd :many
-- 报名中、进行中和封榜中的赛事过了结束时间都必须进入结束态,避免学生入口长期显示报名中。
SELECT id, tenant_id, organizer_id, name, mode, match_mode, team_mode, signup_start, signup_end, start_at, end_at, freeze_minutes, status, (safety_pause_started_at IS NOT NULL)::boolean AS safety_paused, safety_pause_started_at, safety_pause_event_id, is_leaderboard_push_pending, archive_lease_token, archive_lease_until, created_at, updated_at
FROM contest
WHERE safety_pause_started_at IS NULL AND status IN (2, 3, 4) AND end_at <= $1
ORDER BY end_at ASC, id ASC
FOR UPDATE SKIP LOCKED;

-- name: UpsertContestProblem :one
INSERT INTO contest_problem (tenant_id, contest_id, item_id, score, min_score, decay_per_solve, battle_rule, seq, composition_digest)
VALUES ($1, $2, $3, $4, sqlc.narg(min_score)::int, sqlc.narg(decay_per_solve)::int, $5, $6, $7)
ON CONFLICT (tenant_id, contest_id, item_id) DO UPDATE
SET score = EXCLUDED.score,
    min_score = EXCLUDED.min_score,
    decay_per_solve = EXCLUDED.decay_per_solve,
    battle_rule = EXCLUDED.battle_rule,
    seq = EXCLUDED.seq,
    composition_digest = EXCLUDED.composition_digest
RETURNING tenant_id, contest_id, item_id, score, min_score, decay_per_solve, battle_rule, seq, composition_digest;

-- name: GetContestProblem :one
SELECT tenant_id, contest_id, item_id, score, min_score, decay_per_solve, battle_rule, seq, composition_digest
FROM contest_problem
WHERE tenant_id = $1 AND contest_id = $2 AND seq = $3;

-- name: ListContestProblems :many
SELECT tenant_id, contest_id, item_id, score, min_score, decay_per_solve, battle_rule, seq, composition_digest
FROM contest_problem
WHERE tenant_id = $1 AND contest_id = $2
ORDER BY seq ASC;

-- name: CreateTeam :one
INSERT INTO team (id, tenant_id, contest_id, name, invite_code, status)
VALUES ($1, $2, $3, $4, $5, 1)
RETURNING id, tenant_id, contest_id, name, invite_code, status;

-- name: GetTeam :one
SELECT id, tenant_id, contest_id, name, invite_code, status
FROM team
WHERE tenant_id = $1 AND id = $2;

-- name: ListTeamNamesByIDs :many
-- 榜单与成绩快照只存 team_id:读取时按当前页的队伍编号一次取队名(引用不拷贝,快照里不存名字)。
SELECT id, name
FROM team
WHERE tenant_id = sqlc.arg(tenant_id) AND contest_id = sqlc.arg(contest_id) AND id = ANY(sqlc.arg(team_ids)::bigint[]);

-- name: GetTeamByInviteCode :one
SELECT id, tenant_id, contest_id, name, invite_code, status
FROM team
WHERE tenant_id = $1 AND contest_id = $2 AND invite_code = $3;

-- name: GetTeamForAccount :one
SELECT t.id, t.tenant_id, t.contest_id, t.name, t.invite_code, t.status
FROM team t
JOIN team_member m ON m.tenant_id = t.tenant_id AND m.team_id = t.id
WHERE t.tenant_id = $1 AND t.contest_id = $2 AND m.member_tenant_id = $3 AND m.account_id = $4
ORDER BY t.id DESC
LIMIT 1;

-- name: LockTeam :one
UPDATE team
SET status = 2
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, contest_id, name, invite_code, status;

-- name: LockContestTeams :exec
UPDATE team
SET status = 2
WHERE tenant_id = $1 AND contest_id = $2 AND status = 1;

-- name: AddTeamMember :one
INSERT INTO team_member (tenant_id, team_id, account_id, member_tenant_id, is_leader)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, team_id, member_tenant_id, account_id) DO UPDATE SET is_leader = team_member.is_leader OR EXCLUDED.is_leader
RETURNING tenant_id, team_id, account_id, member_tenant_id, is_leader;

-- name: ListTeamMembers :many
SELECT tenant_id, team_id, account_id, member_tenant_id, is_leader
FROM team_member
WHERE tenant_id = $1 AND team_id = $2
ORDER BY is_leader DESC, member_tenant_id, account_id;

-- name: ListContestParticipantAccounts :many
SELECT DISTINCT member_tenant_id, account_id
FROM team_member tm
JOIN team t ON t.tenant_id = tm.tenant_id AND t.id = tm.team_id
WHERE t.tenant_id = sqlc.arg(tenant_id)::bigint AND t.contest_id = sqlc.arg(contest_id)::bigint
ORDER BY member_tenant_id, account_id;

-- name: GetContestAccessGrantForSubject :one
SELECT id, tenant_id, contest_id, team_id, sandbox_id, member_tenant_id, member_account_id, capabilities, source_ref, grant_version, status, expires_at
FROM contest_access_grant
WHERE tenant_id = $1 AND sandbox_id = $2 AND member_tenant_id = $3 AND member_account_id = $4;

-- name: FindContestAccessGrantForSubject :one
-- M8 网关跨租户读取当前成员的唯一沙箱授权；只在受控特权事务中使用。
SELECT id, tenant_id, contest_id, team_id, sandbox_id, member_tenant_id, member_account_id, capabilities, source_ref, grant_version, status, expires_at
FROM contest_access_grant
WHERE sandbox_id = $1 AND member_tenant_id = $2 AND member_account_id = $3;

-- name: UpsertContestAccessGrant :one
-- 重复准备环境复用未变化的授权版本;权限、来源、状态或有效期变化才使旧主体失效。
INSERT INTO contest_access_grant (id, tenant_id, contest_id, team_id, sandbox_id, member_tenant_id, member_account_id, capabilities, source_ref, grant_version, status, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1, 1, $10)
ON CONFLICT (tenant_id, sandbox_id, member_tenant_id, member_account_id) DO UPDATE
SET capabilities = EXCLUDED.capabilities,
    source_ref = EXCLUDED.source_ref,
    grant_version = CASE
        WHEN (contest_access_grant.capabilities, contest_access_grant.source_ref, contest_access_grant.status, contest_access_grant.expires_at)
            IS DISTINCT FROM (EXCLUDED.capabilities, EXCLUDED.source_ref, EXCLUDED.status, EXCLUDED.expires_at)
        THEN contest_access_grant.grant_version + 1
        ELSE contest_access_grant.grant_version
    END,
    status = 1,
    expires_at = EXCLUDED.expires_at
RETURNING id, tenant_id, contest_id, team_id, sandbox_id, member_tenant_id, member_account_id, capabilities, source_ref, grant_version, status, expires_at;

-- name: RevokeContestAccessGrantsForSandbox :exec
UPDATE contest_access_grant
SET status = 2, grant_version = grant_version + 1
WHERE tenant_id = $1 AND sandbox_id = $2 AND status = 1;

-- name: ListContestAccessGrantsForContest :many
SELECT id, tenant_id, contest_id, team_id, sandbox_id, member_tenant_id, member_account_id, capabilities, source_ref, grant_version, status, expires_at
FROM contest_access_grant
WHERE tenant_id = $1 AND contest_id = $2
ORDER BY sandbox_id, id;

-- name: CreateSolveSubmission :one
INSERT INTO solve_submission (id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1, false, 0, $10, $11)
RETURNING id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at;

-- name: GetSolveSubmission :one
SELECT id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at
FROM solve_submission
WHERE tenant_id = $1 AND id = $2;

-- name: GetLatestSolveSubmission :one
SELECT id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at
FROM solve_submission
WHERE tenant_id = $1 AND contest_id = $2 AND problem_seq = $3 AND team_id = $4
ORDER BY submitted_at DESC, id DESC
LIMIT 1;

-- name: FindSolveSubmissionTenant :one
SELECT tenant_id
FROM solve_submission
WHERE id = $1;

-- name: GetSolveSubmissionByJudgeTask :one
SELECT s.id, s.tenant_id, s.contest_id, s.problem_seq, s.team_id, s.submitter_tenant_id, s.submitter_id, s.content_ref, s.judge_task_id, s.judge_status, s.passed, s.score, s.sandbox_id, s.submitted_at
FROM contest c
JOIN solve_submission s ON s.tenant_id = c.tenant_id AND s.contest_id = c.id
WHERE s.tenant_id = $1 AND s.judge_task_id = $2
FOR UPDATE OF c, s;

-- name: ListSolveSubmissionsToReconcile :many
SELECT id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at
FROM solve_submission
WHERE judge_status = 1 AND id > sqlc.arg(after_id)::bigint
  AND NOT EXISTS (SELECT 1 FROM contest c WHERE c.tenant_id = solve_submission.tenant_id AND c.id = solve_submission.contest_id AND c.safety_pause_started_at IS NOT NULL)
  AND submitted_at <= sqlc.arg(submitted_before)::timestamptz
ORDER BY id ASC
LIMIT sqlc.arg(page_limit)::int;

-- name: UpdateSolveSubmissionResult :one
UPDATE solve_submission
SET judge_status = $3,
    passed = $4,
    score = $5
WHERE tenant_id = $1 AND id = $2 AND judge_status = 1
RETURNING id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at;

-- name: MarkSolveSubmissionPendingForRejudge :one
UPDATE solve_submission
SET judge_status = 1, passed = false, score = 0
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(submission_id)
  AND judge_task_id = sqlc.arg(judge_task_id)::bigint AND judge_status IN (2, 3)
RETURNING id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id, submitter_id, content_ref, judge_task_id, judge_status, passed, score, sandbox_id, submitted_at;

-- name: ListRecentSolveTaskRefs :many
SELECT judge_task_id::text
FROM solve_submission
WHERE tenant_id = $1 AND contest_id = $2 AND problem_seq = $3 AND team_id = $4
  AND judge_task_id IS NOT NULL AND submitted_at >= now() - ($5::text || ' seconds')::interval
ORDER BY submitted_at DESC, id DESC;

-- name: ListSolveSubmissionSourceRefs :many
SELECT ('contest:' || extract(year FROM submitted_at AT TIME ZONE 'UTC')::int || ':submission:' || id)::text AS source_ref
FROM solve_submission
WHERE tenant_id = $1 AND contest_id = $2 AND problem_seq = $3
ORDER BY submitted_at DESC, id DESC;

-- name: RecentSolveCount :one
SELECT COUNT(*)::bigint
FROM solve_submission
WHERE tenant_id = $1 AND contest_id = $2 AND problem_seq = $3 AND team_id = $4 AND submitted_at >= now() - ($5::text || ' seconds')::interval;

-- name: SetBattleRating :execrows
INSERT INTO battle_rating (tenant_id, contest_id, team_id, score)
SELECT c.tenant_id, c.id, t.id, sqlc.arg(score)::float8
FROM contest c
JOIN team t ON (t.tenant_id, t.contest_id) = (c.tenant_id, c.id) AND t.id = sqlc.arg(team_id)
WHERE c.tenant_id = sqlc.arg(tenant_id) AND c.id = sqlc.arg(contest_id) AND c.mode = 2
ON CONFLICT (tenant_id, contest_id, team_id) DO UPDATE SET score = EXCLUDED.score;

-- name: GetBattleRating :one
SELECT score FROM battle_rating
WHERE tenant_id = $1 AND contest_id = $2 AND team_id = $3;

-- name: CountProblemSolvedTeams :one
SELECT COUNT(DISTINCT team_id)::bigint
FROM solve_submission
WHERE tenant_id = $1 AND contest_id = $2 AND problem_seq = $3 AND passed = true;

-- name: ListLadder :many
SELECT tenant_id, contest_id, team_id, score, solved_count, last_solve_at, rank
FROM contest_ladder
WHERE tenant_id = $1 AND contest_id = $2
ORDER BY rank ASC
LIMIT $3 OFFSET $4;

-- name: CountLadder :one
SELECT count(*)::bigint FROM contest_ladder
WHERE tenant_id = $1 AND contest_id = $2;

-- name: MarkLeaderboardPending :exec
UPDATE contest
SET is_leaderboard_push_pending = true
WHERE tenant_id = $1 AND id = $2;

-- name: ListPendingLeaderboardContests :many
SELECT id, tenant_id
FROM contest
WHERE is_leaderboard_push_pending  AND id > sqlc.arg(after_id)
ORDER BY id
LIMIT sqlc.arg(page_limit);

-- name: GetPendingLeaderboardContest :one
SELECT id, tenant_id, status
FROM contest
WHERE tenant_id = $1 AND id = $2 AND is_leaderboard_push_pending
FOR UPDATE;

-- name: CompleteLeaderboardPush :exec
UPDATE contest
SET is_leaderboard_push_pending = false
WHERE tenant_id = $1 AND id = $2;

-- name: NextBattleVersion :one
SELECT COALESCE(MAX(version_no), 0)::int + 1
FROM battle_entry
WHERE tenant_id = $1 AND contest_id = $2 AND problem_seq = $3 AND team_id = $4 AND role = $5;

-- name: CreateBattleEntry :one
INSERT INTO battle_entry (id, tenant_id, contest_id, problem_seq, team_id, role, artifact_ref, artifact_hash, version_no, submitted_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
RETURNING id, tenant_id, contest_id, problem_seq, team_id, role, artifact_ref, artifact_hash, version_no, true AS is_active, submitted_at;

-- name: ListBattleEntriesForTeam :many
SELECT entry.id, entry.tenant_id, entry.contest_id, entry.problem_seq, entry.team_id, entry.role,
       entry.artifact_ref, entry.artifact_hash, entry.version_no,
       entry.version_no = (
           SELECT MAX(latest.version_no)
           FROM battle_entry latest
           WHERE latest.tenant_id = entry.tenant_id AND latest.contest_id = entry.contest_id
             AND latest.problem_seq = entry.problem_seq AND latest.team_id = entry.team_id AND latest.role = entry.role
      ) AS is_active,
       entry.submitted_at
FROM battle_entry entry
WHERE entry.tenant_id = $1 AND entry.contest_id = $2 AND entry.team_id = $3
ORDER BY entry.submitted_at DESC, entry.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountBattleEntriesForTeam :one
SELECT count(*)
FROM battle_entry
WHERE tenant_id = $1 AND contest_id = $2 AND team_id = $3;

-- name: GetBattleEntry :one
SELECT entry.id, entry.tenant_id, entry.contest_id, entry.problem_seq, entry.team_id, entry.role,
       entry.artifact_ref, entry.artifact_hash, entry.version_no,
       entry.version_no = (
           SELECT MAX(latest.version_no)
           FROM battle_entry latest
           WHERE latest.tenant_id = entry.tenant_id AND latest.contest_id = entry.contest_id
             AND latest.problem_seq = entry.problem_seq AND latest.team_id = entry.team_id AND latest.role = entry.role
      ) AS is_active,
       entry.submitted_at
FROM battle_entry entry
WHERE entry.tenant_id = $1 AND entry.id = $2;

-- name: ListActiveBattleOpponents :many
WITH current_rank AS (
    SELECT COALESCE(score, $8::float8) AS score
    FROM battle_rating
    WHERE tenant_id = $1 AND contest_id = $2 AND team_id = $5
    LIMIT 1
)
SELECT be.id, be.tenant_id, be.contest_id, be.problem_seq, be.team_id, be.role, be.artifact_ref, be.artifact_hash, be.version_no, true AS is_active, be.submitted_at
FROM battle_entry be
LEFT JOIN battle_rating lr ON lr.tenant_id = be.tenant_id AND lr.contest_id = be.contest_id AND lr.team_id = be.team_id
WHERE be.tenant_id = $1 AND be.contest_id = $2 AND be.problem_seq = $3
  AND be.id <> $4 AND be.team_id <> $5
  AND NOT EXISTS (
      SELECT 1 FROM battle_entry newer
      WHERE newer.tenant_id = be.tenant_id AND newer.contest_id = be.contest_id
        AND newer.problem_seq = be.problem_seq AND newer.team_id = be.team_id
        AND newer.role = be.role AND newer.version_no > be.version_no
 )
ORDER BY
    CASE WHEN $6::smallint = 2 THEN ABS(COALESCE(lr.score, $8::float8) - COALESCE((SELECT score FROM current_rank), $8::float8)) ELSE 0 END ASC,
    be.submitted_at ASC,
    be.id ASC
LIMIT $7;

-- name: CreateBattleMatch :one
INSERT INTO battle_match (id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id, sandbox_id, judge_task_id, result, rating_a_before, rating_b_before, rating_delta, k_factor, replay_ref, status, matched_at, finished_at, lease_token, lease_until)
SELECT $1, $2, $3, $4, $5, $6, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 1, $7, NULL, '', NULL
WHERE EXISTS (
    SELECT 1 FROM contest c
    WHERE c.tenant_id = $2 AND c.id = $3 AND c.status IN (3, 4) AND c.safety_pause_started_at IS NULL AND c.end_at > now()
)
RETURNING id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id, sandbox_id, judge_task_id, result, rating_a_before, rating_b_before, rating_delta, k_factor, replay_ref, status, matched_at, finished_at, lease_token, lease_until, attempt_count, finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=battle_match.tenant_id AND e.id=battle_match.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=battle_match.tenant_id AND e.id=battle_match.entry_b_id)::bigint AS team_b_id;

-- name: ListUnfinishedBattleMatchesForReplay :many
SELECT m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id
FROM battle_match m
WHERE m.tenant_id = sqlc.arg(tenant_id)::bigint AND m.contest_id = sqlc.arg(contest_id)::bigint AND m.status IN (1, 2)
ORDER BY m.id ASC
FOR UPDATE;

-- name: SupersedeBattleMatchForReplay :execrows
UPDATE battle_match
SET status = 5, finished_at = clock_timestamp(), lease_token = '', lease_until = NULL
WHERE tenant_id = sqlc.arg(tenant_id)::bigint AND id = sqlc.arg(match_id)::bigint AND status IN (1, 2);

-- name: CreateReplayedBattleMatch :one
INSERT INTO battle_match (id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id, sandbox_id, judge_task_id, result, rating_a_before, rating_b_before, rating_delta, k_factor, replay_ref, status, matched_at, finished_at, lease_token, lease_until)
VALUES (sqlc.arg(id)::bigint, sqlc.arg(tenant_id)::bigint, sqlc.arg(contest_id)::bigint, sqlc.arg(problem_seq)::int, sqlc.arg(entry_a_id)::bigint, sqlc.arg(entry_b_id)::bigint, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 1, sqlc.arg(matched_at)::timestamptz, NULL, '', NULL)
RETURNING id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id, sandbox_id, judge_task_id, result, rating_a_before, rating_b_before, rating_delta, k_factor, replay_ref, status, matched_at, finished_at, lease_token, lease_until, attempt_count, finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=battle_match.tenant_id AND e.id=battle_match.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=battle_match.tenant_id AND e.id=battle_match.entry_b_id)::bigint AS team_b_id;

-- name: ExhaustUnstartedBattleMatches :many
-- 仅处理尚未提交 M3 的启动租约;已持有 judge_task_id 的对局由 M3 生命周期收敛。
WITH candidates AS (
    SELECT m.id AS match_id
    FROM contest c
    JOIN battle_match m ON m.tenant_id = c.tenant_id AND m.contest_id = c.id
    WHERE c.status IN (3, 4, 5) AND c.safety_pause_started_at IS NULL
      AND m.status = 2 AND m.judge_task_id IS NULL
      AND m.lease_until <= sqlc.arg(stale_before)::timestamptz
      AND m.attempt_count >= sqlc.arg(max_attempts)::int
    ORDER BY m.lease_until ASC, m.id ASC
    LIMIT sqlc.arg(page_limit)::int
    FOR UPDATE OF c, m SKIP LOCKED
)
UPDATE battle_match AS m
SET status = 4, finished_at = clock_timestamp(), lease_token = '', lease_until = NULL
FROM candidates candidate
WHERE m.id = candidate.match_id
RETURNING m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id;

-- name: ClaimPendingBattleMatchesAcrossTenants :many
WITH candidates AS (
    SELECT m.id AS match_id
    FROM contest c
    JOIN battle_match m ON m.tenant_id = c.tenant_id AND m.contest_id = c.id
    WHERE (c.status IN (3, 4) OR (c.status = 5 AND c.archive_lease_token = '')) AND c.safety_pause_started_at IS NULL
      AND m.attempt_count < sqlc.arg(max_attempts)::int
      AND (m.status = 1 OR (m.status = 2 AND m.judge_task_id IS NULL AND m.lease_until <= sqlc.arg(stale_before)::timestamptz))
    ORDER BY m.matched_at ASC
    LIMIT sqlc.arg(page_limit)::int
    FOR UPDATE OF c, m SKIP LOCKED
)
UPDATE battle_match m
SET status = 2,
    lease_token = sqlc.arg(lease_token),
    lease_until = sqlc.arg(lease_until)::timestamptz,
    attempt_count = m.attempt_count + 1
FROM candidates candidate
WHERE m.id = candidate.match_id
RETURNING m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id;

-- name: GetBattleMatch :one
SELECT m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id
FROM battle_match m
WHERE m.tenant_id = $1 AND m.id = $2;

-- name: LockBattleMatchByJudgeTask :one
-- 结算统一锁赛事和对局,同一赛事的 ELO 读取与回写串行完成。
SELECT m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id
FROM contest c
JOIN battle_match m ON m.tenant_id = c.tenant_id AND m.contest_id = c.id
WHERE m.tenant_id = $1 AND m.judge_task_id = $2
FOR UPDATE OF c, m;

-- name: ListBattleMatchesToReconcile :many
SELECT m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id
FROM battle_match m
WHERE ((m.status = 2 AND m.judge_task_id IS NOT NULL)
       OR (m.status IN (3, 4, 5) AND m.finalized_at IS NULL))
  AND NOT EXISTS (SELECT 1 FROM contest c WHERE c.tenant_id = m.tenant_id AND c.id = m.contest_id AND c.safety_pause_started_at IS NOT NULL)
  AND m.id > sqlc.arg(after_id)::bigint
  AND m.matched_at <= sqlc.arg(matched_before)::timestamptz
ORDER BY m.id ASC
LIMIT sqlc.arg(page_limit)::int;

-- name: ClaimBattleMatchFinalization :execrows
UPDATE battle_match
SET lease_token = sqlc.arg(lease_token), lease_until = sqlc.arg(lease_until)::timestamptz
WHERE tenant_id = $1 AND id = $2 AND status IN (3, 4, 5) AND finalized_at IS NULL
  AND (lease_token = '' OR lease_until <= now());

-- name: CompleteBattleMatchFinalization :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM battle_match AS owned
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status IN (3, 4, 5) AND owned.finalized_at IS NULL
      AND owned.lease_token = $3
    FOR UPDATE OF owned
)
UPDATE battle_match AS t
SET finalized_at = now(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp();

-- name: StartBattleMatch :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM contest c
    JOIN battle_match AS owned ON owned.tenant_id = c.tenant_id AND owned.contest_id = c.id
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $5
      AND c.safety_pause_started_at IS NULL
    FOR UPDATE OF c, owned
)
UPDATE battle_match AS t
SET sandbox_id = $3,
    judge_task_id = $4,
    status = 2,
    lease_token = '',
    lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id, t.tenant_id, t.contest_id, t.problem_seq, t.entry_a_id, t.entry_b_id, t.sandbox_id, t.judge_task_id, t.result, t.rating_a_before, t.rating_b_before, t.rating_delta, t.k_factor, t.replay_ref, t.status, t.matched_at, t.finished_at, t.lease_token, t.lease_until, t.attempt_count, t.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=t.tenant_id AND e.id=t.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=t.tenant_id AND e.id=t.entry_b_id)::bigint AS team_b_id;

-- name: RenewBattleMatchStartLease :execrows
-- 启动沙箱和提交判题期间仅由当前 token 续租,避免长时准备被其他 worker 重领。
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM contest c
    JOIN battle_match AS owned ON owned.tenant_id = c.tenant_id AND owned.contest_id = c.id
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2
      AND owned.judge_task_id IS NULL AND owned.lease_token = $3
      AND c.safety_pause_started_at IS NULL
    FOR UPDATE OF c, owned
)
UPDATE battle_match AS m
SET lease_until = sqlc.arg(lease_until)::timestamptz
FROM current_lease l
WHERE m.id = l.id AND l.lease_until > clock_timestamp()
  AND sqlc.arg(lease_until)::timestamptz > clock_timestamp();

-- name: ReleaseBattleMatchStartLease :execrows
WITH current_lease AS MATERIALIZED (
    SELECT owned.id
    FROM contest c
    JOIN battle_match AS owned ON owned.tenant_id = c.tenant_id AND owned.contest_id = c.id
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $3
      AND owned.judge_task_id IS NULL
    FOR UPDATE OF c, owned
)
UPDATE battle_match AS m
SET status = 1, lease_token = '', lease_until = NULL
FROM current_lease c
WHERE m.id = c.id;

-- name: ListBattleMatchesForTeam :many
-- 师生同一查询按视角过滤:传 team_id 只回该队参与的对局(学生视角),
-- 传 0 回本赛事全部对局(组织者监控视角)。不为教师另开一条同义查询。
SELECT m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id
FROM battle_match m
JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
WHERE m.tenant_id = $1 AND m.contest_id = $2
  AND (sqlc.arg(team_id)::bigint = 0 OR a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR m.status = sqlc.arg(status)::smallint)
ORDER BY m.matched_at DESC, m.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountBattleMatchesForTeam :one
SELECT count(*)::bigint
FROM battle_match m
JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
WHERE m.tenant_id = $1 AND m.contest_id = $2
  AND (sqlc.arg(team_id)::bigint = 0 OR a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR m.status = sqlc.arg(status)::smallint);

-- name: CountBattleMatchesByStatus :many
-- 对局列表的状态分段计数:视角与列表相同(组织者全部 / 学生本队),不套用状态筛选。
SELECT m.status, count(*)::bigint AS count
FROM battle_match m
JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
WHERE m.tenant_id = $1 AND m.contest_id = $2
  AND (sqlc.arg(team_id)::bigint = 0 OR a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint)
GROUP BY m.status;

-- name: ListBattleReplayMatchesForTeam :many
-- 回放只读取已完成对局，本队角色和版本直接取对局绑定的参战物。
WITH visible AS (
    SELECT
        m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, a.team_id AS team_a_id, b.team_id AS team_b_id,
        m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor,
        m.replay_ref, m.status, m.matched_at, m.finished_at,
        ROW_NUMBER() OVER (ORDER BY m.finished_at ASC, m.id ASC)::bigint AS sequence_no,
        CASE WHEN a.team_id = sqlc.arg(team_id)::bigint THEN 'a' ELSE 'b' END AS my_side,
        (CASE WHEN a.team_id = sqlc.arg(team_id)::bigint THEN a.id ELSE b.id END)::bigint AS entry_id,
        (CASE WHEN a.team_id = sqlc.arg(team_id)::bigint THEN a.role ELSE b.role END)::smallint AS entry_role,
        (CASE WHEN a.team_id = sqlc.arg(team_id)::bigint THEN a.version_no ELSE b.version_no END)::integer AS entry_version_no,
        (CASE WHEN a.team_id = sqlc.arg(team_id)::bigint THEN a.submitted_at ELSE b.submitted_at END)::timestamptz AS entry_submitted_at
    FROM battle_match m
    JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
    JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
    WHERE m.tenant_id = $1 AND m.contest_id = $2 AND m.status = 3
      AND (a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint)
)
SELECT id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id, team_a_id, team_b_id,
       sandbox_id, judge_task_id, result, rating_a_before, rating_b_before, rating_delta, k_factor, replay_ref,
       status, matched_at, finished_at, sequence_no, my_side,
       entry_id, entry_role, entry_version_no, entry_submitted_at
FROM visible
WHERE sequence_no > sqlc.arg(page_offset)::bigint
  AND sequence_no <= sqlc.arg(page_offset)::bigint + sqlc.arg(page_limit)::bigint
ORDER BY sequence_no ASC;

-- name: CountBattleReplayPendingForTeam :one
SELECT count(*)::bigint
FROM battle_match m
JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
WHERE m.tenant_id = $1 AND m.contest_id = $2 AND m.status IN (1, 2)
  AND (a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint);

-- name: CountBattleReplayCompletedForTeam :one
SELECT count(*)::bigint
FROM battle_match m
JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
WHERE m.tenant_id = $1 AND m.contest_id = $2 AND m.status = 3
  AND (a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint);

-- name: GetBattleReplayCheckpointForTeam :one
WITH visible AS (
    SELECT m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.finished_at, m.id,
           ROW_NUMBER() OVER (ORDER BY m.finished_at ASC, m.id ASC)::bigint AS sequence_no,
           CASE WHEN a.team_id = sqlc.arg(team_id)::bigint THEN 'a' ELSE 'b' END AS my_side
    FROM battle_match m
    JOIN battle_entry a ON a.tenant_id = m.tenant_id AND a.id = m.entry_a_id
    JOIN battle_entry b ON b.tenant_id = m.tenant_id AND b.id = m.entry_b_id
    WHERE m.tenant_id = $1 AND m.contest_id = $2 AND m.status = 3
      AND (a.team_id = sqlc.arg(team_id)::bigint OR b.team_id = sqlc.arg(team_id)::bigint)
)
SELECT
    count(*) FILTER (WHERE (my_side = 'a' AND result = 1) OR (my_side = 'b' AND result = 2))::int AS wins,
    count(*) FILTER (WHERE (my_side = 'a' AND result = 2) OR (my_side = 'b' AND result = 1))::int AS losses,
    count(*) FILTER (WHERE result = 3)::int AS draws,
    COALESCE(SUM(CASE
        WHEN my_side = 'a' THEN COALESCE(rating_delta, 0)
        ELSE COALESCE(-rating_delta, 0)
    END), 0)::float8 AS rating_delta,
    COALESCE((
        SELECT CASE
            WHEN v.my_side = 'a' THEN COALESCE(v.rating_a_before + v.rating_delta, 0)
            ELSE COALESCE(v.rating_b_before - v.rating_delta, 0)
        END
        FROM visible v
        WHERE v.sequence_no <= sqlc.arg(page_offset)::bigint
        ORDER BY v.sequence_no DESC
        LIMIT 1
   ), 0)::float8 AS rating
FROM visible
WHERE sequence_no <= sqlc.arg(page_offset)::bigint;

-- name: ListContestSandboxScopeRefsForArchive :many
SELECT scope_ref
FROM (
    SELECT g.source_ref AS scope_ref
    FROM contest_access_grant AS g
    WHERE g.tenant_id = $1 AND g.contest_id = $2 AND g.source_ref <> ''
    UNION
    SELECT ('contest:' || extract(year FROM m.matched_at AT TIME ZONE 'UTC')::int || ':battle:' || m.id)::text AS scope_ref
    FROM battle_match AS m
    WHERE m.tenant_id = $1 AND m.contest_id = $2
) AS sandbox_scopes
ORDER BY scope_ref ASC;

-- name: FinishBattleMatch :one
UPDATE battle_match AS m
SET sandbox_id = $3,
    judge_task_id = $4,
    result = $5,
    rating_a_before = sqlc.arg(rating_a_before)::double precision,
    rating_b_before = sqlc.arg(rating_b_before)::double precision,
    rating_delta = sqlc.arg(rating_delta)::double precision,
    k_factor = sqlc.arg(k_factor)::double precision,
    replay_ref = sqlc.arg(replay_ref)::text,
    status = 3,
    finished_at = clock_timestamp(), lease_token = '', lease_until = NULL
WHERE m.tenant_id = $1 AND m.id = $2 AND m.status = 2 AND m.judge_task_id = $4
  AND EXISTS (
      SELECT 1 FROM contest c
      WHERE c.tenant_id = m.tenant_id AND c.id = m.contest_id
        AND (c.status IN (3, 4) OR (c.status = 5 AND c.archive_lease_token = '')) AND c.safety_pause_started_at IS NULL
 )
RETURNING m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id;

-- name: FailBattleMatchStart :one
WITH current_lease AS MATERIALIZED (
    SELECT owned.id, owned.lease_until
    FROM contest c
    JOIN battle_match AS owned ON owned.tenant_id = c.tenant_id AND owned.contest_id = c.id
    WHERE owned.tenant_id = $1 AND owned.id = $2 AND owned.status = 2 AND owned.lease_token = $3
      AND owned.judge_task_id IS NULL
      AND c.safety_pause_started_at IS NULL
    FOR UPDATE OF c, owned
)
UPDATE battle_match AS t
SET status = 4, finished_at = clock_timestamp(), lease_token = '', lease_until = NULL
FROM current_lease l
WHERE t.id = l.id AND l.lease_until > clock_timestamp()
RETURNING t.id, t.tenant_id, t.contest_id, t.problem_seq, t.entry_a_id, t.entry_b_id, t.sandbox_id, t.judge_task_id, t.result, t.rating_a_before, t.rating_b_before, t.rating_delta, t.k_factor, t.replay_ref, t.status, t.matched_at, t.finished_at, t.lease_token, t.lease_until, t.attempt_count, t.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=t.tenant_id AND e.id=t.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=t.tenant_id AND e.id=t.entry_b_id)::bigint AS team_b_id;

-- name: FailBattleMatchByJudgeTask :one
UPDATE battle_match AS m
SET status = 4, finished_at = clock_timestamp(), lease_token = '', lease_until = NULL
WHERE m.tenant_id = $1 AND m.id = $2 AND m.status = 2 AND m.judge_task_id = $3
  AND EXISTS (
      SELECT 1 FROM contest c
      WHERE c.tenant_id = m.tenant_id AND c.id = m.contest_id
        AND (c.status IN (3, 4) OR (c.status = 5 AND c.archive_lease_token = '')) AND c.safety_pause_started_at IS NULL
 )
RETURNING m.id, m.tenant_id, m.contest_id, m.problem_seq, m.entry_a_id, m.entry_b_id, m.sandbox_id, m.judge_task_id, m.result, m.rating_a_before, m.rating_b_before, m.rating_delta, m.k_factor, m.replay_ref, m.status, m.matched_at, m.finished_at, m.lease_token, m.lease_until, m.attempt_count, m.finalized_at, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_a_id)::bigint AS team_a_id, (SELECT e.team_id FROM battle_entry e WHERE e.tenant_id=m.tenant_id AND e.id=m.entry_b_id)::bigint AS team_b_id;

-- name: UpsertLadderSnapshot :one
UPDATE contest
SET frozen_ranking = CASE WHEN sqlc.arg(snapshot_status)::smallint = 4 THEN sqlc.arg(ranking)::jsonb ELSE frozen_ranking END,
    frozen_at = CASE WHEN sqlc.arg(snapshot_status)::smallint = 4 THEN now() ELSE frozen_at END,
    archived_ranking = CASE WHEN sqlc.arg(snapshot_status)::smallint = 6 THEN sqlc.arg(ranking)::jsonb ELSE archived_ranking END,
    archived_at = CASE WHEN sqlc.arg(snapshot_status)::smallint = 6 THEN now() ELSE archived_at END
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(contest_id)
  AND sqlc.arg(snapshot_status)::smallint IN (4, 6)
RETURNING tenant_id, id AS contest_id, sqlc.arg(snapshot_status)::smallint AS snapshot_status,
       (CASE WHEN sqlc.arg(snapshot_status)::smallint = 4 THEN frozen_ranking ELSE archived_ranking END)::jsonb AS ranking,
       (CASE WHEN sqlc.arg(snapshot_status)::smallint = 4 THEN frozen_at ELSE archived_at END)::timestamptz AS generated_at;

-- name: GetLadderSnapshot :one
SELECT tenant_id, id AS contest_id, sqlc.arg(snapshot_status)::smallint AS snapshot_status,
       (CASE WHEN sqlc.arg(snapshot_status)::smallint = 4 THEN frozen_ranking ELSE archived_ranking END)::jsonb AS ranking,
       (CASE WHEN sqlc.arg(snapshot_status)::smallint = 4 THEN frozen_at ELSE archived_at END)::timestamptz AS generated_at
FROM contest
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(contest_id)
  AND ((sqlc.arg(snapshot_status)::smallint = 4 AND frozen_ranking IS NOT NULL)
       OR (sqlc.arg(snapshot_status)::smallint = 6 AND archived_ranking IS NOT NULL));

-- name: ListStudentContestRecords :many
SELECT c.id AS contest_id, t.id AS team_id, COALESCE(l.score::float8, 0)::float8 AS score,
       COALESCE(l.rank, 0)::int AS rank, c.name AS contest_name, c.status AS contest_status,
       CASE WHEN c.mode = 1 THEN COALESCE(l.solved_count, 0) ELSE 0 END AS solved_count,
       CASE WHEN c.mode = 1 THEN l.last_solve_at ELSE NULL::timestamptz END AS last_solve_at
FROM team_member tm
JOIN team t ON t.tenant_id = tm.tenant_id AND t.id = tm.team_id
JOIN contest c ON c.tenant_id = t.tenant_id AND c.id = t.contest_id
LEFT JOIN contest_ladder l ON l.tenant_id = t.tenant_id AND l.contest_id = t.contest_id AND l.team_id = t.id
WHERE tm.member_tenant_id = $1 AND tm.account_id = $2
  AND NOT EXISTS (
      SELECT 1 FROM cheat_record cr
      WHERE cr.tenant_id = t.tenant_id
        AND cr.contest_id = t.contest_id
        AND cr.team_id = t.id
        AND cr.action = 3
 )
ORDER BY c.end_at DESC, c.id DESC;

-- name: CreateCheatRecord :one
INSERT INTO cheat_record (id, tenant_id, contest_id, team_id, type, evidence, action, operator_id, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
RETURNING id, tenant_id, contest_id, team_id, type, evidence, action, operator_id, created_at;

-- name: ListCheatRecords :many
SELECT id, tenant_id, contest_id, team_id, type, evidence, action, operator_id, created_at
FROM cheat_record
WHERE tenant_id = $1 AND contest_id = $2
ORDER BY created_at DESC, id DESC
LIMIT $3 OFFSET $4;

-- name: CountCheatRecords :one
SELECT count(*)::bigint
FROM cheat_record
WHERE tenant_id = $1 AND contest_id = $2;

-- name: UpsertVulnSource :one
INSERT INTO vuln_source (id, tenant_id, type, name, config, default_level, enabled, last_sync_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, NULL)
ON CONFLICT (id) DO UPDATE
SET type = EXCLUDED.type,
    name = EXCLUDED.name,
    config = EXCLUDED.config,
    default_level = EXCLUDED.default_level,
    enabled = EXCLUDED.enabled
WHERE vuln_source.tenant_id IS NOT DISTINCT FROM EXCLUDED.tenant_id
RETURNING id, tenant_id, type, name, config, default_level, enabled, last_sync_at;

-- name: ListVulnSources :many
SELECT id, tenant_id, type, name, config, default_level, enabled, last_sync_at
FROM vuln_source
WHERE tenant_id IS NULL OR tenant_id = $1
ORDER BY tenant_id NULLS FIRST, id DESC;

-- name: GetVulnSource :one
SELECT id, tenant_id, type, name, config, default_level, enabled, last_sync_at
FROM vuln_source
WHERE (tenant_id = $1 OR tenant_id IS NULL) AND id = $2;

-- name: LockVulnSource :one
SELECT id, tenant_id, type, name, config, default_level, enabled, last_sync_at
FROM vuln_source
WHERE tenant_id IS NOT DISTINCT FROM $1 AND id = $2
FOR UPDATE;

-- name: MarkVulnSourceSynced :one
UPDATE vuln_source
SET last_sync_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, type, name, config, default_level, enabled, last_sync_at;

-- name: CreateVulnProblem :one
INSERT INTO vuln_problem (id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1)
RETURNING id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at;

-- name: UpdateVulnProblem :one
UPDATE vuln_problem
SET source_id = sqlc.narg(source_id)::bigint,
    external_ref = sqlc.narg(external_ref)::text,
    title = sqlc.arg(title),
    level = sqlc.arg(level),
    runtime_mode = sqlc.arg(runtime_mode),
    draft_body = sqlc.arg(draft_body),
    prevalidate_status = 1,
    prevalidate_detail = '{}'::jsonb,
    composition_digest = NULL,
    content_item_id = NULL,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND content_item_id IS NULL
  AND updated_at = sqlc.arg(expected_updated_at)::timestamptz
RETURNING id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at;

-- name: UpsertVulnProblem :one
INSERT INTO vuln_problem (id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, content_item_id, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, '{}'::jsonb, NULL, now())
ON CONFLICT (tenant_id, COALESCE(source_id, 0), external_ref) DO UPDATE
SET title = EXCLUDED.title,
    level = EXCLUDED.level,
    runtime_mode = EXCLUDED.runtime_mode,
    draft_body = EXCLUDED.draft_body,
    prevalidate_status = 1,
    prevalidate_detail = '{}'::jsonb,
    composition_digest = NULL,
    content_item_id = NULL,
    updated_at = GREATEST(clock_timestamp(), vuln_problem.updated_at + interval '1 microsecond')
WHERE vuln_problem.content_item_id IS NULL
RETURNING id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at;

-- name: GetVulnProblem :one
SELECT id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at
FROM vuln_problem
WHERE tenant_id = $1 AND id = $2;

-- name: ListVulnProblems :many
SELECT id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at
FROM vuln_problem
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(source_id)::bigint = 0 OR source_id = sqlc.arg(source_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR (content_item_id IS NULL AND sqlc.arg(status)::smallint = 1) OR (content_item_id IS NOT NULL AND sqlc.arg(status)::smallint = 2))
  AND (sqlc.arg(prevalidate_status)::smallint = 0 OR prevalidate_status = sqlc.arg(prevalidate_status)::smallint)
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int;

-- name: CountVulnProblemsByStatus :many
-- 漏洞题工坊的两组分段计数:按状态与预验证结果分组;两组都套用来源筛选,各自不套用本组筛选,
-- 但套用另一组的筛选(选了「草稿」后,验证结果的数字只数草稿)。
SELECT (CASE WHEN content_item_id IS NULL THEN 1 ELSE 2 END)::smallint AS status, prevalidate_status, COUNT(*)::bigint AS count
FROM vuln_problem
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(source_id)::bigint = 0 OR source_id = sqlc.arg(source_id)::bigint)
GROUP BY status, prevalidate_status;

-- name: CountVulnProblems :one
SELECT count(*)::bigint
FROM vuln_problem
WHERE tenant_id = sqlc.arg(tenant_id)::bigint
  AND (sqlc.arg(source_id)::bigint = 0 OR source_id = sqlc.arg(source_id)::bigint)
  AND (sqlc.arg(status)::smallint = 0 OR (content_item_id IS NULL AND sqlc.arg(status)::smallint = 1) OR (content_item_id IS NOT NULL AND sqlc.arg(status)::smallint = 2))
  AND (sqlc.arg(prevalidate_status)::smallint = 0 OR prevalidate_status = sqlc.arg(prevalidate_status)::smallint);

-- name: SetVulnProblemPrevalidate :one
UPDATE vuln_problem
SET prevalidate_status = $3,
    prevalidate_detail = $4,
    composition_digest = $5,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = $1 AND id = $2 AND content_item_id IS NULL
  AND updated_at = sqlc.arg(expected_updated_at)::timestamptz
RETURNING id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at;

-- name: FinalizeVulnProblem :one
UPDATE vuln_problem
SET content_item_id = $3, draft_body = '{}'::jsonb, composition_digest = NULL,
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE tenant_id = $1 AND id = $2 AND prevalidate_status = 2 AND content_item_id IS NULL
  AND updated_at = sqlc.arg(expected_updated_at)::timestamptz
RETURNING id, tenant_id, source_id, external_ref, title, level, runtime_mode, draft_body, prevalidate_status, prevalidate_detail, composition_digest, content_item_id, updated_at;

-- name: ContestStats :one
SELECT
    COUNT(*)::bigint AS contest_count,
    COALESCE(SUM(CASE WHEN status IN (2, 3, 4) THEN 1 ELSE 0 END), 0)::bigint AS active_contest_count,
    COALESCE((SELECT COUNT(DISTINCT tm.member_tenant_id::text || ':' || tm.account_id::text)::bigint FROM team_member tm WHERE tm.tenant_id = $1), 0)::bigint AS participant_count
FROM contest c
WHERE c.tenant_id = $1;

-- name: ClaimAutoArchiveContestsAcrossTenants :many
-- 归档只在没有待执行/执行中对局时取得租约;状态改为已结束后不再接受新对局。
WITH candidates AS (
    SELECT c.id
    FROM contest c
    WHERE c.safety_pause_started_at IS NULL
      AND ((c.status IN (3, 4) AND c.end_at <= now())
        OR (c.status = 5 AND (c.archive_lease_until IS NULL OR c.archive_lease_until <= sqlc.arg(stale_before)::timestamptz)))
      AND NOT EXISTS (
          SELECT 1 FROM battle_match m
          WHERE m.tenant_id = c.tenant_id AND m.contest_id = c.id
            AND (m.status IN (1, 2) OR (m.status IN (3, 4, 5) AND m.finalized_at IS NULL))
     )
      AND NOT EXISTS (
          SELECT 1 FROM solve_submission s
          WHERE s.tenant_id = c.tenant_id AND s.contest_id = c.id AND s.judge_status = 1
     )
    ORDER BY c.end_at ASC
    LIMIT sqlc.arg(page_limit)::int
    FOR UPDATE OF c SKIP LOCKED
)
UPDATE contest c
SET status = 5,
    archive_lease_token = sqlc.arg(lease_token),
    archive_lease_until = sqlc.arg(lease_until)::timestamptz,
    updated_at = now()
FROM candidates x
WHERE c.id = x.id
RETURNING c.id, c.tenant_id, c.created_at, c.archive_lease_token, c.archive_lease_until;
