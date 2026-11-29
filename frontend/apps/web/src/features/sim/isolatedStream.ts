// 将受控隔离流转换为共享工作台快照；连接开放不代表运行时首帧已就绪。

import { useCallback, useState } from 'react'
import type {
  JsonObject,
  RuntimeFrame,
  SimPackageDescriptor,
} from '@chaimir/sim-sdk'
import { SIM_STREAM_COMMAND, type SimStreamCommandMessage } from '@chaimir/api-client'
import { api } from '../../app/api'
import { useTicketedWebSocket, type SocketStatus } from '../../hooks/useTicketedWebSocket'
import { createIsolatedStreamProtocol, type StreamView } from './isolatedStreamProtocol'

export interface IsolatedStreamState {
  status: SocketStatus
  readOnly: boolean
  /** 用户向失败文案;技术细节进控制台 */
  error?: string
  descriptor?: SimPackageDescriptor
  snapshot?: RuntimeFrame
  /** 含重连恢复的服务端事件数。 */
  eventCount: number
  /** 推进一个推演时刻 */
  step: () => void
  /** 注入一次场景声明的操作 */
  inject: (eventType: string, payload: JsonObject, target?: string) => void
  /** 回退一步(服务端按确定性重算到上一时刻) */
  back: () => void
  /** 回到初始状态 */
  restart: () => void
  reconnect: () => void
}

export function useIsolatedSimStream(sessionId: string): IsolatedStreamState {
  const [{ frame, error: frameError }, setView] = useState<StreamView>({})
  const [protocol] = useState(() => createIsolatedStreamProtocol(setView))
  const socket = useTicketedWebSocket({
    url: api.sim.getStreamWsUrl(sessionId),
    onMessage: protocol.receive,
    onBinaryMessage: protocol.reject,
    onOpen: protocol.reset,
  })
  const { send: sendText, reconnect: reconnectSocket } = socket
  const send = useCallback((message: SimStreamCommandMessage) => protocol.send(message, sendText), [protocol, sendText])
  const reconnect = useCallback(() => {
    protocol.reset()
    reconnectSocket()
  }, [protocol, reconnectSocket])

  const step = useCallback(() => send({ type: SIM_STREAM_COMMAND.STEP }), [send])
  const back = useCallback(() => send({ type: SIM_STREAM_COMMAND.BACK }), [send])
  const restart = useCallback(() => send({ type: SIM_STREAM_COMMAND.RESTART }), [send])
  const inject = useCallback(
    (eventType: string, payload: JsonObject, target?: string) => {
      const body: JsonObject = target ? { ...payload, target } : payload
      send({ type: SIM_STREAM_COMMAND.EVENT, event_type: eventType, payload: body })
    },
    [send],
  )

  return {
    status: socket.status,
    readOnly: frame?.readOnly ?? true,
    error: socket.error ?? frameError ?? (socket.status === 'closed' ? '连接已断开，请重新连接。' : undefined),
    descriptor: frame?.descriptor,
    snapshot: frame?.snapshot,
    eventCount: frame?.eventCount ?? 0,
    step,
    inject,
    back,
    restart,
    reconnect,
  }
}
