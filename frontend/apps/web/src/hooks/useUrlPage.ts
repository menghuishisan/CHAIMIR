import { useCallback, useEffect } from 'react'
import { useSearchParams } from 'react-router'
import { readPage, writePage } from '../utils/urlQuery'

/** An absent key leaves the address untouched for lists with local page state. */
export function useUrlPage(key?: string): readonly [number, (page: number) => void] {
  const [params, setParams] = useSearchParams()
  const setPage = useCallback((page: number) => {
    if (key) setParams((previous) => writePage(previous, key, page), { replace: true })
  }, [key, setParams])
  return [key ? readPage(params, key) : 1, setPage]
}

/** Pass null until the entire current list is confirmed; only then may it correct the URL. */
export function useClientPagination<T>(items: readonly T[] | null, pageSize: number) {
  const [requestedPage, setPage] = useUrlPage('page')
  const total = items?.length
  const page = total === undefined
    ? requestedPage
    : Math.min(requestedPage, Math.max(1, Math.ceil(total / pageSize)))

  useEffect(() => {
    if (page !== requestedPage) setPage(page)
  }, [page, requestedPage, setPage])

  return { page, setPage, total, pageItems: items?.slice((page - 1) * pageSize, page * pageSize) ?? [] }
}
