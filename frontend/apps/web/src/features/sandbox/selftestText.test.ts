import { test } from 'node:test'
import assert from 'node:assert/strict'
import { selftestStageText } from './selftestText.ts'

test('基础协议失败显示为可理解的自检阶段', () => {
  assert.equal(selftestStageText('protocol'), '验证基础协议')
})
