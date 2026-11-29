import { SIM_STREAM_COMMAND, SIM_STREAM_FRAME, type SimStreamCommandMessage } from '@chaimir/api-client'
import { isRuntimeFrame, isSimPackageDescriptor, type RuntimeFrame, type SimPackageDescriptor } from '@chaimir/sim-sdk'

interface SimulationFrame {
  readOnly: boolean
  descriptor: SimPackageDescriptor
  snapshot: RuntimeFrame
  eventCount: number
}

export interface StreamView {
  frame?: SimulationFrame
  error?: string
}

type IncomingFrame = Omit<SimulationFrame, 'descriptor'> & (
  | { type: typeof SIM_STREAM_FRAME.READY; descriptor: SimPackageDescriptor }
  | { type: typeof SIM_STREAM_FRAME.SNAPSHOT }
)

/** Owns the M4 request/response sequence. Transport and rendering do not advance it. */
export function createIsolatedStreamProtocol(publish: (view: StreamView) => void) {
  let phase: 'waiting' | 'ready' | 'pending' | 'failed' = 'waiting'
  let frame: SimulationFrame | undefined

  function reject() {
    if (phase === 'failed') return
    phase = 'failed'
    publish({ frame, error: '这个场景的运行画面没能解析，请重新连接。' })
  }

  return {
    reset() {
      phase = 'waiting'
      frame = undefined
      publish({})
    },
    reject,
    receive(raw: string) {
      if (phase === 'failed') return
      const message = parseFrame(raw)
      if (phase === 'waiting' && message?.type === SIM_STREAM_FRAME.READY) {
        frame = {
          descriptor: message.descriptor,
          readOnly: message.readOnly,
          snapshot: message.snapshot,
          eventCount: message.eventCount,
        }
      } else if (phase === 'pending' && message?.type === SIM_STREAM_FRAME.SNAPSHOT && frame?.readOnly === message.readOnly) {
        frame = { ...frame, snapshot: message.snapshot, eventCount: message.eventCount }
      } else {
        reject()
        return
      }
      phase = 'ready'
      publish({ frame })
    },
    send(command: SimStreamCommandMessage, write: (data: string) => boolean) {
      if (phase !== 'ready' || (frame?.readOnly && command.type === SIM_STREAM_COMMAND.EVENT)) return
      if (write(JSON.stringify(command))) phase = 'pending'
    },
  }
}

function parseFrame(raw: string): IncomingFrame | undefined {
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown> | null
    if (!parsed || typeof parsed !== 'object' || typeof parsed.read_only !== 'boolean'
      || (parsed.type !== SIM_STREAM_FRAME.READY && parsed.type !== SIM_STREAM_FRAME.SNAPSHOT)
      || typeof parsed.event_count !== 'number' || !Number.isSafeInteger(parsed.event_count) || parsed.event_count < 0
      || !parsed.snapshot || typeof parsed.snapshot !== 'object') return

    const wire = parsed.snapshot as Record<string, unknown>
    const snapshot = {
      tick: wire.tick,
      state: wire.state,
      view: wire.view,
      currentStep: wire.current_step,
      interactionAvailability: wire.interaction_availability,
      checkpointResults: wire.checkpoint_results,
    }
    if (!isRuntimeFrame(snapshot)) return

    const frame = { readOnly: parsed.read_only, snapshot, eventCount: parsed.event_count }
    if (parsed.type === SIM_STREAM_FRAME.SNAPSHOT) return { ...frame, type: parsed.type }
    if (isSimPackageDescriptor(parsed.descriptor)) return { ...frame, type: parsed.type, descriptor: parsed.descriptor }
  } catch (error) {
    console.error('[sim] 隔离执行帧解析失败', { kind: error instanceof Error ? error.name : typeof error })
  }
}
