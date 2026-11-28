import { useEffect, useRef, useState } from 'react'
import { api } from '../../app/api'
import { useTicketedWebSocket } from '../../hooks/useTicketedWebSocket'
import { startEventSubscription, type EventSelection } from './eventSubscription'

const CONFIRMATION_TIMEOUT_MS = 10_000
const INBOX_RETRY_DELAY_MS = 5_000
const INBOX_MAX_RETRIES = 3
const POLICY_VIOLATION = 1008
const NORMAL_CLOSURE = 1000

/** The server assigns the inbox topic; workspaces use the topic from their authorized response. */
export function useEventSubscription(selection: EventSelection | undefined, invalidate: () => void) {
  const inbox = selection?.kind === 'inbox'
  const subscription = useRef<ReturnType<typeof startEventSubscription> | undefined>(undefined)
  const [feed, setFeed] = useState<'waiting' | 'live' | 'timeout'>('waiting')
  const retries = useRef(0)
  const invalidateRef = useRef(invalidate)
  useEffect(() => {
    invalidateRef.current = invalidate
  }, [invalidate])

  const socket = useTicketedWebSocket({
    url: selection ? api.eventWebSocketUrl() : undefined,
    scope: selection?.kind === 'topic' ? selection.topic : undefined,
    onOpen: () => {
      if (!selection) return
      setFeed('waiting')
      const next = startEventSubscription(selection, () => {
        retries.current = 0
        setFeed('live')
      }, () => invalidateRef.current())
      subscription.current = next
      if (next.request) socket.send(next.request)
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

  const { closeCode, reconnect, status } = socket
  const interrupted = status === 'closed' || status === 'error' || (status === 'open' && feed === 'timeout')
  useEffect(() => {
    if (!inbox || !interrupted || closeCode === POLICY_VIOLATION || closeCode === NORMAL_CLOSURE) return

    const retryWhenOnline = () => {
      retries.current = 0
      reconnect()
    }
    window.addEventListener('online', retryWhenOnline)
    let timer: number | undefined
    if (window.navigator.onLine && retries.current < INBOX_MAX_RETRIES) {
      timer = window.setTimeout(() => {
        if (!window.navigator.onLine) return
        retries.current += 1
        reconnect()
      }, INBOX_RETRY_DELAY_MS)
    }
    return () => {
      window.removeEventListener('online', retryWhenOnline)
      window.clearTimeout(timer)
    }
  }, [inbox, interrupted, closeCode, reconnect])

  return {
    live: socket.status === 'open' && feed === 'live',
    error: socket.error ?? (
      socket.status === 'closed' ? '实时更新已断开。' :
      socket.status === 'open' && feed === 'timeout' ? '服务器未确认实时订阅。' : undefined
    ),
    reconnect: socket.reconnect,
  }
}
