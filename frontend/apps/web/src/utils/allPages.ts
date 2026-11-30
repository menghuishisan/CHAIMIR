import { PAGINATION_MAX_SIZE, type PaginatedResponse } from '@chaimir/api-client'

/** 只用于确需一次取齐的有界集合；大集合使用服务端分页或搜索。 */
export async function collectAllPages<T>(
  loader: (params: { page: number; size: number }) => Promise<PaginatedResponse<T>>,
): Promise<T[]> {
  const all: T[] = []
  let size = PAGINATION_MAX_SIZE
  for (let page = 1; ; page += 1) {
    const result = await loader({ page, size })
    if (result.page !== page || !Number.isInteger(result.size) || result.size <= 0 ||
        (page === 1 ? result.size > size : result.size !== size)) {
      throw new Error('接口返回的分页范围与请求不一致')
    }
    // 后续请求必须使用首页确认的大小，否则页码会指向不同的偏移量。
    size = result.size
    all.push(...result.list)
    if (result.list.length < size || all.length >= result.total) return all
  }
}
