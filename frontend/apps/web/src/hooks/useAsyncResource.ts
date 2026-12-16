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
  retrying: boolean
  reload: () => void
  /** 后台重读原地更新已显示结果；失败时保留旧数据和展示状态。 */
  refreshInBackground: () => Promise<void> | undefined
  /** 仅在显式reload时递增,供同范围统计随列表刷新,不随翻页或筛选变化。 */
  refreshVersion: number
}

/** reload 或 refreshKey 变化时重读同一范围；只有 deps 变化才丢弃旧范围的数据。 */
export function useAsyncResource<T>(
  loader: () => Promise<T>,
  deps: DependencyList,
  isEmpty: (value: T) => boolean = (value) => Array.isArray(value) && value.length === 0,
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
  const backgroundRequest = useRef<{ key: object; run: AsyncResourceState<T>['refreshInBackground'] } | null>(null)

  const reload = useCallback(() => {
    setVersion((current) => current + 1)
  }, [])
  const refreshInBackground = useCallback(() => {
    const request = backgroundRequest.current
    if (request?.key === requestKey) return request.run()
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
  const sameScope = state.scopeKey === scopeKey
  const retrying = sameScope && !current && state.status === 'error'
  return {
    status: current || retrying ? state.status : 'loading',
    data: sameScope ? state.data : null,
    error: current || retrying ? state.error : null,
    retrying,
    reload,
    refreshInBackground,
    refreshVersion: version,
  }
}
