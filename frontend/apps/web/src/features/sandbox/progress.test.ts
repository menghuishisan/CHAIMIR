import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SandboxPhase, SandboxStatus } from '@chaimir/api-client'
import { parseProgress } from './progress'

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
