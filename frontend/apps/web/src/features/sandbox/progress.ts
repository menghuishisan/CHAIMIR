import { SandboxStatus, SandboxToolKind, type SandboxInstance, type SandboxPhase } from '@chaimir/api-client'
import { asRecord } from './dynamicSpec'
import { SANDBOX_PHASES, SANDBOX_STATUSES } from './options'
import { isSandboxReadyForOperation } from './rules'

const SETTLING_DETAIL_POLL_MS = 3000
const READY_DETAIL_POLL_MS = 15_000

export function sandboxDetailPollingDelay(
  instance: Pick<SandboxInstance, 'phase' | 'status' | 'tool_access'> | undefined,
  readFailed: boolean,
): number | undefined {
  if (instance?.status === SandboxStatus.FAILED || instance?.status === SandboxStatus.DESTROYED) return undefined
  if (readFailed || !instance || !isSandboxReadyForOperation(instance)) return SETTLING_DETAIL_POLL_MS
  const hasDynamicTools = instance.tool_access.some(
    (tool) => tool.kind === SandboxToolKind.WEB_EMBED || tool.kind === SandboxToolKind.COMMAND
  )
  return hasDynamicTools ? SETTLING_DETAIL_POLL_MS : READY_DETAIL_POLL_MS
}

export interface SandboxProgress {
  phase: SandboxPhase
  status: SandboxStatus
  message: string
  trace_id?: string
}

export function parseProgress(data: string): SandboxProgress | undefined {
  let raw: unknown
  try {
    raw = JSON.parse(data)
  } catch {
    console.error('[sandbox] 进度推送不是合法 JSON')
    return undefined
  }
  const frame = asRecord(raw)
  if (typeof frame?.topic !== 'string' || !frame.topic) return undefined
  const body = asRecord(frame.payload)
  if (!body || typeof body.stage !== 'string' || typeof body.message !== 'string') return undefined
  const phase = SANDBOX_PHASES.find((value) => value === body.phase)
  const status = SANDBOX_STATUSES.find((value) => value === body.status)
  if (phase === undefined || status === undefined) return undefined
  return {
    phase,
    status,
    message: body.message,
    trace_id: typeof body.trace_id === 'string' ? body.trace_id : undefined,
  }
}
