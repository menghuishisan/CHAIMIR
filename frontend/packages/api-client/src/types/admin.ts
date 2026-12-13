// ===== M9 Admin 模块 =====

import type {
  AdminScope,
  AlertLevel,
  AlertStatus,
  BackupStatus,
} from '../constants/admin'
import type { AuditActorRole } from '../constants/identity'
import type { SnowflakeID } from './common'

export interface AlertCondition {
  operator: 'gt' | 'gte' | 'lt' | 'lte'
  threshold: number
  duration_seconds: number
}

export interface AlertRule {
  id: SnowflakeID
  scope: AdminScope
  tenant_id?: SnowflakeID
  name: string
  metric: string
  condition: AlertCondition
  level: AlertLevel
  enabled: boolean
}

export interface AlertRuleRequest {
  name: string
  metric: string
  condition: AlertCondition
  level: AlertLevel
  enabled: boolean
}

export interface AlertEvent {
  /** 告警列表提供触发时所属规则的当前名称。 */
  rule_name?: string
  id: SnowflakeID
  rule_id: SnowflakeID
  tenant_id?: SnowflakeID
  level: AlertLevel
  message: string
  status: AlertStatus
  handler_id?: SnowflakeID
  triggered_at: string
  handled_at?: string
}

export interface AlertEventRequest {
  status: AlertStatus
}

export interface Statistics {
  scope: AdminScope
  tenant_id?: SnowflakeID
  date: string
  metrics: StatisticsMetrics
}

export interface StatisticsMetrics {
  account_count: number
  active_account_count: number
  tenant_count?: number
  course_count: number
  active_course_count: number
  experiment_count: number
  active_instance_count: number
  contest_count: number
  active_contest_count: number
  active_sandbox_count: number
  learning_duration_sec: number
}

export interface BackupRecord {
  id: SnowflakeID
  size_bytes: number
  status: BackupStatus
  started_at: string
  finished_at: string
}

export interface Dashboard {
  scope: AdminScope
  tenant_id?: SnowflakeID
  tenant_count?: number
  account_count: number
  teacher_count: number
  student_count: number
  active_account_count: number
  course_count: number
  active_course_count: number
  experiment_count: number
  active_instance_count: number
  contest_count: number
  active_contest_count: number
  active_sandbox_count: number
  pending_apply_count?: number
  resource_quota_snapshot?: ResourceQuotaSnapshot
  generated_at: string
}

interface ResourceQuotaSnapshot {
  max_concurrent_sandbox: number
  max_cpu: number
  max_memory_mb: number
}

export interface MonitoringPanel {
  name: string
  url: string
}

export interface AuditLogEntry {
  id: SnowflakeID
  tenant_id?: SnowflakeID
  actor_id: SnowflakeID
  /** 操作人姓名:学校视角解析本校账号,平台视角只解析平台管理员;系统记录与解析不到的省略 */
  actor_name?: string
  /** 操作人学工号,只有学校账号才有 */
  actor_no?: string
  actor_role: AuditActorRole
  action: string
  target_type: string
  target_id?: SnowflakeID
  detail?: string
  ip?: string
  trace_id?: string
  created_at: string
}

export interface AuditQueryParams {
  /** 按学校筛选;只对平台身份生效,学校身份由服务端固定为本校 */
  tenant_id?: SnowflakeID
  actor_id?: SnowflakeID
  action?: string
  target_type?: string
  from?: string
  to?: string
  page?: number
  size?: number
}

export interface AuditQueryResult {
  list: AuditLogEntry[]
  total: number
  page: number
  size: number
}
