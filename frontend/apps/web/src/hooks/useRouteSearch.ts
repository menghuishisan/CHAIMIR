import { useCallback, useContext, useLayoutEffect, useMemo, useRef } from 'react'
import { useLocation, type Location } from 'react-router'
import { SearchNavigationContext, type SearchEdit } from '../app/searchNavigation'

/** 编辑作用于当前挂载页面；异步调用在离开后失效。 */
export function useRouteSearch() {
  const write = useContext(SearchNavigationContext)
  if (!write) throw new Error('未装配路由查询入口')
  const location = useLocation()
  const { pathname, search } = location
  const committed = useRef<Location | null>(null)
  useLayoutEffect(() => {
    committed.current = location
    return () => { committed.current = null }
  }, [location])

  const params: Pick<URLSearchParams, 'get' | 'toString'> = useMemo(() => new URLSearchParams(search), [search])
  const update = useCallback((edit: SearchEdit) => {
    const current = committed.current
    if (current?.pathname === pathname) write(current, edit)
  }, [pathname, write])
  return [params, update] as const
}
