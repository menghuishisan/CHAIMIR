import { createApi } from '@chaimir/api-client'
import { expireLoginSession, getStoredAccessToken, setStoredAccessToken, rememberCurrentEntryPath } from '../utils/authSession'
import { loginPathForPath } from '../utils/roleRouting'
import { routeSectionFor } from '../utils/routeMatch'

// 报障编号由服务端在响应中签发，应用不会自行生成。
export const api = createApi({
  getAccessToken: getStoredAccessToken,
  setAccessToken: setStoredAccessToken,
  expire: () => {
    expireLoginSession()
    // 认证页自行提示会话失效，保留当前表单。
    if (routeSectionFor([{ path: '/auth' }], window.location.pathname)) return
    rememberCurrentEntryPath()
    window.location.assign(loginPathForPath(window.location.pathname))
  },
})
