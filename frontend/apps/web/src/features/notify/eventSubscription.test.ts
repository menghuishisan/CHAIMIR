import assert from 'node:assert/strict'
import test from 'node:test'
import { startEventSubscription } from './eventSubscription'

const topic = 'tenant:20:contest:55:leaderboard'
const otherTopic = 'tenant:10:experiment:88:progress'
const ack = JSON.stringify({ type: 'subscribed', topics: [topic] })
const change = JSON.stringify({ topic, payload: { contest_id: '55' } })

test('M10 uses the supplied topic, requires its confirmation and reads on confirmation and push', () => {
  const actions: string[] = []
  const feed = startEventSubscription(topic, () => actions.push('confirmed'), () => actions.push('read'))
  assert.deepEqual(JSON.parse(feed.request), { action: 'subscribe', topics: [topic] })
  feed.receive(change)
  feed.receive(JSON.stringify({ type: 'subscribed', topics: [otherTopic] }))
  assert.deepEqual(actions, [])

  feed.receive(ack)
  feed.receive(ack)
  feed.receive(change)
  assert.deepEqual(actions, ['confirmed', 'read', 'read'])
})

test('M10 ignores personal, foreign, malformed and non-envelope frames after confirmation', () => {
  let reads = 0
  const feed = startEventSubscription(topic, () => {}, () => reads++)
  feed.receive(ack)
  for (const frame of [
    '{', 'null', '[]',
    JSON.stringify({ topic: 'tenant:10:notify:21', payload: { type: 'unread', unread: 2 } }),
    JSON.stringify({ topic: otherTopic, payload: { contest_id: '55' } }),
    JSON.stringify({ type: 'subscribed', topics: topic }),
    JSON.stringify({ topic }),
    JSON.stringify({ contest_id: '55' }),
  ]) feed.receive(frame)
  assert.equal(reads, 1)
})

test('a new M10 connection starts unconfirmed even when it uses the same topic', () => {
  let reads = 0
  const open = () => startEventSubscription(topic, () => {}, () => reads++)
  open().receive(ack)
  const next = open()
  next.receive(change)
  assert.equal(reads, 1)
  next.receive(ack)
  next.receive(change)
  assert.equal(reads, 3)
})
