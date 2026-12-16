import { useCallback, useMemo, useState } from 'react'
import type { DependencyList } from 'react'
import { PAGINATION_DEFAULT_SIZE, type PaginatedResponse } from '@chaimir/api-client'
import { useAsyncResource, type AsyncResourceState } from './useAsyncResource'
import { useConfirmedPage, useUrlPage } from './useUrlPage'

interface PaginationState {
  page: number
  pageSize: number
  total: number | undefined
  onPageChange: (page: number) => void
}

export interface PagedResourceState<
  T,
  R extends PaginatedResponse<T> = PaginatedResponse<T>,
> extends AsyncResourceState<R> {
  pagination: PaginationState
}

interface PagedResourceOptions {
  pageSize?: number
  /** Omit for local pagination that resets when the list scope changes. */
  urlPageKey?: string
  /** Re-read the current page without changing scope. */
  refreshKey?: unknown
}

export function usePagedResource<T, R extends PaginatedResponse<T> = PaginatedResponse<T>>(
  loader: (params: { page: number; size: number }) => Promise<R>,
  deps: DependencyList,
  { pageSize = PAGINATION_DEFAULT_SIZE, urlPageKey, refreshKey }: PagedResourceOptions = {},
): PagedResourceState<T, R> {
  const [urlPage, setUrlPage] = useUrlPage(urlPageKey)
  // A different page changes the rows, not the scope of the confirmed bounds.
  // oxlint-disable-next-line react/exhaustive-deps
  const scope = useMemo(() => ({}), [urlPageKey, pageSize, ...deps])
  const [stored, setStored] = useState<{
    scope: object
    localPage: number
    total: number | undefined
    size: number
  }>({ scope, localPage: 1, total: undefined, size: pageSize })
  const current = stored.scope === scope
    ? stored
    : { scope, localPage: 1, total: undefined, size: pageSize }

  const requestedPage = urlPageKey ? urlPage : current.localPage
  const setPage = useCallback((page: number) => {
    if (urlPageKey) setUrlPage(page)
    else setStored((state) => ({ ...state, localPage: page }))
  }, [urlPageKey, setUrlPage])

  const resource = useAsyncResource(
    () => loader({ page: requestedPage, size: pageSize }),
    [scope, requestedPage],
    (value) => value.total === 0,
    refreshKey,
  )

  const confirmed = resource.status === 'success' || resource.status === 'empty' ? resource.data : null
  const total = confirmed?.total ?? current.total
  const size = confirmed?.size ?? current.size
  if (current !== stored || total !== current.total || size !== current.size) {
    setStored({ ...current, total, size })
  }

  const page = useConfirmedPage(requestedPage, setPage, confirmed)
  const correcting = page !== requestedPage && confirmed?.page !== page && total !== 0
  return {
    ...resource,
    status: correcting ? 'loading' : resource.status,
    data: correcting ? null : resource.data,
    pagination: { page, pageSize: size, total, onPageChange: setPage },
  }
}
