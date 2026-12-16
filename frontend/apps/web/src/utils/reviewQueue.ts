/** nextPendingId 当前条之后的第一条待处理;后面没有就从头找;都没有(全部处理完)返回 undefined */
export function nextPendingId<T>(
  items: readonly T[],
  currentId: string | undefined,
  isPending: (item: T) => boolean,
  getId: (item: T) => string,
): string | undefined {
  const index = items.findIndex((item) => getId(item) === currentId)
  const after = items.slice(index + 1).find((item) => isPending(item))
  if (after) return getId(after)
  const before = items.slice(0, Math.max(index, 0)).find((item) => isPending(item))
  return before ? getId(before) : undefined
}
