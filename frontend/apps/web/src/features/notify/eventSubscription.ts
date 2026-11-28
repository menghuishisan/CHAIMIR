/** Connect a single M10 topic to an HTTP invalidation callback. */
export function startEventSubscription(
  topic: string,
  onConfirmed: () => void,
  invalidate: () => void
) {
  let confirmed = false
  return {
    request: JSON.stringify({ action: 'subscribe', topics: [topic] }),
    receive(data: string) {
      let frame: unknown
      try {
        frame = JSON.parse(data)
      } catch {
        return
      }
      if (!frame || typeof frame !== 'object' || Array.isArray(frame)) return

      if ('type' in frame) {
        if (
          !confirmed && frame.type === 'subscribed' &&
          'topics' in frame && Array.isArray(frame.topics) && frame.topics.includes(topic)
        ) {
          confirmed = true
          onConfirmed()
          invalidate()
        }
      } else if (confirmed && 'topic' in frame && frame.topic === topic && 'payload' in frame) {
        invalidate()
      }
    },
  }
}
