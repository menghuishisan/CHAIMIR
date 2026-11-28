// usePagedResource 统一列表分页、URL 页码和筛选切页行为。

import { useCallback, useEffect, useState } from 'react'
import type { DependencyList } from 'react'
import { useSearchParams } from 'react-router'
import { PAGINATION_DEFAULT_SIZE, type PaginatedResponse } from '@chaimir/api-client'
import { readPage } from '../utils/urlQuery'
import { useAsyncResource, type AsyncResourceState } from './useAsyncResource'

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
  const [searchParams, setSearchParams] = useSearchParams()
  const [local, setLocal] = useState({ deps, page: 1 })
  if (!urlPageKey && !sameDependencyList(local.deps, deps)) {
    setLocal({ deps, page: 1 })
  }

  const setPage = useCallback(
    (next: number) => {
      const page = Number.isSafeInteger(next) && next > 0 ? next : 1
      if (!urlPageKey) {
        setLocal((current) => ({ ...current, page }))
        return
      }
      setSearchParams(
        (previous) => {
          const params = new URLSearchParams(previous)
          if (page === 1) params.delete(urlPageKey)
          else params.set(urlPageKey, String(page))
          return params
        },
        { replace: true }
      )
    },
    [setSearchParams, urlPageKey]
  )

  return [urlPageKey ? readPage(searchParams, urlPageKey) : local.page, setPage] as const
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

  // 删除记录或手改地址可能使页码越界,此时回到最后一页。
  useEffect(() => {
    if (resource.status !== 'success' || !resource.data || resource.data.total <= 0) return
    if (resource.data.list.length > 0) return
    const lastPage = Math.max(1, Math.ceil(resource.data.total / pageSize))
    if (page > lastPage) setPage(lastPage)
  }, [page, pageSize, resource.data, resource.status, setPage])

  return {
    ...resource,
    page,
    pageSize,
    total:
      resource.status === 'success' || resource.status === 'empty'
        ? resource.data?.total
        : undefined,
    setPage,
  }
}
