// db maintenance 文件定义跨租户维护事务的模块角色与表权限单一真相源。
package db

import (
	"slices"
	"strings"
)

// MaintenancePolicy 描述一个模块维护角色及其唯一允许访问的表集合。
type MaintenancePolicy struct {
	Module         string
	Role           string
	Tables         []string // SELECT, INSERT, UPDATE, DELETE
	ReadOnlyTables []string // SELECT
	WritesAudit    bool
}

var maintenancePolicies = []MaintenancePolicy{
	{Module: "identity", Role: "chaimir_maintenance_identity", Tables: []string{
		"platform_admin", "platform_auth_session", "tenant", "tenant_provision_outbox", "tenant_application",
		"department", "major", "class", "account", "account_role", "account_profile", "auth_session",
		"sms_code", "activation_code", "sso_config", "import_preview", "import_batch", "audit_log",
	}},
	{Module: "sandbox", Role: "chaimir_maintenance_sandbox", WritesAudit: true, Tables: []string{
		"runtime", "runtime_image", "tool", "sandbox_composition", "sandbox_composition_prepull", "sandbox", "sandbox_event", "sandbox_recycle_outbox", "tenant_quota",
	}},
	{Module: "judge", Role: "chaimir_maintenance_judge", WritesAudit: true, Tables: []string{
		"judger", "judge_task", "judge_event_outbox",
	}},
	{Module: "sim", Role: "chaimir_maintenance_sim", WritesAudit: true,
		Tables: []string{"sim_package", "sim_package_review"}, ReadOnlyTables: []string{"sim_share"}},
	{Module: "teaching", Role: "chaimir_maintenance_teaching", Tables: []string{
		"course", "chapter", "lesson", "assignment", "assignment_item",
		"submission_judge_outbox", "course_grade_export_request", "teaching_grade_event_outbox",
	}},
	{Module: "experiment", Role: "chaimir_maintenance_experiment", Tables: []string{
		"experiment_instance", "experiment_event_outbox",
	}},
	{Module: "contest", Role: "chaimir_maintenance_contest", WritesAudit: true, Tables: []string{
		"contest", "team", "team_member", "solve_submission", "battle_match", "contest_access_grant",
		"ladder_rank", "cheat_record", "vuln_source",
	}},
	{Module: "notify", Role: "chaimir_maintenance_notify", WritesAudit: true, Tables: []string{
		"notification", "system_announcement", "announcement_read",
	}},
	{Module: "grade", Role: "chaimir_maintenance_grade", Tables: []string{
		"grade_lock_outbox", "academic_warning",
	}},
	{Module: "admin", Role: "chaimir_maintenance_admin", WritesAudit: true, Tables: []string{
		"audit_export_request", "alert_rule", "alert_event", "platform_statistics", "backup_record", "transfer_task",
	}},
	{Module: "transfer", Role: "chaimir_maintenance_transfer", Tables: []string{"transfer_task"}},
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
	p.Tables = slices.Clone(p.Tables)
	p.ReadOnlyTables = slices.Clone(p.ReadOnlyTables)
	return p
}
