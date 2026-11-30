import { test } from 'node:test'
import assert from 'node:assert/strict'
import { PAGINATION_MAX_SIZE } from '@chaimir/api-client'
import { collectAllPages } from './allPages.ts'

function fakeLoader(items: number[], { total = items.length, maxSize = PAGINATION_MAX_SIZE } = {}) {
  const requests: { page: number; size: number }[] = []
  const loader = async ({ page, size: requestedSize }: { page: number; size: number }) => {
    requests.push({ page, size: requestedSize })
    const size = Math.min(requestedSize, maxSize)
    return { list: items.slice((page - 1) * size, page * size), total, page, size }
  }
  return { loader, requests }
}

test('跨页拼接全部记录,取到总数即停', async () => {
  const items = Array.from({ length: PAGINATION_MAX_SIZE * 2 }, (_, index) => index)
  const { loader, requests } = fakeLoader(items)
  assert.deepEqual(await collectAllPages(loader), items)
  assert.deepEqual(requests.map(({ page }) => page), [1, 2])
})

test('一页就够时只请求一次', async () => {
  const { loader, requests } = fakeLoader([1, 2, 3])
  assert.deepEqual(await collectAllPages(loader), [1, 2, 3])
  assert.deepEqual(requests, [{ page: 1, size: PAGINATION_MAX_SIZE }])
})

test('服务端返回更小的有效页大小时仍取齐记录', async () => {
  const { loader, requests } = fakeLoader([1, 2, 3, 4, 5], { maxSize: 2 })
  assert.deepEqual(await collectAllPages(loader), [1, 2, 3, 4, 5])
  assert.deepEqual(requests, [{ page: 1, size: PAGINATION_MAX_SIZE }, { page: 2, size: 2 }, { page: 3, size: 2 }])
})

test('总数虚高时:不满一页就是最后一页', async () => {
  const { loader, requests } = fakeLoader([1, 2, 3], { total: 500, maxSize: 2 })
  assert.deepEqual(await collectAllPages(loader), [1, 2, 3])
  assert.deepEqual(requests.map(({ page }) => page), [1, 2])
})

test('总数虚高且恰好整页时:遇到空页即停', async () => {
  const { loader, requests } = fakeLoader([1, 2], { total: 500, maxSize: 2 })
  assert.deepEqual(await collectAllPages(loader), [1, 2])
  assert.deepEqual(requests.map(({ page }) => page), [1, 2])
})

test('服务端返回已读取的页码时拒绝拼接', async () => {
  const { loader } = fakeLoader([1, 2, 3], { maxSize: 2 })
  await assert.rejects(collectAllPages(({ size }) => loader({ page: 1, size })), /分页范围/)
})

test('服务端中途改变页大小时拒绝拼接', async () => {
  const { loader } = fakeLoader([1, 2, 3], { maxSize: 2 })
  await assert.rejects(collectAllPages(({ page, size }) => loader({ page, size: page === 2 ? 1 : size })), /分页范围/)
})
