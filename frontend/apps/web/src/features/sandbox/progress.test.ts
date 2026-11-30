import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SandboxPhase, SandboxStatus, SandboxToolKind, SandboxToolStatus } from '@chaimir/api-client'
import { parseProgress, sandboxDetailPollingDelay } from './progress'
import { sandboxAvailability } from './rules'

const topic = 'tenant:10:sandbox:21:progress'
const snapshot = {
  phase: SandboxPhase.READY,
  status: SandboxStatus.RUNNING,
  stage: 'Ready',
  message: 'Sandbox is ready',
}

test('sandbox progress uses the same topic envelope for snapshot and later failure', () => {
  assert.deepEqual(parseProgress(JSON.stringify({ topic, payload: snapshot })), {
    phase: snapshot.phase,
    status: snapshot.status,
    message: snapshot.message,
    trace_id: undefined,
  })
  const failure = { ...snapshot, status: SandboxStatus.FAILED, message: 'Setup failed', trace_id: 'report-21' }
  assert.deepEqual(parseProgress(JSON.stringify({ topic, payload: failure })), {
    phase: failure.phase,
    status: failure.status,
    message: failure.message,
    trace_id: failure.trace_id,
  })
})

test('sandbox progress rejects bare frames and invalid payloads', () => {
  for (const frame of [
    snapshot,
    { payload: snapshot },
    { topic, payload: null },
    { topic, payload: { ...snapshot, phase: -1 } },
    { topic, payload: { ...snapshot, status: 'RUNNING' } },
    { topic, payload: { ...snapshot, stage: undefined } },
  ]) {
    assert.equal(parseProgress(JSON.stringify(frame)), undefined)
  }
})

test('ready sandboxes without dynamic tools still recheck details at a lower cadence', () => {
  const ready = { phase: SandboxPhase.READY, status: SandboxStatus.RUNNING, tool_access: [] }
  const settlingDelay = sandboxDetailPollingDelay(undefined, false)
  const readyDelay = sandboxDetailPollingDelay(ready, false)
  assert.ok(settlingDelay !== undefined && readyDelay !== undefined && readyDelay > settlingDelay)
  assert.equal(sandboxDetailPollingDelay(ready, true), settlingDelay)
  assert.equal(sandboxDetailPollingDelay({ ...ready, status: SandboxStatus.PAUSED }, false), settlingDelay)
  for (const kind of [SandboxToolKind.WEB_EMBED, SandboxToolKind.COMMAND]) {
    const tool_access = [{ kind, status: SandboxToolStatus.READY, tool_code: 'tool', endpoint: '' }]
    assert.equal(sandboxDetailPollingDelay({ ...ready, tool_access }, false), settlingDelay)
  }
  for (const status of [SandboxStatus.FAILED, SandboxStatus.DESTROYED]) {
    assert.equal(sandboxDetailPollingDelay({ ...ready, status }, false), undefined)
    assert.equal(sandboxDetailPollingDelay({ ...ready, status }, true), undefined)
  }
})

test('availability does not carry a previously confirmed ready state through failure or stop', () => {
  const ready = { phase: SandboxPhase.READY, status: SandboxStatus.RUNNING }
  assert.equal(sandboxAvailability(), 'preparing')
  assert.equal(sandboxAvailability(ready), 'ready')
  assert.equal(sandboxAvailability(ready, true), 'unavailable')
  assert.equal(sandboxAvailability({ ...ready, status: SandboxStatus.FAILED }), 'failed')
  assert.equal(sandboxAvailability({ ...ready, status: SandboxStatus.PAUSED }), 'stopped')
  assert.equal(sandboxAvailability({ ...ready, status: SandboxStatus.DESTROYED }), 'stopped')
})
