import { AUTH_PATHS } from '../utils/roleRouting'
import { lazy } from 'react'
import { Route } from 'react-router'
import { ImmersiveLayout } from '../layouts/immersive/ImmersiveLayout'

const PublicReplayPage = lazy(() => import('../features/sim/pages/public/shared-replay'))

/** 公开分享与角色区并列，匿名访问不用加载任何角色区。 */
export function immersiveRoutes() {
  return (
    <Route
      path="/sim/shared/:shareCode"
      element={<ImmersiveLayout title="公开回放" exitTo={AUTH_PATHS.schoolLogin} exitLabel="返回登录"><PublicReplayPage /></ImmersiveLayout>}
    />
  )
}
