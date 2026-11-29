// db maintenance 文件定义跨租户维护事务的模块角色与表权限单一真相源。
package db

import (
	"slices"
	"strings"
)

// MaintenancePolicy 描述一个模块维护角色及其允许执行的表操作。
type MaintenancePolicy struct {
	Module string
	Role   string
	Grants []TableGrant
}

type tableOperations string

const (
	readTable       tableOperations = "SELECT"
	appendTable     tableOperations = "INSERT"
	readAppend      tableOperations = "SELECT, INSERT"
	readUpdate      tableOperations = "SELECT, UPDATE"
	readUpdateErase tableOperations = "SELECT, UPDATE, DELETE"
	readWrite       tableOperations = "SELECT, INSERT, UPDATE"
	readWriteErase  tableOperations = "SELECT, INSERT, UPDATE, DELETE"
)

// TableGrant groups tables that have the same SQL operations. Operations are code-defined, never configuration input.
type TableGrant struct {
	Operations tableOperations
	Tables     []string
}

var maintenancePolicies = []MaintenancePolicy{
	{Module: "identity", Role: "chaimir_maintenance_identity", Grants: []TableGrant{
		{readWrite, []string{"platform_admin", "platform_auth_session", "tenant", "tenant_provision_outbox", "tenant_application"}},
		{readAppend, []string{"account", "account_role", "activation_code", "audit_log"}},
		{readTable, []string{"auth_session"}},
	}},
	{Module: "sandbox", Role: "chaimir_maintenance_sandbox", Grants: []TableGrant{
		{readWriteErase, []string{"runtime_image", "sandbox_composition_prepull"}},
		{readWrite, []string{"runtime", "tool", "sandbox_composition"}},
		{readUpdate, []string{"sandbox", "sandbox_recycle_outbox"}},
		{readTable, []string{"tenant_quota"}},
		{appendTable, []string{"audit_log"}},
	}},
	{Module: "judge", Role: "chaimir_maintenance_judge", Grants: []TableGrant{
		{readWrite, []string{"judger", "judge_event_outbox"}},
		{readUpdate, []string{"judge_task"}},
		{appendTable, []string{"audit_log"}},
	}},
	{Module: "sim", Role: "chaimir_maintenance_sim", Grants: []TableGrant{
		{readWrite, []string{"sim_package", "sim_package_review"}},
		{readTable, []string{"sim_share"}},
		{appendTable, []string{"audit_log"}},
	}},
	{Module: "teaching", Role: "chaimir_maintenance_teaching", Grants: []TableGrant{
		{readTable, []string{"chapter", "assignment", "assignment_item"}},
		{readUpdate, []string{"course", "lesson", "submission_judge_outbox", "teaching_grade_event_outbox"}},
		{readUpdateErase, []string{"course_grade_export_request"}},
	}},
	{Module: "experiment", Role: "chaimir_maintenance_experiment", Grants: []TableGrant{
		{readUpdate, []string{"experiment_instance", "experiment_event_outbox"}},
	}},
	{Module: "contest", Role: "chaimir_maintenance_contest", Grants: []TableGrant{
		{readTable, []string{"team", "team_member", "solve_submission", "contest_access_grant", "ladder_rank", "cheat_record"}},
		{readUpdate, []string{"contest", "battle_match"}},
		{readWrite, []string{"vuln_source"}},
		{appendTable, []string{"audit_log"}},
	}},
	{Module: "notify", Role: "chaimir_maintenance_notify", Grants: []TableGrant{
		{readUpdate, []string{"notification"}},
		{readAppend, []string{"system_announcement"}},
		{readTable, []string{"announcement_read"}},
		{appendTable, []string{"audit_log"}},
	}},
	{Module: "grade", Role: "chaimir_maintenance_grade", Grants: []TableGrant{
		{readUpdate, []string{"grade_lock_outbox", "academic_warning"}},
	}},
	{Module: "admin", Role: "chaimir_maintenance_admin", Grants: []TableGrant{
		{readWriteErase, []string{"audit_export_request"}},
		{readWrite, []string{"alert_rule", "platform_statistics"}},
		{readUpdate, []string{"alert_event"}},
		{readAppend, []string{"backup_record", "transfer_task"}},
		{appendTable, []string{"audit_log"}},
	}},
	{Module: "transfer", Role: "chaimir_maintenance_transfer", Grants: []TableGrant{
		{readUpdate, []string{"transfer_task"}},
	}},
}

// MaintenancePolicies 返回模块维护策略副本,供部署期授权与测试共同校验。
func MaintenancePolicies() []MaintenancePolicy {
	out := make([]MaintenancePolicy, len(maintenancePolicies))
	for index, policy := range maintenancePolicies {
		out[index] = policy.clone()
	}
	return out
}

// MaintenancePolicyForModule 返回规范化模块名对应的维护策略副本。
func MaintenancePolicyForModule(module string) (MaintenancePolicy, bool) {
	module = strings.TrimSpace(module)
	for _, policy := range maintenancePolicies {
		if policy.Module == module {
			return policy.clone(), true
		}
	}
	return MaintenancePolicy{}, false
}

func (p MaintenancePolicy) clone() MaintenancePolicy {
	p.Grants = slices.Clone(p.Grants)
	for i := range p.Grants {
		p.Grants[i].Tables = slices.Clone(p.Grants[i].Tables)
	}
	return p
}
