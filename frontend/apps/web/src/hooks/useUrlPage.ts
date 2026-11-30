import { useCallback, useEffect } from 'react'
import { useSearchParams } from 'react-router'
import type { PaginatedResponse } from '@chaimir/api-client'
import { readPage, writePage } from '../utils/urlQuery'

/** An absent key leaves the address untouched for lists with local page state. */
export function useUrlPage(key?: string): readonly [number, (page: number) => void] {
  const [params, setParams] = useSearchParams()
  const setPage = useCallback((page: number) => {
    if (key) setParams((previous) => writePage(previous, key, page), { replace: true })
  }, [key, setParams])
  return [key ? readPage(params, key) : 1, setPage]
}

/** Only a confirmed result can correct its requested page. */
export function useConfirmedPage(
  requestedPage: number,
  setPage: (page: number) => void,
  result: Pick<PaginatedResponse<unknown>, 'page' | 'size' | 'total'> | null,
): number {
  const page = result === null
    ? requestedPage
    : Math.min(requestedPage, result.page, Math.max(1, Math.ceil(result.total / result.size)))

  useEffect(() => {
    if (page !== requestedPage) setPage(page)
  }, [page, requestedPage, setPage])
  return page
}

/** Pass null until the entire current list is confirmed; only then may it correct the URL. */
export function useClientPagination<T>(items: readonly T[] | null, pageSize: number) {
  const [requestedPage, setPage] = useUrlPage('page')
  const total = items?.length
  const page = useConfirmedPage(requestedPage, setPage, total === undefined
    ? null
    : { page: requestedPage, size: pageSize, total })

  return { page, setPage, total, pageItems: items?.slice((page - 1) * pageSize, page * pageSize) ?? [] }
}
