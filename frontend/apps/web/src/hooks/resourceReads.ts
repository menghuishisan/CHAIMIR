type ReadMode = 'foreground' | 'background'

/** One request lifetime: serial reads with cancellation by result ownership. */
export function startResourceReads<T>(
  read: () => Promise<T>,
  accept: (data: T) => void,
  fail: (cause: unknown, mode: ReadMode) => void
) {
  let active = true
  let pending: ReadMode | null = null
  let refreshAfterForeground = false

  async function load(mode: ReadMode) {
    pending = mode
    try {
      const data = await read()
      if (active) accept(data)
    } catch (cause) {
      if (active) fail(cause, mode)
    } finally {
      pending = null
      if (active && refreshAfterForeground) {
        refreshAfterForeground = false
        void load('background')
      }
    }
  }

  void load('foreground')
  return {
    refresh() {
      if (!active) return
      if (pending === 'foreground') refreshAfterForeground = true
      else if (pending === null) void load('background')
    },
    dispose() {
      active = false
    },
  }
}
