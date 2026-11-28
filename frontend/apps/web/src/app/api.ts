import { createApi } from '@chaimir/api-client'
import { expireLoginSession, getStoredAccessToken, persistRefreshedTokens, rememberCurrentEntryPath } from '../utils/authSession'
import { loginPathForPath } from '../utils/roleRouting'

// 报障编号由服务端在响应中签发，应用不会自行生成。
export const api = createApi({
  getToken: getStoredAccessToken,
  hasRefreshSession: () => true,
  onTokensRefreshed: persistRefreshedTokens,
  onUnauthorized: () => {
    expireLoginSession()
    // 认证页自行提示会话失效，保留当前表单。
    if (window.location.pathname.startsWith('/auth/')) return
    rememberCurrentEntryPath()
    window.location.assign(loginPathForPath(window.location.pathname))
  },
})
