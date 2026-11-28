import { useEffect, useRef, useState } from 'react'
import { api } from '../../app/api'
import { useTicketedWebSocket } from '../../hooks/useTicketedWebSocket'
import { startEventSubscription } from './eventSubscription'

const CONFIRMATION_TIMEOUT_MS = 10_000

/** The topic comes from the authorized HTTP response; push never supplies business state. */
export function useEventSubscription(topic: string | undefined, invalidate: () => void) {
  const subscription = useRef<ReturnType<typeof startEventSubscription> | undefined>(undefined)
  const [feed, setFeed] = useState<'waiting' | 'live' | 'timeout'>('waiting')
  const invalidateRef = useRef(invalidate)
  useEffect(() => {
    invalidateRef.current = invalidate
  }, [invalidate])

  const socket = useTicketedWebSocket({
    url: topic ? api.eventWebSocketUrl() : undefined,
    scope: topic,
    onOpen: () => {
      if (!topic) return
      setFeed('waiting')
      const next = startEventSubscription(topic, () => setFeed('live'), () => invalidateRef.current())
      subscription.current = next
      socket.send(next.request)
    },
    onMessage: (data) => subscription.current?.receive(data),
  })

  const waiting = socket.status === 'open' && feed === 'waiting'
  useEffect(() => {
    if (!waiting) return
    const timer = window.setTimeout(
      () => setFeed((current) => current === 'waiting' ? 'timeout' : current),
      CONFIRMATION_TIMEOUT_MS
    )
    return () => window.clearTimeout(timer)
  }, [waiting])

  return {
    live: socket.status === 'open' && feed === 'live',
    error: socket.error ?? (
      socket.status === 'closed' ? '实时更新已断开。' :
      socket.status === 'open' && feed === 'timeout' ? '服务器未确认实时订阅。' : undefined
    ),
    reconnect: socket.reconnect,
  }
}
