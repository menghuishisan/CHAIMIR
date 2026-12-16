// ForbiddenPage(403):已登录但角色与当前区域不符时展示。
// 保留原 URL(便于返回/报障),提供回到本人首页与退出登录两条出路;
// 绝不把角色不匹配误判为未登录(审查 S6 的根治点)。

import { AUTH_PATHS } from '../../utils/roleRouting'
import { useNavigate } from 'react-router'
import { ShieldX } from 'lucide-react'
import type { UserRole } from '@chaimir/api-client'
import { Button } from '@chaimir/ui'
import { AppStatusScreen } from '../AppStatusScreen'
import { clearLoginTokens } from '../../utils/authSession'
import { roleRouteForRoles } from '../../utils/roleRouting'

interface ForbiddenPageProps {
  /** 当前账号的角色(用于计算「回到我的首页」落点) */
  roles: UserRole[]
}

/**
 * ForbiddenPage 说明无权原因并引导用户回到自己的功能区。
 */
export function ForbiddenPage({ roles }: ForbiddenPageProps) {
  const navigate = useNavigate()
  const homePath = roleRouteForRoles(roles)?.homePath

  return (
    <AppStatusScreen
      icon={ShieldX}
      tone="danger"
      title="你的账号没有打开这个页面的权限"
      description="这个页面属于其他身份。可以回到自己的首页,或换一个有权限的账号登录。"
      actions={
        <>
          {homePath ? (
            <Button variant="primary" onClick={() => navigate(homePath, { replace: true })}>
              回到我的首页
            </Button>
          ) : null}
          <Button
            variant="on-dark"
            onClick={() => {
              clearLoginTokens()
              navigate(AUTH_PATHS.schoolLogin, { replace: true })
            }}
          >
            换个账号登录
          </Button>
        </>
      }
    />
  )
}
