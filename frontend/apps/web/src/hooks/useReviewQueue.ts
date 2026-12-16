import { useCallback } from 'react'
import { nextPendingId } from '../utils/reviewQueue'

export interface ReviewQueueOptions<T> {
  items: readonly T[]
  currentId: string | undefined
  onSelect: (id: string | undefined) => void
  getId: (item: T) => string
  /** 哪些条目还待处理(提交后跳到下一条待处理) */
  isPending: (item: T) => boolean
}

export function useReviewQueue<T>({ items, currentId, onSelect, getId, isPending }: ReviewQueueOptions<T>) {
  /** 提交后选择下一条待处理项；没有候选时清空选择并返回 false。 */
  const advance = useCallback((): boolean => {
    const next = nextPendingId(items, currentId, isPending, getId)
    onSelect(next)
    return next !== undefined
  }, [currentId, getId, isPending, items, onSelect])

  return { advance }
}
