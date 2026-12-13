// db maintenance 文件定义跨租户维护事务的模块角色与表权限单一真相源。
package db

import (
	"slices"
	"strings"
)

// MaintenancePolicy 描述一个模块维护角色及其允许执行的表操作。
type MaintenancePolicy struct {
	Module       string
	Role         string
	Grants       []TableGrant
	ColumnGrants []ColumnGrant
}

type tableOperations string

const (
	readTable       tableOperations = "SELECT"
	appendTable     tableOperations = "INSERT"
	readAppend      tableOperations = "SELECT, INSERT"
	readAppendErase tableOperations = "SELECT, INSERT, DELETE"
	readUpdate      tableOperations = "SELECT, UPDATE"
	readErase       tableOperations = "SELECT, DELETE"
	readWrite       tableOperations = "SELECT, INSERT, UPDATE"
	readWriteErase  tableOperations = "SELECT, INSERT, UPDATE, DELETE"
)

// TableGrant groups tables that have the same SQL operations. Operations are code-defined, never configuration input.
type TableGrant struct {
	Operations tableOperations
	Tables     []string
}

type ColumnGrant struct {
	Table  string
	Select []string
	Update []string
}

var maintenancePolicies = []MaintenancePolicy{
	{Module: "identity", Role: "chaimir_maintenance_identity", Grants: []TableGrant{
		{readWrite, []string{"platform_admin", "platform_auth_session", "tenant", "tenant_provision_outbox", "tenant_application"}},
		{readAppend, []string{"account", "audit_log"}},
		{readAppendErase, []string{"activation_code"}},
		{readErase, []string{"sms_code"}},
		{readTable, []string{"auth_session", "organization_unit"}},
	}},
	{Module: "sandbox", Role: "chaimir_maintenance_sandbox", Grants: []TableGrant{
		{readWriteErase, []string{"sandbox_composition_prepull"}},
		{readWrite, []string{"runtime", "runtime_image", "runtime_verification", "tool"}},
		{readAppend, []string{"sandbox_composition"}},
		{readUpdate, []string{"sandbox", "sandbox_lifecycle_outbox"}},
		{readTable, []string{"sandbox_access_grant"}},
		{readTable, []string{"tenant_quota", "runtime_readiness", "runtime_image_readiness"}},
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
		{readTable, []string{"chapter", "assignment", "assignment_item", "semester"}},
		{readUpdate, []string{"lesson", "submission_judge_outbox", "teaching_grade_event_outbox"}},
	}, ColumnGrants: []ColumnGrant{{
		Table: "course",
		Select: []string{"id", "tenant_id", "teacher_id", "name", "description", "type", "difficulty",
			"cover_ref", "semester_id", "credits", "grades_locked", "grade_lock_revision", "schedule",
			"start_at", "end_at", "invite_code", "status", "ended_event_pending_at", "visibility",
			"created_at", "updated_at"},
		Update: []string{"status", "ended_event_pending_at", "updated_at"},
	}, {
		Table:  "submission",
		Select: []string{"id", "tenant_id", "assignment_id", "student_id", "submitted_at"},
	}}},
	{Module: "experiment", Role: "chaimir_maintenance_experiment", Grants: []TableGrant{
		{readUpdate, []string{"experiment_instance", "experiment_event_outbox"}},
	}},
	{Module: "contest", Role: "chaimir_maintenance_contest", Grants: []TableGrant{
		{readTable, []string{"team", "team_member", "solve_submission", "contest_access_grant", "battle_rating", "contest_ladder", "cheat_record", "contest_safety_notification"}},
		{readUpdate, []string{"battle_match"}},
		{readWrite, []string{"vuln_source"}},
		{appendTable, []string{"audit_log"}},
	}, ColumnGrants: []ColumnGrant{{Table: "battle_entry", Select: []string{"id", "tenant_id", "team_id"}}, {
		Table: "contest",
		Select: []string{
			"id", "tenant_id", "organizer_id", "name", "mode", "match_mode", "team_mode",
			"signup_start", "signup_end", "start_at", "end_at", "freeze_minutes", "status",
			"safety_pause_started_at", "safety_pause_event_id",
			"is_leaderboard_push_pending",
			"archive_lease_token", "archive_lease_until", "created_at", "updated_at",
		},
		Update: []string{"status", "archive_lease_token", "archive_lease_until", "updated_at"},
	}}},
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
	p.ColumnGrants = slices.Clone(p.ColumnGrants)
	for i := range p.ColumnGrants {
		p.ColumnGrants[i].Select = slices.Clone(p.ColumnGrants[i].Select)
		p.ColumnGrants[i].Update = slices.Clone(p.ColumnGrants[i].Update)
	}
	return p
}
