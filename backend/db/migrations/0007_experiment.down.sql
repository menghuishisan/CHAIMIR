-- 0007_experiment.down.sql 回滚 M7 实验模块自有表和 RLS 策略。
DROP TRIGGER IF EXISTS experiment_composition_delete_restrict ON sandbox_composition;
DROP FUNCTION IF EXISTS restrict_experiment_composition_delete();
DROP POLICY IF EXISTS experiment_event_outbox_tenant_rls ON experiment_event_outbox;
DROP POLICY IF EXISTS experiment_report_tenant_rls ON experiment_report;
DROP POLICY IF EXISTS checkpoint_result_tenant_rls ON checkpoint_result;
DROP POLICY IF EXISTS group_member_tenant_rls ON group_member;
DROP POLICY IF EXISTS experiment_group_tenant_rls ON experiment_group;
DROP POLICY IF EXISTS experiment_instance_tenant_rls ON experiment_instance;
DROP POLICY IF EXISTS experiment_tenant_rls ON experiment;

DROP TABLE IF EXISTS experiment_event_outbox;
DROP VIEW IF EXISTS experiment_instance_score;
DROP TABLE IF EXISTS experiment_report;
DROP TABLE IF EXISTS checkpoint_result;
DROP TABLE IF EXISTS experiment_instance;
DROP TABLE IF EXISTS group_member;
DROP TABLE IF EXISTS experiment_group;
DROP TABLE IF EXISTS experiment;
DROP FUNCTION IF EXISTS validate_experiment_composition_references();
