import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'

/** Queue-owned so reopening the detail cannot start the same submission twice. */
export function useReviewSubmission(key: string | undefined) {
  const selection = useRef<object | null>(null)
  const pending = useRef(new Set<string>())
  const [workingKeys, setWorkingKeys] = useState<ReadonlySet<string>>(() => new Set())

  useLayoutEffect(() => {
    selection.current = {}
    return () => { selection.current = null }
  }, [key])

  async function run(validate: () => boolean, save: (isCurrent: () => boolean) => Promise<void>) {
    const origin = selection.current
    if (!key || !origin || pending.current.has(key) || !validate()) return
    pending.current.add(key)
    setWorkingKeys(new Set(pending.current))
    try {
      await save(() => selection.current === origin)
    } finally {
      pending.current.delete(key)
      setWorkingKeys(new Set(pending.current))
    }
  }

  return { working: key !== undefined && workingKeys.has(key), run }
}

export type ReviewSubmission = ReturnType<typeof useReviewSubmission>

export function handleReviewSubmitKey(event: KeyboardEvent<HTMLElement>, submit: () => Promise<void>) {
  if (
    event.defaultPrevented || event.nativeEvent.isComposing ||
    event.key !== 'Enter' || !(event.ctrlKey || event.metaKey) || event.altKey || event.shiftKey ||
    !event.currentTarget.contains(event.target as Node)
  ) return
  event.preventDefault()
  if (!event.repeat) void submit()
}
