/** 通知与登录回跳只接受再次交给浏览器解析仍留在本站的绝对路径。 */
export function safeInternalNavigation(value: unknown): string | undefined {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//') || /[\\\p{Cc}]/u.test(value)) {
    return undefined
  }

  const parsed = parseURL(value, window.location.origin)
  if (!parsed || parsed.origin !== window.location.origin || parsed.pathname.startsWith('//')) return undefined
  return `${parsed.pathname}${parsed.search}${parsed.hash}`
}

/** 外部 HTTP(S) 地址的凭据由各功能单独承载。 */
export function parseHttpUrl(value: unknown): URL | undefined {
  if (typeof value !== 'string' || /\p{Cc}/u.test(value)) return undefined
  const parsed = parseURL(value)
  if (!parsed || (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') || parsed.username || parsed.password) {
    return undefined
  }
  return parsed
}

export function parseHttpsUrl(value: unknown): URL | undefined {
  const parsed = parseHttpUrl(value)
  return parsed?.protocol === 'https:' ? parsed : undefined
}

function parseURL(value: string, base?: string): URL | undefined {
  try {
    return new URL(value, base)
  } catch {
    return undefined
  }
}
