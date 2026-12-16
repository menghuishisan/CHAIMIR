import { useEffect, type ReactNode } from 'react'
import { useLocation, useRouteError } from 'react-router'
import type { AppStatusPlacement } from '../AppStatusScreen'
import { errorDiagnostics, traceIdOf } from '../../utils/userFacingError'
import { RenderErrorBoundary, RenderFailureScreen } from './render'

// 替换路由库会显示错误原文的默认错误页。
export function RootRouteError() {
  const error = useRouteError()
  useEffect(() => {
    console.error('页面渲染失败', { error: errorDiagnostics(error), boundary: 'root-route' })
  }, [error])
  return <RenderFailureScreen traceId={traceIdOf(error)} />
}

export function RouteErrorBoundary({ placement, recoveryAction, children }: { placement?: AppStatusPlacement; recoveryAction?: ReactNode; children: ReactNode }) {
  const { pathname } = useLocation()
  return (
    <RenderErrorBoundary routeKey={pathname} placement={placement} recoveryAction={recoveryAction}>
      {children}
    </RenderErrorBoundary>
  )
}
