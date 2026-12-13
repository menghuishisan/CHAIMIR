import assert from 'node:assert/strict'
import test from 'node:test'
import { canRejudgeTask, contestSolveSubmissionId } from './useRejudgeTask'

test('contest solve rejudge routes use only canonical submission source references', () => {
  assert.equal(contestSolveSubmissionId('contest:2026:submission:123456789012345678'), '123456789012345678')
  assert.equal(contestSolveSubmissionId('contest:2026:battle:123456789012345678'), undefined)
  assert.equal(contestSolveSubmissionId('contest:2026:submission:0123'), undefined)
  assert.equal(contestSolveSubmissionId('contest:26:submission:123'), undefined)
  assert.equal(canRejudgeTask('teaching:assignment:123'), true)
  assert.equal(canRejudgeTask('contest:2026:submission:123'), true)
  assert.equal(canRejudgeTask('contest:2026:battle:123'), false)
})
