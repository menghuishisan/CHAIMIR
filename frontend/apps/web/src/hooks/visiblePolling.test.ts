import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { startVisiblePolling } from './visiblePolling'

function environment(t: TestContext, initial: DocumentVisibilityState = 'visible') {
  const document = Object.assign(new EventTarget(), { visibilityState: initial })
  let now = 0
  let nextId = 0
  const timers = new Map<number, { at: number; run: () => void }>()
  const window = {
    setTimeout(run: () => void, delay: number) {
      const id = ++nextId
      timers.set(id, { at: now + delay, run })
      return id
    },
    clearTimeout(id: number) { timers.delete(id) },
  }
  const originalWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
  const originalDocument = Object.getOwnPropertyDescriptor(globalThis, 'document')
  let dispose: (() => void) | undefined
  Object.defineProperty(globalThis, 'window', { configurable: true, value: window })
  Object.defineProperty(globalThis, 'document', { configurable: true, value: document })
  t.after(() => {
    dispose?.()
    if (originalWindow) Object.defineProperty(globalThis, 'window', originalWindow)
    else Reflect.deleteProperty(globalThis, 'window')
    if (originalDocument) Object.defineProperty(globalThis, 'document', originalDocument)
    else Reflect.deleteProperty(globalThis, 'document')
  })
  return {
    timers,
    start(tick: () => void | Promise<void>) {
      const polling = startVisiblePolling(tick)
      dispose = polling.dispose
      polling.setDelay(3000)
      return polling
    },
    advance(ms: number) {
      now += ms
      for (const [id, timer] of [...timers]) {
        if (timer.at > now) continue
        timers.delete(id)
        timer.run()
      }
    },
    visibility(value: DocumentVisibilityState) {
      document.visibilityState = value
      document.dispatchEvent(new Event('visibilitychange'))
    },
  }
}

function deferred() {
  let resolve!: () => void
  let reject!: (cause: Error) => void
  const promise = new Promise<void>((accept, fail) => { resolve = accept; reject = fail })
  return { promise, resolve, reject }
}

test('visible polling waits for a pending read, then counts the next full interval', async (t) => {
  const clock = environment(t)
  const reads: ReturnType<typeof deferred>[] = []
  const polling = clock.start(() => {
    const read = deferred()
    reads.push(read)
    return read.promise
  })
  clock.advance(2999)
  assert.equal(reads.length, 0)
  clock.advance(1)
  assert.equal(reads.length, 1)
  clock.advance(9000)
  assert.equal(reads.length, 1)
  assert.equal(clock.timers.size, 0)
  reads[0].resolve()
  await reads[0].promise
  clock.advance(2999)
  assert.equal(reads.length, 1)
  clock.advance(1)
  assert.equal(reads.length, 2)
  polling.dispose()
  reads[1].resolve()
  await reads[1].promise
  assert.equal(clock.timers.size, 0)
})

test('hidden pages do not poll; restoration reads immediately and hide cancels the timer', async (t) => {
  const clock = environment(t, 'hidden')
  let reads = 0
  clock.start(() => { reads++ })
  clock.advance(9000)
  assert.equal(reads, 0)
  clock.visibility('visible')
  assert.equal(reads, 1)
  await Promise.resolve()
  clock.visibility('hidden')
  clock.advance(9000)
  assert.equal(reads, 1)
  clock.visibility('visible')
  assert.equal(reads, 2)
  await Promise.resolve()
  clock.advance(3000)
  assert.equal(reads, 3)
})

test('visibility restoration during a read queues one refresh without overlap', async (t) => {
  const clock = environment(t)
  const reads: ReturnType<typeof deferred>[] = []
  clock.start(() => {
    const read = deferred()
    reads.push(read)
    return read.promise
  })
  clock.advance(3000)
  for (let index = 0; index < 3; index++) {
    clock.visibility('hidden')
    clock.visibility('visible')
  }
  assert.equal(reads.length, 1)
  reads[0].resolve()
  await reads[0].promise
  assert.equal(reads.length, 2)
  reads[1].resolve()
  await reads[1].promise
  assert.equal(clock.timers.size, 1)
})

test('disposal drops a queued restoration and removes visibility listeners', async (t) => {
  const clock = environment(t)
  const read = deferred()
  let reads = 0
  const polling = clock.start(() => { reads++; return read.promise })
  clock.advance(3000)
  clock.visibility('hidden')
  clock.visibility('visible')
  polling.dispose()
  read.resolve()
  await read.promise
  clock.visibility('hidden')
  clock.visibility('visible')
  clock.advance(9000)
  assert.equal(reads, 1)
  assert.equal(clock.timers.size, 0)
})

test('callback failures are reported and do not permanently stop polling', async (t) => {
  const clock = environment(t)
  const failure = new Error('read failed')
  const logs = t.mock.method(console, 'error', () => {})
  let reads = 0
  clock.start(() => {
    reads++
    if (reads === 1) return Promise.reject(failure)
    if (reads === 2) throw failure
  })
  clock.advance(3000)
  await Promise.resolve()
  assert.equal(logs.mock.calls[0].arguments[1], failure)
  clock.advance(3000)
  assert.equal(reads, 2)
  assert.equal(logs.mock.callCount(), 2)
  clock.advance(3000)
  assert.equal(reads, 3)
})

test('changing the interval honors the live tick and uses the new delay after it settles', async (t) => {
  const clock = environment(t)
  const read = deferred()
  let reads = 0
  const polling = clock.start(() => { reads++; return read.promise })
  clock.advance(3000)
  polling.setDelay(15_000)
  clock.advance(15_000)
  assert.equal(reads, 1)
  read.resolve()
  await read.promise
  clock.advance(14_999)
  assert.equal(reads, 1)
  clock.advance(1)
  assert.equal(reads, 2)
})

test('disabling drops queued restoration and leaves no timer after a pending read', async (t) => {
  const clock = environment(t)
  const read = deferred()
  let reads = 0
  const polling = clock.start(() => { reads++; return read.promise })
  clock.advance(3000)
  clock.visibility('hidden')
  clock.visibility('visible')
  polling.setDelay(undefined)
  read.resolve()
  await read.promise
  clock.visibility('hidden')
  clock.visibility('visible')
  clock.advance(15_000)
  assert.equal(reads, 1)
  assert.equal(clock.timers.size, 0)
  polling.setDelay(3000)
  clock.advance(3000)
  assert.equal(reads, 2)
})
