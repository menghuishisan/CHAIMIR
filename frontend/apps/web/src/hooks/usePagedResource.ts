// usePagedResource 统一列表分页、URL 页码和筛选切页行为。

import { useCallback, useState } from 'react'
import type { DependencyList } from 'react'
import { PAGINATION_DEFAULT_SIZE, type PaginatedResponse } from '@chaimir/api-client'
import { useAsyncResource, type AsyncResourceState } from './useAsyncResource'
import { useConfirmedPage, useUrlPage } from './useUrlPage'

export interface PagedResourceState<
  T,
  R extends PaginatedResponse<T> = PaginatedResponse<T>,
> extends AsyncResourceState<R> {
  page: number
  pageSize: number
  /** 当前请求成功返回的总记录数;读取中或失败时未知,不能按零展示。 */
  total: number | undefined
  setPage: (page: number) => void
}

export interface PagedResourceOptions {
  /** 每页条数,默认与后端一致(20) */
  pageSize?: number
  /** 把页码写进地址的参数名(通常是 page);不传时页码只在组件内 */
  urlPageKey?: string
  /** 变化时重读当前页，不改变列表范围或页码。 */
  refreshKey?: unknown
}

function sameDependencyList(previous: DependencyList, next: DependencyList): boolean {
  return (
    previous.length === next.length &&
    previous.every((value, index) => Object.is(value, next[index]))
  )
}

function usePageNumber(
  urlPageKey: string | undefined,
  deps: DependencyList
): readonly [number, (page: number) => void] {
  const [urlPage, setUrlPage] = useUrlPage(urlPageKey)
  const [local, setLocal] = useState({ deps, page: 1 })
  if (!urlPageKey && !sameDependencyList(local.deps, deps)) {
    setLocal({ deps, page: 1 })
  }

  const setPage = useCallback(
    (next: number) => {
      if (urlPageKey) {
        setUrlPage(next)
        return
      }
      const page = Number.isSafeInteger(next) && next > 0 ? next : 1
      setLocal((current) => ({ ...current, page }))
    },
    [setUrlPage, urlPageKey]
  )

  return [urlPageKey ? urlPage : local.page, setPage] as const
}

/** 列表页持久化页码到 URL。浮层可使用随筛选重置的本地页码。 */
export function usePagedResource<T, R extends PaginatedResponse<T> = PaginatedResponse<T>>(
  loader: (params: { page: number; size: number }) => Promise<R>,
  deps: DependencyList,
  options: PagedResourceOptions = {}
): PagedResourceState<T, R> {
  const pageSize = options.pageSize ?? PAGINATION_DEFAULT_SIZE
  const [page, setPage] = usePageNumber(options.urlPageKey, deps)

  const resource = useAsyncResource(
    () => loader({ page, size: pageSize }),
    [page, pageSize, ...deps],
    (value) => value.total === 0,
    options.refreshKey
  )

  const confirmed = resource.status === 'success' || resource.status === 'empty' ? resource.data : null
  useConfirmedPage(page, setPage, confirmed)

  return {
    ...resource,
    page,
    pageSize: confirmed?.size ?? pageSize,
    total: confirmed?.total,
    setPage,
  }
}
