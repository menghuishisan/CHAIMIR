import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api } from '../app/api'
import { errorDiagnostics, userFacingErrorMessage } from '../utils/userFacingError'

export type SocketStatus = 'idle' | 'connecting' | 'open' | 'closed' | 'error'

export interface TicketedSocketState {
  status: SocketStatus
  /** 用户向失败文案;技术原因进控制台,不上界面 */
  error?: string
  closeCode?: number
  /** 向服务端发送文本或原始字节;未连接时返回 false 并给出用户向状态 */
  send: (data: string | ArrayBuffer) => boolean
  /** 重新换票并建连 */
  reconnect: () => void
}

export interface TicketedSocketOptions {
  /** 目标 WS 地址;传 undefined 表示当前不需要连接(如运行时未声明该能力) */
  url: string | undefined
  /** Reconnect when the resource changes even if the endpoint stays the same. */
  scope?: string
  /** 收到一段服务端文本消息 */
  onMessage?: (data: string) => void
  /** 按到达顺序收到原始二进制消息,由消费者按其流协议处理 */
  onBinaryMessage?: (data: Uint8Array) => void
  /** 连接就绪 */
  onOpen?: () => void
}

/** 使用绑定到目标路径的短时票据建连。重连时重新签发，卸载时关闭。 */
export function useTicketedWebSocket(options: TicketedSocketOptions): TicketedSocketState {
  const { url, scope, onMessage, onBinaryMessage, onOpen } = options
  const [attempt, setAttempt] = useState(0)
  const connection = useMemo(() => ({ url, scope, attempt }), [url, scope, attempt])
  const [state, setState] = useState<{
    connection: typeof connection
    status: SocketStatus
    error?: string
    closeCode?: number
  }>()
  const socketRef = useRef<WebSocket | undefined>(undefined)
  const activeConnection = useRef<typeof connection | undefined>(undefined)

  // 回调更新不应重连，也不应让连接读到尚未提交的渲染。
  const handlersRef = useRef({ onMessage, onBinaryMessage, onOpen })
  useEffect(() => {
    handlersRef.current = { onMessage, onBinaryMessage, onOpen }
  }, [onMessage, onBinaryMessage, onOpen])

  useEffect(() => {
    const { url } = connection
    if (!url) return

    let active = true
    activeConnection.current = connection

    const connect = async () => {
      const address = new URL(url, window.location.href)
      const ticket = await api.webSocketTicketProvider(address.href)
      if (!active) return
      if (!ticket) throw new Error('WebSocket 票据为空')

      address.searchParams.set('ticket', ticket)
      const socket = new WebSocket(address)
      socket.binaryType = 'arraybuffer'
      socketRef.current = socket

      socket.onopen = () => {
        if (!active) return
        setState({ connection, status: 'open' })
        handlersRef.current.onOpen?.()
      }
      socket.onmessage = (event: MessageEvent<unknown>) => {
        if (!active) return
        if (typeof event.data === 'string') {
          handlersRef.current.onMessage?.(event.data)
          return
        }
        if (event.data instanceof ArrayBuffer) {
          handlersRef.current.onBinaryMessage?.(new Uint8Array(event.data))
        }
      }
      socket.onerror = () => {
        if (!active) return
        console.error('[ws] 连接出错')
        setState({ connection, status: 'error', error: '实时连接中断。可以重试连接。' })
      }
      socket.onclose = (event) => {
        if (!active) return
        if (socketRef.current === socket) socketRef.current = undefined
        setState((current) =>
          current?.connection === connection && current.status === 'error'
            ? { ...current, closeCode: event.code }
            : { connection, status: 'closed', closeCode: event.code }
        )
      }
    }

    void connect().catch((cause: unknown) => {
      if (!active) return
      console.error('[ws] 建立连接失败', errorDiagnostics(cause))
      setState({
        connection,
        status: 'error',
        error: userFacingErrorMessage(cause, '实时连接未能建立，请稍后重试。'),
      })
    })

    return () => {
      active = false
      activeConnection.current = undefined
      const socket = socketRef.current
      socketRef.current = undefined
      if (socket && (socket.readyState === WebSocket.OPEN || socket.readyState === WebSocket.CONNECTING)) {
        socket.close()
      }
    }
  }, [connection])

  // 输入订阅持有稳定函数；连接启停只替换 socket，不重建终端。
  const send = useCallback((data: string | ArrayBuffer) => {
    const socket = socketRef.current
    if (socket && socket.readyState === WebSocket.OPEN) {
      socket.send(data)
      return true
    }
    const connection = activeConnection.current
    if (connection) {
      setState((current) => ({
        connection,
        status: current?.connection === connection ? current.status : 'connecting',
        error: '实时连接尚未就绪,请稍后重试。',
      }))
    }
    return false
  }, [])

  const reconnect = useCallback(() => setAttempt((current) => current + 1), [])
  const current = state?.connection === connection ? state : undefined

  return useMemo(
    () => ({
      status: url ? (current?.status ?? 'connecting') : 'idle',
      error: url ? current?.error : undefined,
      closeCode: url ? current?.closeCode : undefined,
      send,
      reconnect,
    }),
    [current, reconnect, send, url],
  )
}
