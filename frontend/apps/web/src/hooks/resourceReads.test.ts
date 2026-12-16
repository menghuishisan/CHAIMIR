import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { startResourceReads } from './resourceReads'

function deferred() {
  let resolve!: (value: string) => void
  let reject!: (error: Error) => void
  const promise = new Promise<string>((accept, fail) => {
    resolve = accept
    reject = fail
  })
  return { promise, resolve, reject }
}

function resourceReads() {
  const requests: Array<ReturnType<typeof deferred>> = []
  const accepted: string[] = []
  const failures: Array<[unknown, string]> = []
  const reads = startResourceReads(
    () => {
      const request = deferred()
      requests.push(request)
      return request.promise
    },
    (data) => { accepted.push(data) },
    (error, mode) => { failures.push([error, mode]) },
  )
  return { ...reads, requests, accepted, failures }
}

test('updates during the first read run one background read and share its completion', async () => {
  const resource = resourceReads()
  const refreshed = resource.refresh()
  assert.equal(resource.refresh(), refreshed)
  assert.equal(resource.requests.length, 1)
  resource.requests[0].resolve('pending')
  await setImmediate()
  assert.equal(resource.requests.length, 2)

  resource.requests[1].resolve('graded')
  await refreshed
  assert.equal(resource.requests.length, 2)
  assert.deepEqual(resource.accepted, ['pending', 'graded'])
})

test('a change during a background read schedules one read of the latest state', async () => {
  const resource = resourceReads()
  resource.requests[0].resolve('initial')
  await setImmediate()

  const refreshed = resource.refresh()
  assert.equal(resource.requests.length, 2)
  assert.equal(resource.refresh(), refreshed)
  assert.equal(resource.refresh(), refreshed)
  resource.requests[1].resolve('before second change')
  await setImmediate()

  assert.equal(resource.requests.length, 3)
  resource.requests[2].resolve('latest')
  await refreshed
  assert.deepEqual(resource.accepted, ['initial', 'before second change', 'latest'])
})

test('a failed background read leaves the accepted result and permits another refresh', async () => {
  const resource = resourceReads()
  resource.requests[0].resolve('pending')
  await setImmediate()
  const attempt = resource.refresh()
  const network = new Error('network')
  resource.requests[1].reject(network)
  await attempt
  assert.deepEqual(resource.accepted, ['pending'])
  assert.deepEqual(resource.failures, [[network, 'background']])

  const refreshed = resource.refresh()
  resource.requests[2].resolve('graded')
  await refreshed
  assert.deepEqual(resource.accepted, ['pending', 'graded'])
})

test('disposing a scope discards late results and queued reads', async () => {
  const old = resourceReads()
  old.refresh()
  old.dispose()
  const current = resourceReads()
  current.requests[0].resolve('new assignment')
  old.requests[0].resolve('old assignment')
  await Promise.all([old.requests[0].promise, current.requests[0].promise])
  old.refresh()
  assert.equal(old.requests.length, 1)
  assert.deepEqual(old.accepted, [])
  assert.deepEqual(current.accepted, ['new assignment'])
})

test('disposed background failures are ignored; active first-read failures remain foreground errors', async () => {
  const old = resourceReads()
  old.requests[0].resolve('pending')
  await setImmediate()
  const refreshed = old.refresh()
  old.refresh()
  old.dispose()
  const current = resourceReads()
  const network = new Error('network')
  old.requests[1].reject(network)
  current.requests[0].reject(network)
  await refreshed
  await Promise.all([assert.rejects(old.requests[1].promise), assert.rejects(current.requests[0].promise)])
  assert.deepEqual(old.failures, [])
  assert.equal(old.requests.length, 2)
  assert.deepEqual(current.failures, [[network, 'foreground']])
})
