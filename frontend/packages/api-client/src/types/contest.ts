// ===== M8 Contest 模块 =====

import type { SnowflakeID } from './common'
import type { JudgeOutcome } from './judge'
import type { JudgeTaskStatusCode } from '../constants/judge'
import type {
  BattleMatchStatus,
  BattleResult,
  BattleRole,
  BattleRule,
  CheatAction,
  CheatType,
  ContestMode,
  ContestStatus,
  MatchMode,
  TeamMode,
  TeamStatus,
  VulnLevel,
  VulnChainOperation,
  VulnPrevalidateStatus,
  VulnProblemStatus,
  VulnRuntimeMode,
  VulnSourceType,
} from '../constants/contest'
import type { SandboxPhase, SandboxStatus } from '../constants/sandbox'
import type {
  SandboxCommandToolRunRequest,
  SandboxCommandToolRunResponse,
  SandboxFileListResponse,
  SandboxFileReadResponse,
  SandboxFileWriteRequest,
  SandboxFileWriteResponse,
  SandboxChainRequest,
  SandboxChainResponse,
} from './sandbox'

/** M8 竞赛沙箱网关复用 M2 工作区数据形状,但不向学生暴露 tenant_id。 */
export type ContestSandboxResponse = {
  sandbox_id: SnowflakeID
  source_ref: string
  owner_account_id: SnowflakeID
  runtime_instances: string[]
  phase: SandboxPhase
  status: SandboxStatus
  tool_access: import('./sandbox').SandboxToolAccess[]
  capabilities: import('./sandbox').SandboxCapabilities
  resource_usage: import('./sandbox').SandboxResourceUsage | null
  workspace_revision: number
}

export type ContestSandboxFileReadResponse = SandboxFileReadResponse
export type ContestSandboxFileListResponse = SandboxFileListResponse
export type ContestSandboxFileWriteRequest = SandboxFileWriteRequest
export type ContestSandboxFileWriteResponse = SandboxFileWriteResponse
export type ContestSandboxFileSaveResponse = { workspace_revision: number }
export type ContestSandboxCommandToolRunRequest = SandboxCommandToolRunRequest
export type ContestSandboxCommandToolRunResponse = SandboxCommandToolRunResponse
export type ContestSandboxChainRequest = SandboxChainRequest
export type ContestSandboxChainResponse = SandboxChainResponse

export interface Contest {
  id: SnowflakeID
  organizer_id: SnowflakeID
  leaderboard_topic: string
  name: string
  mode: ContestMode
  match_mode?: MatchMode
  team_mode: TeamMode
  signup_start: string
  signup_end: string
  start_at: string
  end_at: string
  freeze_minutes: number
  status: ContestStatus
  safety_paused: boolean
  safety_pause_started_at?: string
  safety_pause_reason?: string
  created_at: string
  updated_at: string
}

export interface ContestRequest {
  name: string
  mode: ContestMode
  match_mode?: MatchMode
  team_mode: TeamMode
  signup_start: string
  signup_end: string
  start_at: string
  end_at: string
  freeze_minutes: number
}

export interface ContestSafetyResolutionRequest {
  mode: 'compensate' | 'replay'
}

export interface ContestSafetyNotificationRetryResult {
  retried_count: number
}

export interface ContestProblem {
  contest_id: SnowflakeID
  title?: string
  item_code: string
  item_version: string
  score: number
  dynamic_score?: ContestDynamicScoreConfig
  battle_rule?: BattleRule
  seq: number
  composition_digest?: string
  face?: Record<string, unknown>
}

export interface ContestProblemRequest {
  item_code: string
  item_version: string
  score: number
  dynamic_score?: ContestDynamicScoreConfig
  battle_rule?: BattleRule
  seq: number
}

/** ContestDynamicScoreConfig 是按已解出队伍数衰减的固定计分参数。 */
interface ContestDynamicScoreConfig {
  min_score: number
  decay_per_solve: number
}

export interface ContestTeam {
  id: SnowflakeID
  contest_id: SnowflakeID
  name: string
  invite_code?: string
  status: TeamStatus
  members: TeamMember[]
}

interface TeamMember {
  account_id: SnowflakeID
  member_tenant_id: SnowflakeID
  is_leader: boolean
}

export interface SignupRequest {
  team_name: string
}

export interface JoinTeamRequest {
  invite_code: string
}

export interface ContestSubmission {
  id: SnowflakeID
  contest_id: SnowflakeID
  problem_seq: number
  team_id: SnowflakeID
  submitter_id: SnowflakeID
  content_ref: Record<string, unknown>
  source_ref: string
  judge_task_ref?: string
  judge_status: JudgeTaskStatusCode
  passed: boolean
  score: number | null
  sandbox_ref?: string
  submitted_at: string
}

export interface ContestSubmitRequest {
  content_ref: Record<string, unknown>
  sandbox_ref?: string
}

/**
 * EnvRequest 是实操题环境启动请求。
 * 环境内容取自题目已发布的组合快照,故这里只带一个幂等引用 ——
 * 学生端不声明运行时或工具,也就无法绕过赛题冻结的执行内容。
 */
export interface EnvRequest {
  request_ref: string
}

export interface EnvSummary {
  sandbox_id: SnowflakeID
  source_ref: string
  status: SandboxStatus
}

export interface BattleEntryRequest {
  problem_seq: number
  sandbox_id: SnowflakeID
  role: BattleRole
}

export interface BattleEntry {
  id: SnowflakeID
  contest_id: SnowflakeID
  problem_seq: number
  team_id: SnowflakeID
  role: BattleRole
  artifact_ref: string
  code_hash: string
  version_no: number
  is_active: boolean
  submitted_at: string
}

