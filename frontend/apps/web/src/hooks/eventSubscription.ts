export type EventSelection = { kind: 'inbox' } | { kind: 'topic'; topic: string }
export type FeedStatus = 'waiting' | 'live' | 'timeout'

const CONFIRMATION_TIMEOUT_MS = 10_000
const INBOX_RETRY_DELAY_MS = 5_000
const INBOX_MAX_RETRIES = 3
const POLICY_VIOLATION = 1008
const NORMAL_CLOSURE = 1000

/** Owns confirmation and recovery for one mounted selection across socket attempts. */
export function createEventSubscription(
  selection: EventSelection,
  setStatus: (status: FeedStatus) => void,
  reconnect: () => void,
) {
  const requestedTopic = selection.kind === 'topic' ? selection.topic : undefined
  let accepting = false
  let confirmedTopic: string | undefined
  let retries = 0
  let cancelPending: (() => void) | undefined

  function stop() {
    accepting = false
    confirmedTopic = undefined
    cancelPending?.()
    cancelPending = undefined
  }

  function recover() {
    if (selection.kind !== 'inbox') return
    const online = () => retry(true)
    const timer = window.navigator.onLine && retries < INBOX_MAX_RETRIES
      ? setTimeout(() => retry(false), INBOX_RETRY_DELAY_MS) : undefined
    const cancel = () => {
      window.removeEventListener('online', online)
      clearTimeout(timer)
    }
    cancelPending = cancel
    window.addEventListener('online', online)

    function retry(fromOnline: boolean) {
      if (cancelPending !== cancel || !window.navigator.onLine) return
      stop()
      retries = fromOnline ? 0 : retries + 1
      reconnect()
    }
  }

  return {
    open() {
      stop()
      accepting = true
      setStatus('waiting')
      const timer = setTimeout(() => {
        stop()
        setStatus('timeout')
        recover()
      }, CONFIRMATION_TIMEOUT_MS)
      cancelPending = () => clearTimeout(timer)
      return requestedTopic ? JSON.stringify({ action: 'subscribe', topics: [requestedTopic] }) : undefined
    },
    end(closeCode?: number) {
      stop()
      if (closeCode !== POLICY_VIOLATION && closeCode !== NORMAL_CLOSURE) recover()
    },
    stop,
    receive(data: string, invalidate: () => void) {
      if (!accepting) return
      let frame: unknown
      try {
        frame = JSON.parse(data)
      } catch {
        return
      }
      if (!frame || typeof frame !== 'object' || Array.isArray(frame)) return

      if ('type' in frame) {
        if (confirmedTopic !== undefined) return
        if (
          requestedTopic && frame.type === 'subscribed' &&
          'topics' in frame && Array.isArray(frame.topics) && frame.topics.includes(requestedTopic)
        ) {
          confirmedTopic = requestedTopic
        } else if (
          selection.kind === 'inbox' && frame.type === 'ready' &&
          'inbox_topic' in frame && typeof frame.inbox_topic === 'string' && frame.inbox_topic
        ) {
          confirmedTopic = frame.inbox_topic
        } else {
          return
        }
        cancelPending?.()
        cancelPending = undefined
        retries = 0
        setStatus('live')
        invalidate()
      } else if (confirmedTopic && 'topic' in frame && frame.topic === confirmedTopic && 'payload' in frame) {
        if (selection.kind === 'inbox' && !isUnreadHint(frame.payload)) return
        invalidate()
      }
    },
  }
}

function isUnreadHint(payload: unknown): boolean {
  return !!payload && typeof payload === 'object' && 'type' in payload && payload.type === 'unread'
}
