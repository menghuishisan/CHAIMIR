import assert from 'node:assert/strict'
import { test } from 'node:test'
import { CourseStatus, type Course, type PaginatedResponse } from '@chaimir/api-client'
import { loadStudentCourses } from './studentCourses'

const page = { page: 4, size: 24 }
const running = String(CourseStatus.RUNNING)

function response(total: number): PaginatedResponse<Course> {
  return { ...page, list: [], total, facets: { status: { [running]: total } } }
}

test('an out-of-range running page keeps its total and facets without a separate count read', async () => {
  const calls: unknown[] = []
  const source = response(30)
  const result = await loadStudentCourses(async (query) => {
    calls.push(query)
    return source
  }, '', page)
  assert.deepEqual(calls, [{ ...page, role: 'student', status: CourseStatus.RUNNING }])
  assert.deepEqual(result, { ...source, selectedStatus: running })
})

test('a confirmed zero running total loads all courses at the requested page', async () => {
  const calls: unknown[] = []
  const all = { ...response(7), facets: { status: { [CourseStatus.ENDED]: 7 } } }
  const result = await loadStudentCourses(async (query) => {
    calls.push(query)
    return calls.length === 1 ? response(0) : all
  }, '', page)
  assert.deepEqual(calls, [
    { ...page, role: 'student', status: CourseStatus.RUNNING },
    { ...page, role: 'student' },
  ])
  assert.deepEqual(result, { ...all, selectedStatus: 'all' })
})

test('explicit deep links retain their segment even when it is empty', async () => {
  for (const selected of [running, String(CourseStatus.PUBLISHED), String(CourseStatus.ENDED), 'all']) {
    const calls: unknown[] = []
    const result = await loadStudentCourses(async (query) => {
      calls.push(query)
      return response(0)
    }, selected, page)
    assert.deepEqual(calls, [{ ...page, role: 'student', status: selected === 'all' ? undefined : Number(selected) }])
    assert.equal(result.selectedStatus, selected)
    assert.equal(result.total, 0)
  }
})

test('failure of either required read reaches the list retry instead of becoming an empty result', async () => {
  for (const failAt of [1, 2]) {
    let reads = 0
    const failure = new Error('课程读取失败')
    await assert.rejects(loadStudentCourses(async () => {
      reads += 1
      if (reads === failAt) throw failure
      return response(0)
    }, '', page), (error) => error === failure)
    assert.equal(reads, failAt)
  }
})

test('an all-courses reload on page one does not run the default selection', async () => {
  const calls: unknown[] = []
  const result = await loadStudentCourses(async (query) => {
    calls.push(query)
    return { ...response(1), page: 1 }
  }, 'all', { page: 1, size: 24 })
  assert.deepEqual(calls, [{ page: 1, size: 24, role: 'student', status: undefined }])
  assert.equal(result.selectedStatus, 'all')
})
