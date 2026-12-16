type ReadMode = 'foreground' | 'background'

/** One request lifetime: serial reads with cancellation by result ownership. */
export function startResourceReads<T>(
  read: () => Promise<T>,
  accept: (data: T) => void,
  fail: (cause: unknown, mode: ReadMode) => void
) {
  let active = true
  let pending: Promise<void> | undefined
  let refreshRequested = false

  async function load(mode: ReadMode) {
    try {
      const data = await read()
      if (active) accept(data)
    } catch (cause) {
      if (active) fail(cause, mode)
    }
  }

  async function drain(mode: ReadMode) {
    try {
      do {
        refreshRequested = false
        await load(mode)
        mode = 'background'
      } while (active && refreshRequested)
    } finally {
      pending = undefined
    }
  }

  pending = drain('foreground')
  return {
    refresh() {
      if (!active) return
      if (pending) {
        refreshRequested = true
      } else {
        pending = drain('background')
      }
      return pending
    },
    dispose() {
      active = false
    },
  }
}
