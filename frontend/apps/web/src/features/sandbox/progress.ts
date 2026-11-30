import type { SandboxPhase, SandboxStatus } from '@chaimir/api-client'
import { asRecord } from './dynamicSpec'
import { SANDBOX_PHASES, SANDBOX_STATUSES } from './options'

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
