export type EventSelection = { kind: 'inbox' } | { kind: 'topic'; topic: string }

/** Confirm the selected M10 feed and treat its frames as HTTP invalidations. */
export function startEventSubscription(
  selection: EventSelection,
  onConfirmed: () => void,
  invalidate: () => void
) {
  let confirmedTopic: string | undefined
  const requestedTopic = selection.kind === 'topic' ? selection.topic : undefined
  return {
    request: requestedTopic ? JSON.stringify({ action: 'subscribe', topics: [requestedTopic] }) : undefined,
    receive(data: string) {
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
        onConfirmed()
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
