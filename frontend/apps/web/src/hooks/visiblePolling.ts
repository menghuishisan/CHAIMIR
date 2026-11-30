/** Visibility and one in-flight tick belong to one mounted polling lifetime. */
export function startVisiblePolling(tick: () => void | Promise<void>) {
  let disposed = false
  let delay: number | undefined
  let running = false
  let refreshAfterPending = false
  let timer: number | undefined
  const visible = () => document.visibilityState === 'visible'
  const stopTimer = () => {
    if (timer !== undefined) window.clearTimeout(timer)
    timer = undefined
  }
  const schedule = () => {
    if (delay !== undefined && visible() && timer === undefined && !running) {
      timer = window.setTimeout(() => void poll(), delay)
    }
  }
  const poll = async () => {
    stopTimer()
    if (delay === undefined || !visible()) return
    if (running) {
      refreshAfterPending = true
      return
    }
    running = true
    try {
      await tick()
    } catch (error) {
      console.error('Visible polling callback failed', error)
    } finally {
      running = false
      const refresh = refreshAfterPending
      refreshAfterPending = false
      if (refresh && delay !== undefined && visible()) {
        void poll()
      } else {
        schedule()
      }
    }
  }
  const handleVisibilityChange = () => {
    if (visible()) void poll()
    else stopTimer()
  }
  document.addEventListener('visibilitychange', handleVisibilityChange)
  return {
    setDelay(next: number | undefined) {
      if (disposed || delay === next) return
      delay = next
      stopTimer()
      if (delay === undefined) refreshAfterPending = false
      schedule()
    },
    dispose() {
      disposed = true
      delay = undefined
      stopTimer()
      document.removeEventListener('visibilitychange', handleVisibilityChange)
    },
  }
}
