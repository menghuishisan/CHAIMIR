import assert from 'node:assert/strict'
import test from 'node:test'
import { createApi } from '@chaimir/api-client'

test('browser transports keep the platform origin and their distinct contract paths', (t) => {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'window')
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'window', original)
    else Reflect.deleteProperty(globalThis, 'window')
  })
  const api = createApi({})
  for (const [page, socketOrigin] of [
    ['https://school.example:8443/student/home', 'wss://school.example:8443'],
    ['http://localhost:8080/student/home', 'ws://localhost:8080'],
  ] as const) {
    Object.defineProperty(globalThis, 'window', { configurable: true, value: { location: new URL(page) } })
    assert.equal(api.eventWebSocketUrl(), socketOrigin + '/api/ws')
    assert.equal(api.sandbox.getTerminalWsUrl('s/1', 'node & shell'), socketOrigin + '/api/v1/sandbox/sandboxes/s%2F1/terminal?container=node+%26+shell')
    assert.equal(api.contest.getSandboxProgressWsUrl('s/1'), socketOrigin + '/api/v1/contest/sandboxes/s%2F1/progress')
    assert.equal(api.judge.getProgressWsUrl('j/1'), socketOrigin + '/api/v1/judge/tasks/j%2F1/progress')
    assert.equal(api.sim.getStreamWsUrl('r/1'), socketOrigin + '/api/v1/sim/sessions/r%2F1/stream')
    assert.equal(api.storage.streamUrl('grant & id'), '/api/v1/storage/download?token=grant+%26+id')
  }
})
