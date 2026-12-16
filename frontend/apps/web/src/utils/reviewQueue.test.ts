// reviewQueue.test.ts 验证审阅队列的移动规则(设计 §6 QueueDetailLayout:提交后自动进下一条):
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { nextPendingId } from './reviewQueue.ts'

const items = [
  { id: 'a', done: true },
  { id: 'b', done: false },
  { id: 'c', done: true },
  { id: 'd', done: false },
]
const isPending = (item: { done: boolean }) => !item.done
const getId = (item: { id: string }) => item.id

test('下一条待处理:先往后找,后面没有再从头找,不包含当前条', () => {
  assert.equal(nextPendingId(items, 'b', isPending, getId), 'd')
  assert.equal(nextPendingId(items, 'd', isPending, getId), 'b')
  assert.equal(nextPendingId([{ id: 'x', done: false }], 'x', isPending, getId), undefined)
})

test('下一条待处理:全部处理完时为空', () => {
  assert.equal(
    nextPendingId(
      items.map((item) => ({ ...item, done: true })),
      'a',
      isPending,
      getId,
    ),
    undefined,
  )
})

test('复合业务键可直接作为无代理ID的审阅队列键', () => {
  const reports = [
    { instanceId: '10', studentId: '21', done: true },
    { instanceId: '10', studentId: '22', done: false },
  ]
  const reportKey = (item: (typeof reports)[number]) => item.instanceId + ':' + item.studentId
  assert.equal(nextPendingId(reports, '10:21', (item) => !item.done, reportKey), '10:22')
})
