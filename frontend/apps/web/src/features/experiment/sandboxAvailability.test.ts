import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SandboxPhase, SandboxStatus } from '@chaimir/api-client'
import type { SandboxAvailability } from '../sandbox/rules'
import { createBackgroundSandboxReads, experimentSandboxGates } from './sandboxAvailability'

const ready = { phase: SandboxPhase.READY, status: SandboxStatus.RUNNING }

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}

test('experiment reads only unopened sandboxes and does not wait for another stage to enable judging', async () => {
  const reads = createBackgroundSandboxReads(['10', '20', '30'], '10')
  const slow = deferred<typeof ready>()
  const requested: string[] = []
  const published = deferred<void>()
  const availability = new Map<string, SandboxAvailability>([['10', 'ready']])
  const sandbox = {
    ready,
    getInstance(id: string) {
      requested.push(id)
      return id === '30' ? slow.promise : Promise.resolve(this.ready)
    },
  }
  const pending = reads.refresh(sandbox, (id, value) => {
    availability.set(id, value)
    if (id === '20') published.resolve()
  })
  await published.promise
  assert.deepEqual(requested, ['20', '30'])
  const gates = () => experimentSandboxGates(['10', '20', '30'], ['10', '20'], (id) => availability.get(id))
  assert.deepEqual(gates(), { allReady: false, stageReady: true, hasFailure: false })
  slow.resolve(ready)
  await pending
  assert.deepEqual(gates(), { allReady: true, stageReady: true, hasFailure: false })
  availability.set('10', 'unavailable')
  assert.deepEqual(gates(), { allReady: false, stageReady: false, hasFailure: true })
})

test('a newer request can close a gate and a late success cannot reopen it', async () => {
  const reads = createBackgroundSandboxReads(['10'])
  const slow = deferred<typeof ready>()
  const results: SandboxAvailability[] = []
  const publish = (_: string, value: SandboxAvailability) => results.push(value)
  await reads.refresh({ getInstance: async () => ready }, publish)
  const pending = reads.refresh({ getInstance: () => slow.promise }, publish)
  await reads.refresh({ getInstance: async () => { throw new Error('read unavailable') } }, publish)
  slow.resolve(ready)
  await pending
  assert.deepEqual(results, ['ready', 'unavailable'])
  await reads.refresh({ getInstance: async () => ready }, publish)
  assert.deepEqual(results, ['ready', 'unavailable', 'ready'])
})

test('returning to a previous open sandbox does not revive in-flight results from either old scope', async () => {
  const bound = ['10', '20']
  const first = createBackgroundSandboxReads(bound, '10')
  const second = createBackgroundSandboxReads(bound, '20')
  const current = createBackgroundSandboxReads(bound, '10')
  const late = deferred<typeof ready>()
  const sandbox = { getInstance: () => late.promise }
  const results: [string, SandboxAvailability][] = []
  const publish = (id: string, value: SandboxAvailability) => results.push([id, value])
  const older = first.refresh(sandbox, publish)
  first.invalidate()
  const old = second.refresh(sandbox, publish)
  second.invalidate()
  await current.refresh({ getInstance: async () => ({ ...ready, status: SandboxStatus.FAILED }) }, publish)
  late.resolve(ready)
  await Promise.all([older, old])
  assert.deepEqual(results, [['20', 'failed']])
})
