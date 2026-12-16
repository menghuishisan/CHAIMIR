import assert from 'node:assert/strict'
import { test } from 'node:test'
import { ApiError } from '@chaimir/api-client'
import { ResourceError, ResourceRetry } from './index'
import { RESOURCE_LOAD_FAILED_MESSAGE, traceHintText } from '../../utils/userFacingError'

test('resource errors show the server message and one trace hint and retry the same read', () => {
  let reloads = 0
  const view = ResourceError({
    resource: {
      error: new ApiError('读取被拒绝', 'RESOURCE_FORBIDDEN', 'server-trace-42'),
      reload: () => { reloads += 1 },
      retrying: false,
    },
    surface: 'compact',
  })

  const { role, children: [message, hint, retry] } = view.props
  assert.equal(role, 'alert')
  assert.equal(message.props.children, '读取被拒绝')
  assert.equal(hint.props.children, traceHintText('server-trace-42'))
  assert.equal(retry.props.size, 'sm')
  const control = ResourceRetry(retry.props)
  assert.equal(control.props.children, '重新加载')
  control.props.onClick()
  assert.equal(reloads, 1)
})

test('resource errors without a trace do not invent a support number', () => {
  for (const error of [null, new ApiError(RESOURCE_LOAD_FAILED_MESSAGE)]) {
    const view = ResourceError({ resource: { error, reload() {}, retrying: false } })
    const [message, hint] = view.props.children
    assert.equal(message.props.children, RESOURCE_LOAD_FAILED_MESSAGE)
    assert.equal(hint, null)
  }
})
