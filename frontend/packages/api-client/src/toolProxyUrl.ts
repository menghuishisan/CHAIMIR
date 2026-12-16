/** 浏览器工具必须部署在独立的 HTTPS origin。 */
export function sandboxToolOrigin(value: string | undefined, appOrigin: string): string {
  let parsed: URL
  try {
    parsed = new URL(value?.trim() ?? '')
  } catch {
    throw new Error('沙箱工具必须配置为 HTTPS origin')
  }
  if (
    parsed.protocol !== 'https:' ||
    parsed.username ||
    parsed.password ||
    parsed.href !== `${parsed.origin}/`
  ) {
    throw new Error('沙箱工具必须配置为 HTTPS origin')
  }
  if (parsed.origin === appOrigin) {
    throw new Error('沙箱工具必须使用独立于平台的 origin')
  }
  return parsed.origin
}

/** 将浏览器代理路径约束为不含查询、片段或路径逃逸的编码路径。 */
export function normalizeProxyPath(proxyPath: string): string {
  const normalized = proxyPath.trim().replace(/^\/+/, '')
  if (/[?#\\]/.test(normalized) || hasControlCharacter(normalized)) {
    throw new Error('工具代理路径包含不允许的字符')
  }
  const segments = normalized
    .split('/')
    .filter(Boolean)
    .map((segment) => {
      let decoded: string
      try {
        decoded = decodeURIComponent(segment)
      } catch {
        throw new Error('工具代理路径包含无效编码')
      }
      if (
        decoded === '.' ||
        decoded === '..' ||
        /[\\/?#]/.test(decoded) ||
        hasControlCharacter(decoded)
      ) {
        throw new Error('工具代理路径包含不允许的路径段')
      }
      return encodeURIComponent(decoded)
    })
  return segments.join('/')
}

/** hasControlCharacter 是否含控制字符(路径里出现就拒绝,防止伪造路径段) */
function hasControlCharacter(value: string): boolean {
  return [...value].some((char) => char.charCodeAt(0) < 0x20 || char.charCodeAt(0) === 0x7f)
}
