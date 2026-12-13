DROP POLICY IF EXISTS judge_event_outbox_tenant_rls ON judge_event_outbox;
DROP POLICY IF EXISTS judge_result_tenant_rls ON judge_result;
DROP POLICY IF EXISTS judge_task_tenant_rls ON judge_task;

DROP TABLE IF EXISTS judge_event_outbox;
DROP TABLE IF EXISTS judge_result;
DROP TABLE IF EXISTS judge_task;
DROP FUNCTION IF EXISTS enforce_judge_task_composition_identity();
DROP TABLE IF EXISTS judger;
