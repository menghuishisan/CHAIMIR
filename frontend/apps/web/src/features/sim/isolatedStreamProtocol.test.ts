import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { SIM_STREAM_COMMAND, SIM_STREAM_FRAME, type SimStreamCommandMessage } from '@chaimir/api-client'
import type { StreamView } from './isolatedStreamProtocol'

const { createIsolatedStreamProtocol } = createRequire(import.meta.url)('./isolatedStreamProtocol.ts') as typeof import('./isolatedStreamProtocol')
const { descriptor, snapshot } = JSON.parse(readFileSync(new URL('../../../../../../backend/internal/modules/sim/testdata/runtime_protocol.json', import.meta.url), 'utf8'))
const { currentStep, interactionAvailability, checkpointResults, ...frame } = snapshot
const wireSnapshot = { ...frame, current_step: currentStep, interaction_availability: interactionAvailability, checkpoint_results: checkpointResults }
const ready = { type: SIM_STREAM_FRAME.READY, event_count: 3, read_only: false, descriptor, snapshot: wireSnapshot }
const confirmed = { type: SIM_STREAM_FRAME.SNAPSHOT, event_count: 4, read_only: false, snapshot: wireSnapshot }
const step = { type: SIM_STREAM_COMMAND.STEP }

function fixture() {
  const views: StreamView[] = []
  const commands: SimStreamCommandMessage[] = []
  const protocol = createIsolatedStreamProtocol((view) => views.push(view))
  return {
    reset: protocol.reset,
    receive: (message: unknown) => protocol.receive(JSON.stringify(message)),
    send: (command: SimStreamCommandMessage, writable = true) => protocol.send(command, (data) => {
      if (writable) commands.push(JSON.parse(data))
      return writable
    }),
    get view(): StreamView | undefined { return views[views.length - 1] },
    commands,
  }
}

test('opens on ready and uses the server count; only a successful write awaits a snapshot', () => {
  const stream = fixture()
  stream.send(step)
  assert.deepEqual(stream.commands, [])
  stream.receive(ready)
  assert.equal(stream.view?.frame?.eventCount, 3)
  stream.send(step, false)
  stream.send(step)
  stream.send(step)
  assert.deepEqual(stream.commands, [step])
  stream.receive(confirmed)
  assert.equal(stream.view?.frame?.eventCount, 4)
  assert.deepEqual(stream.view?.frame?.descriptor, descriptor)
  stream.send(step)
  assert.deepEqual(stream.commands, [step, step])
})

test('a repeated ready cannot acknowledge a command or change the last frame', () => {
  const stream = fixture()
  stream.receive(ready)
  stream.send(step)
  const previous = stream.view?.frame
  stream.receive({ ...ready, event_count: 7 })
  assert.ok(stream.view?.error)
  assert.equal(stream.view?.frame, previous)
  stream.receive(confirmed)
  stream.send(step)
  assert.equal(stream.view?.frame, previous)
  assert.deepEqual(stream.commands, [step])
  stream.reset()
  const resetView = stream.view
  assert.deepEqual(resetView, {})
  stream.send(step)
  stream.receive({ ...ready, event_count: 4 })
  assert.equal(stream.view?.frame?.eventCount, 4)
  stream.send(step)
  assert.deepEqual(stream.commands, [step, step])
})

test('rejects malformed or premature first frames, unsolicited snapshots and a mode change', () => {
  for (const invalid of [confirmed, { ...ready, event_count: undefined }, { ...ready, type: 'unknown' }, { ...ready, descriptor: null }]) {
    const stream = fixture()
    stream.receive(invalid)
    assert.ok(stream.view?.error)
    stream.receive(ready)
    assert.equal(stream.view?.frame, undefined)
  }
  const idle = fixture()
  idle.receive(ready)
  idle.receive(confirmed)
  assert.ok(idle.view?.error)
  assert.equal(idle.view?.frame?.eventCount, 3)
  const pending = fixture()
  pending.receive(ready)
  pending.send(step)
  pending.receive({ ...confirmed, read_only: true })
  assert.ok(pending.view?.error)
  assert.equal(pending.view?.frame?.readOnly, false)
})

test('read-only replay sends playback controls but no authoring event', () => {
  const stream = fixture()
  stream.receive({ ...ready, read_only: true })
  stream.send({ type: SIM_STREAM_COMMAND.EVENT, event_type: 'advance', payload: {} })
  const back = { type: SIM_STREAM_COMMAND.BACK }
  const restart = { type: SIM_STREAM_COMMAND.RESTART }
  for (const command of [step, back, restart]) {
    stream.send(command)
    stream.receive({ ...confirmed, read_only: true })
  }
  assert.deepEqual(stream.commands, [step, back, restart])
  assert.equal(stream.view?.frame?.readOnly, true)
  assert.equal(stream.view?.error, undefined)
})
