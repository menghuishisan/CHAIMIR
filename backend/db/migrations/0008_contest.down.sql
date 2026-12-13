-- 0008_contest.down.sql 回滚 M8 竞赛模块自有表和 RLS 策略。
DROP VIEW IF EXISTS contest_ladder;
DROP POLICY IF EXISTS vuln_problem_tenant_rls ON vuln_problem;
DROP POLICY IF EXISTS vuln_source_write_rls ON vuln_source;
DROP POLICY IF EXISTS vuln_source_read_rls ON vuln_source;
DROP POLICY IF EXISTS cheat_record_tenant_rls ON cheat_record;
DROP POLICY IF EXISTS battle_rating_tenant_rls ON battle_rating;
DROP POLICY IF EXISTS battle_match_tenant_rls ON battle_match;
DROP POLICY IF EXISTS battle_entry_tenant_rls ON battle_entry;
DROP POLICY IF EXISTS solve_submission_tenant_rls ON solve_submission;
DROP POLICY IF EXISTS team_member_tenant_rls ON team_member;
DROP POLICY IF EXISTS contest_access_grant_tenant_rls ON contest_access_grant;
DROP POLICY IF EXISTS team_tenant_rls ON team;
DROP POLICY IF EXISTS contest_problem_tenant_rls ON contest_problem;
DROP POLICY IF EXISTS contest_tenant_rls ON contest;
DROP POLICY IF EXISTS contest_safety_incident_tenant_rls ON contest_safety_incident;
DROP POLICY IF EXISTS contest_safety_notification_tenant_rls ON contest_safety_notification;

DROP INDEX IF EXISTS uniq_vuln_problem_source_external;
DROP INDEX IF EXISTS idx_contest_access_grant_subject;
DROP INDEX IF EXISTS idx_contest_access_grant_sandbox;

DROP TABLE IF EXISTS vuln_problem;
DROP TABLE IF EXISTS vuln_source;
DROP TABLE IF EXISTS cheat_record;
DROP TABLE IF EXISTS battle_rating;
DROP TABLE IF EXISTS battle_match;
DROP TABLE IF EXISTS battle_entry;
DROP TABLE IF EXISTS solve_submission;
DROP TABLE IF EXISTS contest_access_grant;
DROP TABLE IF EXISTS team_member;
DROP TABLE IF EXISTS team;
DROP TABLE IF EXISTS contest_problem;
DROP FUNCTION IF EXISTS enforce_contest_problem_editable();
DROP TABLE IF EXISTS contest_safety_notification;
DROP TABLE IF EXISTS contest_safety_incident;
DROP TABLE IF EXISTS contest;
