import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { startTicketedWebSocket } from './ticketedWebSocket'

const url = 'wss://school.example/api/v1/sandbox/sandboxes/s1/terminal?container=node'

function setup(t: TestContext) {
  const sockets: Socket[] = []
  const events: unknown[] = []
  class Socket {
    static CONNECTING = 0
    static OPEN = 1
    readyState = Socket.CONNECTING
    binaryType = ''
    closes = 0
    sent: (string | ArrayBuffer)[] = []
    onopen?: () => void
    onmessage?: (event: { data: unknown }) => void
    onerror?: () => void
    onclose?: (event: { code: number }) => void

    constructor(readonly address: URL) { sockets.push(this) }
    send(data: string | ArrayBuffer) { this.sent.push(data) }
    close() {
      this.closes++
      this.readyState = 3
      this.onclose?.({ code: 1000 })
    }
  }

  const original = Object.getOwnPropertyDescriptor(globalThis, 'WebSocket')
  Object.defineProperty(globalThis, 'WebSocket', { configurable: true, value: Socket })
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'WebSocket', original)
    else Reflect.deleteProperty(globalThis, 'WebSocket')
  })

  return {
    sockets,
    events,
    start: (issue: (url: string) => Promise<string | null>, onOpen?: () => void) => startTicketedWebSocket(url, issue, {
      onStatus: (event) => {
        events.push(event)
        if (event.type === 'open') onOpen?.()
      },
      onMessage: (text) => events.push(text),
      onBinaryMessage: (bytes) => events.push([...bytes]),
    }),
  }
}

test('a released attempt drops a late ticket or a late ticket error', async (t) => {
  const { start, events, sockets } = setup(t)
  let finish!: () => void
  const gate = new Promise<void>((resolve) => { finish = resolve })
  const released = start(async () => { await gate; return 'unused' })
  const failed = start(async () => { await gate; throw new Error('unused') })
  released.close()
  failed.close()
  finish()
  await setImmediate()
  assert.equal(released.send('discarded'), false)
  assert.deepEqual(sockets, [])
  assert.deepEqual(events, [])
})

test('one ticket opens one socket, preserving the target and ordered text and bytes', async (t) => {
  const { start, events, sockets } = setup(t)
  const requested: string[] = []
  const attempt = start(async (target) => { requested.push(target); return 'one + ticket' }, () => {
    assert.equal(attempt.send('size'), true)
  })
  assert.equal(attempt.send('before-ticket'), false)
  await setImmediate()
  assert.deepEqual(requested, [url])
  assert.equal(sockets.length, 1)
  const [socket] = sockets
  assert.equal(socket.address.pathname, '/api/v1/sandbox/sandboxes/s1/terminal')
  assert.deepEqual([...socket.address.searchParams], [['container', 'node'], ['ticket', 'one + ticket']])
  assert.equal(socket.binaryType, 'arraybuffer')
  assert.equal(attempt.send('before-open'), false)
  socket.readyState = 1
  socket.onopen?.()
  const first = Uint8Array.of(0xe4, 0xb8).buffer
  socket.onmessage?.({ data: first })
  socket.onmessage?.({ data: Uint8Array.of(0xad).buffer })
  socket.onmessage?.({ data: 'text' })
  assert.deepEqual(events, [{ type: 'open' }, [0xe4, 0xb8], [0xad], 'text'])
  assert.equal(attempt.send(first), true)
  assert.deepEqual(socket.sent, ['size', first])
  attempt.close()
  attempt.close()
  socket.onmessage?.({ data: 'old' })
  socket.onopen?.()
  socket.onerror?.()
  socket.onclose?.({ code: 1008 })
  assert.equal(attempt.send('after-release'), false)
  assert.equal(socket.closes, 1)
  assert.deepEqual(events, [{ type: 'open' }, [0xe4, 0xb8], [0xad], 'text'])
})

test('active failures report their cause or close code and native close ends delivery', async (t) => {
  const { start, events, sockets } = setup(t)
  const cause = new Error('ticket rejected')
  start(async () => { throw cause })
  await setImmediate()
  assert.deepEqual(events, [{ type: 'connect-failed', cause }])
  assert.equal(sockets.length, 0)

  const attempt = start(async () => 'accepted')
  await setImmediate()
  const [socket] = sockets
  socket.onerror?.()
  socket.readyState = 3
  socket.onclose?.({ code: 1008 })
  socket.onmessage?.({ data: 'after-close' })
  assert.equal(attempt.send('discarded'), false)
  assert.deepEqual(events, [{ type: 'connect-failed', cause }, { type: 'interrupted' }, { type: 'closed', code: 1008 }])
})
