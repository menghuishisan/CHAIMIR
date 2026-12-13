import { useCallback, type KeyboardEvent } from 'react'
import { nextPendingId, stepQueue } from '../utils/reviewQueue'

export interface ReviewQueueOptions<T> {
  items: readonly T[]
  currentId: string | undefined
  onSelect: (id: string | undefined) => void
  getId: (item: T) => string
  /** 哪些条目还待处理(提交后跳到下一条待处理) */
  isPending: (item: T) => boolean
}

/** useReviewQueue 返回队列列表的键盘处理、详情的提交快捷键处理,以及「跳到下一条待处理」 */
export function useReviewQueue<T>({ items, currentId, onSelect, getId, isPending }: ReviewQueueOptions<T>) {
  const onListKeyDown = useCallback(
    (event: KeyboardEvent<HTMLElement>) => {
      if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return
      event.preventDefault()
      const next = stepQueue(items, currentId, event.key === 'ArrowDown' ? 1 : -1, getId)
      if (next) onSelect(next)
    },
    [currentId, getId, items, onSelect],
  )

  /** 提交后选择下一条待处理项；没有候选时清空选择并返回 false。 */
  const advance = useCallback((): boolean => {
    const next = nextPendingId(items, currentId, isPending, getId)
    onSelect(next)
    return next !== undefined
  }, [currentId, getId, isPending, items, onSelect])

  /** 详情区按 Ctrl/⌘ + 回车时提交。 */
  const submitShortcut = useCallback(
    (submit: () => void) => (event: KeyboardEvent<HTMLElement>) => {
      if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) {
        event.preventDefault()
        submit()
      }
    },
    [],
  )

  return { onListKeyDown, advance, submitShortcut }
}
