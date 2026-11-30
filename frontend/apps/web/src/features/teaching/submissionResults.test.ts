import assert from 'node:assert/strict'
import { setImmediate } from 'node:timers/promises'
import { test } from 'node:test'
import { SubmissionStatus, type Submission } from '@chaimir/api-client'
import { startResourceReads } from '../../hooks/resourceReads'
import { submissionResultsNeedRefresh } from './submissionResults'

const submission = (patch: Partial<Submission> = {}): Submission => ({
  id: '1', assignment_id: '10', student_id: '20', attempt_no: 1,
  content: {}, manual_max_score: 0, is_late: false,
  status: SubmissionStatus.SUBMITTED, submitted_at: '2026-11-30T00:00:00Z',
  ...patch,
})
const page = (list: Submission[], total = list.length, page = 1) => ({ list, total, page })

test('grading and divergent results keep polling until both views agree', () => {
  const pending = page([submission()])
  const graded = page([submission({ status: SubmissionStatus.GRADED, final_score: 90 })])
  assert.equal(submissionResultsNeedRefresh(pending, pending), true)
  assert.equal(submissionResultsNeedRefresh(graded, pending), true)
  assert.equal(submissionResultsNeedRefresh(pending, graded), true)
  assert.equal(submissionResultsNeedRefresh(graded, graded), false)
  const corrected = page([submission({ status: SubmissionStatus.GRADED, final_score: 95 })])
  assert.equal(submissionResultsNeedRefresh(corrected, graded), true)
})

test('pagination preserves its independent content while totals and first page converge', () => {
  const old = submission({ id: '1', status: SubmissionStatus.GRADED })
  const newest = submission({ id: '2', status: SubmissionStatus.GRADED })
  const latest = page([newest], 2)
  assert.equal(submissionResultsNeedRefresh(latest, page([old], 2)), true)
  assert.equal(submissionResultsNeedRefresh(latest, page([old], 2, 2)), false)
  assert.equal(submissionResultsNeedRefresh(latest, page([old], 1, 2)), true)
  assert.equal(submissionResultsNeedRefresh(page([], 0), page([], 0)), false)
  assert.equal(submissionResultsNeedRefresh(null, page([old])), false)
  assert.equal(submissionResultsNeedRefresh(latest, null), false)
})

test('failed background history read retains pending reconciliation until recovery', async () => {
  const pending = page([submission()])
  const graded = page([submission({ status: SubmissionStatus.GRADED, final_score: 90 })])
  let history = pending
  let serverResult = pending
  let fail = false
  let failures = 0
  const reads = startResourceReads(
    async () => { if (fail) throw new Error('offline'); return serverResult },
    value => { history = value },
    (_, mode) => { assert.equal(mode, 'background'); failures++ },
  )
  try {
    await setImmediate()
    serverResult = graded
    fail = true
    reads.refresh()
    await setImmediate()
    assert.equal(failures, 1)
    assert.equal(submissionResultsNeedRefresh(graded, history), true)
    fail = false
    reads.refresh()
    await setImmediate()
    assert.equal(history, graded)
    assert.equal(submissionResultsNeedRefresh(graded, history), false)
  } finally {
    reads.dispose()
  }
})
