type SocketEvent =
  | { type: 'open' }
  | { type: 'interrupted' }
  | { type: 'closed'; code: number }
  | { type: 'connect-failed'; cause: unknown }

interface SocketHandlers {
  onStatus: (event: SocketEvent) => void
  onMessage: (data: string) => void
  onBinaryMessage: (data: Uint8Array) => void
}

/** Owns one attempt, including the interval before a socket exists. */
export function startTicketedWebSocket(
  url: string,
  issueTicket: (url: string) => Promise<string | null>,
  handlers: SocketHandlers,
) {
  let disposed = false
  let socket: WebSocket | undefined

  async function connect() {
    const address = new URL(url)
    const ticket = await issueTicket(address.href)
    if (disposed) return
    if (!ticket) throw new Error('WebSocket 票据为空')

    address.searchParams.set('ticket', ticket)
    const connection = new WebSocket(address)
    connection.binaryType = 'arraybuffer'
    socket = connection

    connection.onopen = () => {
      if (socket === connection) handlers.onStatus({ type: 'open' })
    }
    connection.onmessage = ({ data }: MessageEvent<unknown>) => {
      if (socket !== connection) return
      if (typeof data === 'string') handlers.onMessage(data)
      else if (data instanceof ArrayBuffer) handlers.onBinaryMessage(new Uint8Array(data))
    }
    connection.onerror = () => {
      if (socket === connection) handlers.onStatus({ type: 'interrupted' })
    }
    connection.onclose = ({ code }) => {
      if (socket !== connection) return
      socket = undefined
      handlers.onStatus({ type: 'closed', code })
    }
  }

  void connect().catch((cause: unknown) => {
    if (!disposed) handlers.onStatus({ type: 'connect-failed', cause })
  })

  return {
    send(data: string | ArrayBuffer) {
      if (!socket || socket.readyState !== WebSocket.OPEN) return false
      socket.send(data)
      return true
    },
    close() {
      disposed = true
      const connection = socket
      socket = undefined
      if (connection?.readyState === WebSocket.OPEN || connection?.readyState === WebSocket.CONNECTING) {
        connection.close()
      }
    },
  }
}
