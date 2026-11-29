import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { createEventSubscription, type EventSelection } from './eventSubscription'

const topic = 'tenant:20:contest:55:leaderboard'
const otherTopic = 'tenant:10:experiment:88:progress'
const inboxTopic = 'tenant:10:notify:21'
const selected = { kind: 'topic', topic } as const
const ack = JSON.stringify({ type: 'subscribed', topics: [topic] })
const ready = JSON.stringify({ type: 'ready', inbox_topic: inboxTopic })
const change = JSON.stringify({ topic, payload: { contest_id: '55' } })

function setup(t: TestContext, selection: EventSelection = selected) {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const actions: string[] = []
  const network = Object.assign(new EventTarget(), { navigator: { onLine: true } })
  const original = Object.getOwnPropertyDescriptor(globalThis, 'window')
  Object.defineProperty(globalThis, 'window', { configurable: true, value: network })
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'window', original)
    else Reflect.deleteProperty(globalThis, 'window')
  })
  const feed = createEventSubscription(selection, (status) => actions.push(status), () => actions.push('reconnect'))
  return {
    ...feed,
    actions,
    receive: (data: string, invalidate = () => { actions.push('read') }) => feed.receive(data, invalidate),
    tick: (ms: number) => t.mock.timers.tick(ms),
    online(value: boolean) {
      network.navigator.onLine = value
      network.dispatchEvent(new Event(value ? 'online' : 'offline'))
    },
  }
}

test('M10 uses the supplied topic, requires its confirmation and reads on confirmation and push', (t) => {
  const feed = setup(t)
  const request = feed.open()
  assert.ok(request)
  assert.deepEqual(JSON.parse(request), { action: 'subscribe', topics: [topic] })
  feed.receive(change)
  feed.receive(JSON.stringify({ type: 'subscribed', topics: [otherTopic] }))
  feed.receive(ready)
  assert.deepEqual(feed.actions, ['waiting'])

  feed.receive(ack)
  feed.receive(ack)
  feed.receive(change)
  assert.deepEqual(feed.actions, ['waiting', 'live', 'read', 'read'])
})

test('M10 ignores personal, foreign, malformed and non-envelope frames after confirmation', (t) => {
  const feed = setup(t)
  feed.open()
  feed.receive(ack)
  for (const frame of [
    '{', 'null', '[]',
    JSON.stringify({ topic: 'tenant:10:notify:21', payload: { type: 'unread', unread: 2 } }),
    JSON.stringify({ topic: otherTopic, payload: { contest_id: '55' } }),
    JSON.stringify({ type: 'subscribed', topics: topic }),
    JSON.stringify({ topic }),
    JSON.stringify({ contest_id: '55' }),
  ]) feed.receive(frame)
  assert.deepEqual(feed.actions, ['waiting', 'live', 'read'])
})

test('a new M10 connection starts unconfirmed even when it uses the same topic', (t) => {
  const feed = setup(t)
  feed.open()
  feed.receive(ack)
  feed.open()
  feed.receive(change)
  assert.deepEqual(feed.actions, ['waiting', 'live', 'read', 'waiting'])
  feed.receive(ack)
  feed.receive(change)
  assert.deepEqual(feed.actions.slice(4), ['live', 'read', 'read'])
})

test('inbox waits for the server-owned personal topic and never applies pushed counts', (t) => {
  const calls: unknown[][] = []
  const feed = setup(t, { kind: 'inbox' })
  const receive = (frame: string) => feed.receive(frame, (...args: unknown[]) => { calls.push(args) })
  const hint = JSON.stringify({ topic: inboxTopic, payload: { type: 'unread', unread: 999 } })
  assert.equal(feed.open(), undefined)
  receive(hint)
  receive(ack)
  receive(JSON.stringify({ type: 'ready', inbox_topic: '' }))
  assert.deepEqual(calls, [])

  receive(ready)
  receive(ready)
  receive(JSON.stringify({ type: 'ready', inbox_topic: otherTopic }))
  receive(JSON.stringify({ topic: otherTopic, payload: { type: 'unread' } }))
  receive(JSON.stringify({ topic: inboxTopic, payload: { type: 'announcement' } }))
  receive(JSON.stringify({ topic: inboxTopic, payload: null }))
  receive(hint)
  assert.deepEqual(feed.actions, ['waiting', 'live'])
  assert.deepEqual(calls, [[], []])
})

test('a workspace ignores late confirmation and requires a fresh attempt', (t) => {
  const feed = setup(t)
  feed.open()
  feed.tick(9_999)
  assert.deepEqual(feed.actions, ['waiting'])
  feed.tick(1)
  feed.receive(ack)
  feed.receive(change)
  feed.online(true)
  feed.tick(5_000)
  assert.deepEqual(feed.actions, ['waiting', 'timeout'])
  feed.open()
  feed.receive(ack)
  feed.tick(10_000)
  assert.deepEqual(feed.actions.slice(2), ['waiting', 'live', 'read'])
})

test('inbox consumes a single recovery per failure and terminal codes cancel scheduled recovery', (t) => {
  const feed = setup(t, { kind: 'inbox' })
  feed.open()
  feed.tick(10_000)
  feed.receive(ready)
  assert.deepEqual(feed.actions, ['waiting', 'timeout'])
  feed.online(true)
  feed.online(true)
  feed.tick(5_000)
  assert.deepEqual(feed.actions.slice(2), ['reconnect'])

  for (const code of [1008, 1000]) {
    feed.open()
    feed.tick(10_000)
    feed.end(code)
    feed.online(true)
    feed.tick(5_000)
  }
  assert.equal(feed.actions.filter((action) => action === 'reconnect').length, 1)
})

test('inbox bounds timed retries and re-arms after online recovery or confirmation', (t) => {
  const feed = setup(t, { kind: 'inbox' })
  const retry = (count: number) => {
    for (let i = 0; i < 4; i++) {
      feed.end()
      feed.tick(4_999)
      const before = feed.actions.length
      feed.tick(1)
      assert.equal(feed.actions.length - before, i < count ? 1 : 0)
    }
  }
  retry(3)
  feed.online(false)
  feed.tick(5_000)
  assert.equal(feed.actions.length, 3)
  feed.online(true)
  assert.equal(feed.actions.length, 4)
  retry(3)
  feed.open()
  feed.receive(ready)
  retry(3)
})

test('stopping a subscription cancels confirmation and pending recovery', (t) => {
  const feed = setup(t, { kind: 'inbox' })
  feed.open()
  feed.stop()
  feed.receive(ready)
  feed.tick(10_000)
  feed.end(1006)
  feed.stop()
  feed.online(true)
  feed.tick(5_000)
  assert.deepEqual(feed.actions, ['waiting'])
})
