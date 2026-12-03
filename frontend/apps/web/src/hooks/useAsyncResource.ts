import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { DependencyList } from 'react'
import { ApiError } from '@chaimir/api-client'
import { errorDiagnostics, RESOURCE_LOAD_FAILED_MESSAGE } from '../utils/userFacingError'
import { startResourceReads } from './resourceReads'

type ResourceStatus = 'loading' | 'success' | 'empty' | 'error'

export interface AsyncResourceState<T> {
  status: ResourceStatus
  data: T | null
  error: ApiError | null
  reload: () => void
  /** 后台重读原地更新已显示结果；失败时保留旧数据和展示状态。 */
  refreshInBackground: () => void
  /** 仅在显式reload时递增,供同范围统计随列表刷新,不随翻页或筛选变化。 */
  refreshVersion: number
}

function isDefaultEmpty<T>(value: T): boolean {
  if (Array.isArray(value)) {
    return value.length === 0
  }
  if (value && typeof value === 'object' && 'items' in value) {
    const items = (value as { items?: unknown }).items
    return Array.isArray(items) && items.length === 0
  }
  if (value && typeof value === 'object' && 'list' in value) {
    const list = (value as { list?: unknown }).list
    return Array.isArray(list) && list.length === 0
  }
  return false
}

/** reload 或 refreshKey 变化时重读同一范围；只有 deps 变化才丢弃旧范围的数据。 */
export function useAsyncResource<T>(
  loader: () => Promise<T>,
  deps: DependencyList,
  isEmpty: (value: T) => boolean = isDefaultEmpty,
  refreshKey?: unknown
): AsyncResourceState<T> {
  const [version, setVersion] = useState(0)
  // 范围由调用方声明；显式刷新不改变数据归属。
  // oxlint-disable-next-line react/exhaustive-deps
  const scopeKey = useMemo(() => ({}), deps)
  const requestKey = useMemo(() => ({ scopeKey, version, refreshKey }), [scopeKey, version, refreshKey])
  const [state, setState] = useState<{
    scopeKey: object
    requestKey: object
    status: ResourceStatus
    data: T | null
    error: ApiError | null
  }>({ scopeKey, requestKey, status: 'loading', data: null, error: null })
  const backgroundRequest = useRef<{ key: object; run: () => void } | null>(null)

  const reload = useCallback(() => {
    setVersion((current) => current + 1)
  }, [])
  const refreshInBackground = useCallback(() => {
    const request = backgroundRequest.current
    if (request?.key === requestKey) request.run()
  }, [requestKey])

  /* oxlint-disable react/exhaustive-deps -- Request identity includes the caller's dependencies and refresh counters. */
  useEffect(() => {
    const reads = startResourceReads(
      loader,
      (data) => setState({ scopeKey, requestKey, status: isEmpty(data) ? 'empty' : 'success', data, error: null }),
      (cause, mode) => {
        if (mode === 'background') {
          console.warn('后台资源重读失败', errorDiagnostics(cause))
          return
        }
        if (!(cause instanceof ApiError)) console.error('资源读取失败', errorDiagnostics(cause))
        const error = cause instanceof ApiError ? cause : new ApiError(RESOURCE_LOAD_FAILED_MESSAGE)
        setState({ scopeKey, requestKey, status: 'error', data: null, error })
      }
    )
    backgroundRequest.current = { key: requestKey, run: reads.refresh }

    return () => {
      reads.dispose()
      backgroundRequest.current = null
    }
  }, [requestKey, scopeKey])
  /* oxlint-enable react/exhaustive-deps */

  const current = state.requestKey === requestKey
  return {
    status: current ? state.status : 'loading',
    data: state.scopeKey === scopeKey ? state.data : null,
    error: current ? state.error : null,
    reload,
    refreshInBackground,
    refreshVersion: version,
  }
}
