import { AUTH_PATHS } from '../../utils/roleRouting'

export interface AuthRouteHandle {
  authAudience: 'platform' | 'applicant'
}

export function authFooterContent(handle: unknown, platformEnabled: boolean) {
  const audience = (handle as Partial<AuthRouteHandle> | undefined)?.authAudience
  const link = !platformEnabled ? null : audience === 'platform'
    ? { to: AUTH_PATHS.schoolLogin, label: '学校账号登录' }
    : { to: AUTH_PATHS.platformLogin, label: '平台管理员登录' }
  return { showSchoolHelp: audience !== 'platform' && audience !== 'applicant', link }
}
