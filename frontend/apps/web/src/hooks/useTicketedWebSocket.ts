import { useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { api } from '../app/api'
import { errorDiagnostics, userFacingErrorMessage } from '../utils/userFacingError'
import { startTicketedWebSocket } from './ticketedWebSocket'

export type SocketStatus = 'idle' | 'connecting' | 'open' | 'closed' | 'error'

export interface TicketedSocketState {
  status: SocketStatus
  /** 用户向失败文案;技术原因进控制台,不上界面 */
  error?: string
  /** 向当前连接发送文本或原始字节；未开放时不排队，返回 false。 */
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
  /** 当前尝试已结束：原生关闭码；换票或构造失败时无关闭码。主动释放不回调。 */
  onEnd?: (code?: number) => void
}

/** 使用绑定到目标路径的短时票据建连。重连时重新签发，卸载时关闭。 */
export function useTicketedWebSocket(options: TicketedSocketOptions): TicketedSocketState {
  const { url, scope, onMessage, onBinaryMessage, onOpen, onEnd } = options
  const [attempt, setAttempt] = useState(0)
  const connection = useMemo(() => ({ url, scope, attempt }), [url, scope, attempt])
  const [state, setState] = useState<{
    connection: typeof connection
    status: SocketStatus
    error?: string
  }>()
  const transport = useRef<ReturnType<typeof startTicketedWebSocket> | undefined>(undefined)

  // 回调更新不应重连，也不应让连接读到尚未提交的渲染。
  const handlersRef = useRef({ onMessage, onBinaryMessage, onOpen, onEnd })
  useLayoutEffect(() => {
    handlersRef.current = { onMessage, onBinaryMessage, onOpen, onEnd }
  }, [onMessage, onBinaryMessage, onOpen, onEnd])

  // 提交新资源时先释放旧连接，不能等到本次提交后的被动清理。
  useLayoutEffect(() => {
    const { url } = connection
    if (!url) return

    const current = startTicketedWebSocket(url, (address) => api.webSocketTicketProvider(address), {
      onMessage: (data) => handlersRef.current.onMessage?.(data),
      onBinaryMessage: (data) => handlersRef.current.onBinaryMessage?.(data),
      onStatus: (event) => {
        switch (event.type) {
          case 'open':
            setState({ connection, status: 'open' })
            handlersRef.current.onOpen?.()
            break
          case 'interrupted':
            console.error('[ws] 连接出错')
            setState({ connection, status: 'error', error: '实时连接中断。可以重试连接。' })
            break
          case 'closed':
            setState((previous) =>
              previous?.connection === connection && previous.status === 'error'
                ? previous
                : { connection, status: 'closed' }
            )
            handlersRef.current.onEnd?.(event.code)
            break
          case 'connect-failed':
            console.error('[ws] 建立连接失败', errorDiagnostics(event.cause))
            setState({
              connection,
              status: 'error',
              error: userFacingErrorMessage(event.cause, '实时连接未能建立，请稍后重试。'),
            })
            handlersRef.current.onEnd?.()
            break
        }
      },
    })
    transport.current = current

    return () => {
      transport.current = undefined
      current.close()
    }
  }, [connection])

  // 输入订阅持有稳定函数；连接启停只替换 socket，不重建终端。
  const send = useCallback((data: string | ArrayBuffer) => transport.current?.send(data) ?? false, [])
  const reconnect = useCallback(() => {
    transport.current?.close()
    setAttempt((current) => current + 1)
  }, [])

  const current = state?.connection === connection ? state : undefined

  return useMemo(
    () => ({
      status: url ? (current?.status ?? 'connecting') : 'idle',
      error: url ? current?.error : undefined,
      send,
      reconnect,
    }),
    [current, reconnect, send, url],
  )
}
