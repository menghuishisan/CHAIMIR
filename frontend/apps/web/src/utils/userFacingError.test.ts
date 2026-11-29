import assert from 'node:assert/strict'
import { test } from 'node:test'
import { ApiError } from '@chaimir/api-client'
import { traceHintText, traceIdOf, userFacingErrorMessage } from './userFacingError'

test('only a server-issued trace is included alongside the original API reason', () => {
  const message = '当前学校暂时禁止读取此列表。'
  const traceId = '1234567890abcdef1234567890abcdef'
  const withTrace = new ApiError(message, 'DENIED', traceId)
  const withoutTrace = new ApiError(message, 'DENIED')

  assert.equal(traceHintText(traceId), '如需帮助，请提供编号 1234567890abcdef1234567890abcdef。')
  assert.equal(userFacingErrorMessage(withTrace, '读取失败'), message + ' ' + traceHintText(traceId))
  assert.equal(traceIdOf(withTrace), traceId)
  assert.equal(userFacingErrorMessage(withoutTrace, '读取失败'), message)
  assert.equal(traceIdOf(withoutTrace), undefined)
})

test('a client exception cannot expose its reason or a lookalike support number', () => {
  const cause = Object.assign(new Error('internal failure'), { traceId: 'client-number' })
  assert.equal(userFacingErrorMessage(cause, '读取失败'), '读取失败')
  assert.equal(traceIdOf(cause), undefined)
})
