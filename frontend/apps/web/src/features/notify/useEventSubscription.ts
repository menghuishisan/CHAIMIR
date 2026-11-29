import { useLayoutEffect, useRef, useState } from 'react'
import { api } from '../../app/api'
import { useTicketedWebSocket } from '../../hooks/useTicketedWebSocket'
import { createEventSubscription, type EventSelection, type FeedStatus } from './eventSubscription'

/** The server assigns the inbox topic; workspaces use the topic from their authorized response. */
export function useEventSubscription(selection: EventSelection | undefined, invalidate: () => void) {
  const inbox = selection?.kind === 'inbox'
  const topic = selection?.kind === 'topic' ? selection.topic : undefined
  const subscription = useRef<ReturnType<typeof createEventSubscription> | undefined>(undefined)
  const [feed, setFeed] = useState<FeedStatus>('waiting')

  const socket = useTicketedWebSocket({
    url: selection ? api.eventWebSocketUrl() : undefined,
    scope: topic,
    onOpen: () => {
      const request = subscription.current?.open()
      if (request) socket.send(request)
    },
    onMessage: (data) => subscription.current?.receive(data, invalidate),
    onEnd: (code) => subscription.current?.end(code),
  })

  const { reconnect } = socket
  useLayoutEffect(() => {
    if (topic === undefined && !inbox) return
    const current = createEventSubscription(
      topic === undefined ? { kind: 'inbox' } : { kind: 'topic', topic }, setFeed, reconnect,
    )
    subscription.current = current
    return () => {
      subscription.current = undefined
      current.stop()
    }
  }, [inbox, topic, reconnect])

  return {
    live: socket.status === 'open' && feed === 'live',
    error: socket.error ?? (
      socket.status === 'closed' ? '实时更新已断开。' :
      socket.status === 'open' && feed === 'timeout' ? '服务器未确认实时订阅。' : undefined
    ),
    reconnect() {
      subscription.current?.stop()
      reconnect()
    },
  }
}
