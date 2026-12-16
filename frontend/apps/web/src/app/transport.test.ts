import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { ApiClient, createApi, sandboxToolOrigin } from '@chaimir/api-client'

function mockLocation(t: TestContext, url: string) {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'window')
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'window', original)
    else Reflect.deleteProperty(globalThis, 'window')
  })
  const window = { location: new URL(url) }
  Object.defineProperty(globalThis, 'window', { configurable: true, value: window })
  return window
}

test('browser transports keep the platform origin and their distinct contract paths', (t) => {
  const api = createApi()
  const window = mockLocation(t, 'https://school.example')
  for (const [page, socketOrigin] of [
    ['https://school.example:8443/student/home', 'wss://school.example:8443'],
    ['http://localhost:8080/student/home', 'ws://localhost:8080'],
  ] as const) {
    window.location = new URL(page)
    assert.equal(api.eventWebSocketUrl(), socketOrigin + '/api/ws')
    assert.equal(api.sandbox.getTerminalWsUrl('s/1', 'node & shell'), socketOrigin + '/api/v1/sandbox/sandboxes/s%2F1/terminal?container=node+%26+shell')
    assert.equal(api.contest.getSandboxProgressWsUrl('s/1'), socketOrigin + '/api/v1/contest/sandboxes/s%2F1/progress')
    assert.equal(api.sim.getStreamWsUrl('r/1'), socketOrigin + '/api/v1/sim/sessions/r%2F1/stream')
    assert.equal(api.storage.streamUrl('grant & id'), '/api/v1/storage/download?token=grant+%26+id')
  }
})

test('workspace tool transports validate the address before issuing a path ticket', async (t) => {
  const app = 'https://school.example'
  const tools = 'https://tools.example:8443'
  mockLocation(t, app)
  assert.equal(sandboxToolOrigin(` ${tools}/ `, app), tools)

  const issued: string[] = []
  const api = createApi()
  t.mock.method(api.identity, 'issueBrowserAccessTicket', async (path: string) => {
    issued.push(path)
    return { ticket: 'one & two' }
  })
  for (const [url, prefix] of [
    [api.sandbox.getToolProxyUrl.bind(api.sandbox), '/api/v1/sandbox/sandboxes/17/tools/explorer'],
    [api.contest.getSandboxToolProxyUrl.bind(api.contest), '/api/v1/contest/sandboxes/17/tools/explorer'],
  ] as const) {
    const before = issued.length
    await assert.rejects(url('17', 'explorer', '', app), /独立/)
    await assert.rejects(url('17', 'explorer', '', tools + '/?'), /HTTPS origin/)
    await assert.rejects(url('17', 'explorer', 'page?theme=dark', tools), /路径/)
    assert.equal(issued.length, before)
    const link = new URL(await url('17', 'explorer', '/docs/使用%20说明', tools))
    assert.equal(link.origin, tools)
    assert.equal(decodeURI(link.pathname), prefix + '/docs/使用 说明')
    assert.equal(link.searchParams.get('ticket'), 'one & two')
    assert.deepEqual(issued.slice(before), [prefix])
  }
})

test('task artifact downloads issue a fresh grant and use the shared attachment transport', async (t) => {
  const api = createApi()
  const file = { blob: new Blob(['row']), fileName: 'server-name.csv' }
  const denied = new Error('grant denied')
  const unavailable = new Error('attachment unavailable')
  const calls: unknown[][] = []
  let grantNumber = 0
  t.mock.method(ApiClient.prototype, 'post', async (path: string) => {
    calls.push(['issue', path])
    if (path.includes('/denied/')) throw denied
    return { token: 'token-' + ++grantNumber }
  })
  t.mock.method(ApiClient.prototype, 'getAttachment', async (path: string, params: { token: string }) => {
    calls.push(['consume', path, params])
    if (params.token === 'token-1') throw unavailable
    return file
  })

  await assert.rejects(api.transfer.downloadArtifact('denied'), (error) => error === denied)
  await assert.rejects(api.transfer.downloadArtifact('a/b'), (error) => error === unavailable)
  assert.strictEqual(await api.transfer.downloadArtifact('a/b'), file)
  assert.deepEqual(calls, [
    ['issue', '/transfer/tasks/denied/download-grant'],
    ['issue', '/transfer/tasks/a%2Fb/download-grant'],
    ['consume', '/storage/download', { token: 'token-1' }],
    ['issue', '/transfer/tasks/a%2Fb/download-grant'],
    ['consume', '/storage/download', { token: 'token-2' }],
  ])
  assert.equal('downloadGrant' in api.transfer, false)
})
