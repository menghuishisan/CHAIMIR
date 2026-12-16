import { Suspense } from 'react'
import {
  createBrowserRouter,
  createRoutesFromElements,
  Navigate,
  Outlet,
  Route,
} from 'react-router'
import { RouterProvider } from 'react-router/dom'
import { LoaderCircle } from 'lucide-react'
import { Toaster, TooltipProvider } from '@chaimir/ui'
import AuthLayout from '../layouts/auth/AuthLayout'
import { AppStatusScreen } from '../components/AppStatusScreen'
import { RootRouteError, RouteErrorBoundary } from '../components/RouteErrorBoundary'
import { NotFoundPage } from '../components/StatusPages'
import { authRoutes } from '../routes/authRoutes'
import { immersiveRoutes } from '../routes/immersiveRoutes'
import { roleRoutes } from '../routes/roleRoutes'
import { AppConfigContext, type AppConfig } from './config'
import { createSearchNavigation, SearchNavigationContext } from './searchNavigation'
import { AUTH_PATHS, AUTH_ROOT } from '../utils/roleRouting'

// 根边界处理壳层失败，日常壳自己的边界保留导航。
function RootFrame() {
  return (
    <>
      <TooltipProvider>
        <RouteErrorBoundary>
          <Suspense fallback={<AppStatusScreen icon={LoaderCircle} spinning title="正在打开" />}>
            <Outlet />
          </Suspense>
        </RouteErrorBoundary>
      </TooltipProvider>
      <Toaster />
    </>
  )
}

export function createApp(config: AppConfig) {
  // 配置在入口处加载完毕。数据路由支持用 useBlocker 拦截离开未保存页面。
  const router = createBrowserRouter(
    createRoutesFromElements(
      <Route element={<RootFrame />} errorElement={<RootRouteError />}>
        {/* 站点根进登录页;已登录者由登录页按服务端角色直达首个功能页(FE-5) */}
        <Route path="/" element={<Navigate to={AUTH_PATHS.schoolLogin} replace />} />

        <Route path={AUTH_ROOT} element={<AuthLayout />}>
          {authRoutes(config.platformLayerEnabled)}
        </Route>

        {roleRoutes(config.platformLayerEnabled)}

        {immersiveRoutes()}

        <Route path="*" element={<NotFoundPage />} />
      </Route>
    )
  )

  const writeSearch = createSearchNavigation(router)

  return function App() {
    return (
      <AppConfigContext.Provider value={config}>
        <SearchNavigationContext.Provider value={writeSearch}>
          <RouterProvider router={router} />
        </SearchNavigationContext.Provider>
      </AppConfigContext.Provider>
    )
  }
}
