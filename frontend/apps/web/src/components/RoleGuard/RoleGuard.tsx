// RoleGuard 在路由边界校验服务端会话与角色:
// 未登录 → 登录页(携带回跳路径);角色不匹配 → 403(保留 URL,不再误踢登录页,根治审查 S6);
// 校验通过 → 经 SessionContext 下发账号供壳层与页面复用。

import { useCallback, useEffect, useLayoutEffect, useRef } from 'react'
import { Outlet, redirect, useLoaderData, useRevalidator } from 'react-router'
import { ShieldAlert } from 'lucide-react'
import { ApiError, type UserRole } from '@chaimir/api-client'
import { Button } from '@chaimir/ui'
import { api } from '../../app/api'
import {
  clearLoginTokensLocally,
  isPasswordChangeRequired,
  rememberCurrentEntryPath,
  subscribeToAuthSessionChanges,
} from '../../utils/authSession'
import { loginPathForPath } from '../../utils/roleRouting'
import { AppStatusScreen } from '../AppStatusScreen'
import { ForbiddenPage } from '../StatusPages'
import { SessionContext } from './session'
import { errorDiagnostics, RESOURCE_LOAD_FAILED_MESSAGE } from '../../utils/userFacingError'

interface RoleGuardProps {
  role: UserRole
}

export async function loadRoleSession() {
  if (isPasswordChangeRequired()) throw redirect('/auth/change-pwd')
  try {
    return { me: await api.identity.getMe(), error: null }
  } catch (cause) {
    if (!(cause instanceof ApiError)) console.error('路由访问校验失败', errorDiagnostics(cause))
    return { me: null, error: cause instanceof ApiError ? cause : new ApiError(RESOURCE_LOAD_FAILED_MESSAGE) }
  }
}

export function RoleGuard({ role }: RoleGuardProps) {
  const resource = useLoaderData<typeof loadRoleSession>()
  const { revalidate, state } = useRevalidator()
  const restoredFocusPath = useRef<string | null>(null)
  const retryButtonRef = useCallback((button: HTMLButtonElement | null) => {
    if (!button) return
    const pathname = button.ownerDocument.location.pathname
    return () => {
      if (button.ownerDocument.activeElement === button) restoredFocusPath.current = pathname
    }
  }, [])
  const authorized = resource.me?.account.roles.includes(role) ?? false
  useLayoutEffect(() => {
    const pathname = restoredFocusPath.current
    restoredFocusPath.current = null
    if (authorized && pathname === window.location.pathname && document.activeElement === document.body) {
      document.querySelector<HTMLElement>('main[tabindex="-1"], [role="region"][tabindex="-1"]')
        ?.focus({ preventScroll: true })
    }
  }, [authorized])
  useEffect(
    () =>
      subscribeToAuthSessionChanges(() => {
        clearLoginTokensLocally()
        rememberCurrentEntryPath()
        window.location.replace(loginPathForPath(window.location.pathname))
      }),
    []
  )

  if (!resource.me) {
    // 会话失效不在此处判定:后端签发登录失效码时,API 客户端的会话处置
    // 已清令牌并按所在角色区跳登录(app/api.ts),全站单一出口。
    // 加载器已保留用户向错误，不能把学校停用等拒绝原因覆盖为网络故障。
    // 报障编号独立交给共享状态屏,不重复拼接,失败期间不挂载受保护内容。
    return (
      <AppStatusScreen
        icon={ShieldAlert}
        tone="danger"
        title="暂时无法校验访问权限"
        description={resource.error?.message ?? '请检查网络后重试;若持续失败,请联系本校管理员。'}
        traceId={resource.error?.traceId}
        actions={
          <Button
            ref={retryButtonRef}
            variant="on-dark"
            loading={state === 'loading'}
            onClick={revalidate}
          >
            {state === 'loading' ? '正在校验' : '重新校验'}
          </Button>
        }
      />
    )
  }

  const roles = resource.me.account.roles
  if (!authorized) {
    // 已登录但角色不符:保留当前 URL 展示 403,提供回到本人首页的出口
    return <ForbiddenPage roles={roles} />
  }

  return (
    <SessionContext.Provider value={{ me: resource.me, reload: revalidate }}>
      <Outlet />
    </SessionContext.Provider>
  )
}