export interface BattleMatch {
  id: SnowflakeID
  contest_id: SnowflakeID
  problem_seq: number
  entry_a_id: SnowflakeID
  entry_b_id: SnowflakeID
  source_ref: string
  sandbox_ref?: string
  judge_task_ref?: string
  result?: BattleResult
  score_delta?: BattleScoreDelta
  replay_available: boolean
  status: BattleMatchStatus
  matched_at: string
  finished_at?: string
}

interface BattleScoreDelta {
  team_a: SnowflakeID
  team_b: SnowflakeID
  rating_a_before: number
  rating_b_before: number
  rating_a_after: number
  rating_b_after: number
  delta_a: number
  delta_b: number
  k_factor: number
  result: BattleResult
}

export interface BattleReplayWindow {
  list: BattleReplayWindowItem[]
  total: number
  page: number
  size: number
  pending: number
  checkpoint: BattleReplayCheckpoint
}

export interface BattleReplayWindowItem {
  match: BattleMatch
  sequence: number
  my_side: 'a' | 'b'
  entry: BattleReplayEntry
}

interface BattleReplayEntry {
  id: SnowflakeID
  role: BattleRole
  version_no: number
  submitted_at: string
}

interface BattleReplayCheckpoint {
  wins: number
  losses: number
  draws: number
  rating_delta: number
  rating: number
}

export interface BattleReplayDownloadGrant {
  token: string
  mode: 'download'
  file_name: string
  expires_at: string
}

/** 经一次性授权下载的回放归档，与 M8 归档协议一致；消费方校验正文。 */
export interface BattleReplayArchive {
  /** 归档协议版本;不认识的版本一律拒绝解析,不做兼容猜测 */
  version: number
  match_id: SnowflakeID
  task_id: SnowflakeID
  source_ref: string
  initial_state: BattleReplayInitialState
  /** M3 从 M2 链能力调用收集到的可复现动作序列,按执行顺序排列 */
  actions: BattleReplayAction[]
  result: BattleReplayResult
  finished_at: string
}

interface BattleReplayInitialState {
  contest_id: SnowflakeID
  problem_seq: number
  battle_rule: BattleRule
  entry_a: BattleReplayEntryState
  entry_b: BattleReplayEntryState
}

interface BattleReplayEntryState {
  role: BattleRole
  version_no: number
  artifact_hash: string
}

export interface BattleReplayAction {
  seq: number
  runtime_instance: string
  /** 与预验证、判题共用的部署、交易、重置和查询动作。 */
  op: VulnChainOperation
  payload?: Record<string, unknown>
  output?: Record<string, unknown>
}

interface BattleReplayResult {
  passed: boolean
  score: number
  max_score: number
  details: BattleReplayResultDetail[]
  result_ref?: string
}

export interface BattleReplayResultDetail {
  case: string
  passed: boolean
  expected_label?: string
  actual?: string
  hint?: string
  outcome?: JudgeOutcome
}

export interface LadderRank {
  team_id: SnowflakeID
  /** 队名(个人赛为选手报名时填写的参赛名称);读取时按 team_id 取,榜单快照里不存 */
  team_name: string
  score: number
  solved_count: number
  last_solve_at?: string
  rank: number
}

export interface ResultSnapshot {
  tenant_id?: SnowflakeID
  contest_id: SnowflakeID
  final_ranking: LadderSnapshotEntry[]
  generated_at: string
}

interface LadderSnapshotEntry {
  team_id: SnowflakeID
  /** 队名;读取时按 team_id 取,快照本身不存名字 */
  team_name: string
  score: number
  solved_count: number
  last_solve_at?: string
  rank: number
}

export interface CheatRecordRequest {
  team_id: SnowflakeID
  type: CheatType
  evidence: Record<string, unknown>
  action: CheatAction
}

export interface CheatRecord {
  id: SnowflakeID
  contest_id: SnowflakeID
  team_id: SnowflakeID
  /** 被处理的队伍名称;只在违规记录列表里给出 */
  team_name?: string
  type: CheatType
  evidence: Record<string, unknown>
  action: CheatAction
  operator_id?: SnowflakeID
  created_at: string
}

export interface CheatSuspect {
  source_ref: string
  submitter_id: SnowflakeID
  score: number
  code_hash?: string
}

export interface ContestRecord {
  contest_id: SnowflakeID
  team_id: SnowflakeID
  score: number
  rank: number
  solved_count: number
  last_solve_at?: string
  contest_name: string
  contest_status: ContestStatus
}

export interface VulnSourceRequest {
  id?: SnowflakeID
  type: VulnSourceType
  name: string
  config: Record<string, unknown>
  default_level: VulnLevel
  enabled: boolean
}

export interface VulnSource {
  id: SnowflakeID
  is_shared: boolean
  type: VulnSourceType
  name: string
  config: Record<string, unknown>
  default_level: VulnLevel
  enabled: boolean
  last_sync_at?: string
}

export interface VulnProblemRequest {
  source_id?: SnowflakeID
  external_ref?: string
  title: string
  level: VulnLevel
  runtime_mode: VulnRuntimeMode
  draft_body: Record<string, unknown>
}

/** 按读取时的版本保存指定草稿，不能覆盖较新的编辑。 */
export interface VulnProblemUpdateRequest extends VulnProblemRequest {
  expected_updated_at: string
}

export interface VulnProblem {
  id: SnowflakeID
  source_id?: SnowflakeID
  external_ref?: string
  title: string
  level: VulnLevel
  runtime_mode: VulnRuntimeMode
  draft_body: Record<string, unknown>
  prevalidate_status: VulnPrevalidateStatus
  prevalidate_detail: Record<string, unknown>
  composition_digest?: string
  content_item_code?: string
  content_item_version?: string
  status: VulnProblemStatus
  updated_at: string
}
