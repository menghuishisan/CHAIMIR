export type DeploymentMode = 'saas' | 'school'

/**
 * parseDeploymentMode 校验部署形态，避免错误配置意外暴露平台管理入口。
 */
function parseDeploymentMode(value: string | undefined): DeploymentMode {
  const normalized = value?.trim().toLowerCase()
  if (normalized === 'saas' || normalized === 'school') {
    return normalized
  }
  throw new Error('部署运行时配置缺失或无效,请联系管理员')
}

/** parseHttpsOrigin 校验工具代理使用独立 HTTPS origin，避免同源 iframe 信任边界失效。 */
function parseHttpsOrigin(value: string | undefined, name: string): string {
  let parsed: URL
  try {
    parsed = new URL(value?.trim() || '')
  } catch {
    throw new Error(`${name} 必须配置为 HTTPS origin`)
  }
  if (
    parsed.protocol !== 'https:' ||
    parsed.username ||
    parsed.password ||
    parsed.pathname !== '/' ||
    parsed.search ||
    parsed.hash
  ) {
    throw new Error(`${name} 必须配置为 HTTPS origin`)
  }
  if (parsed.origin === window.location.origin) {
    throw new Error(`${name} 必须使用独立于平台的工具 origin`)
  }
  return parsed.origin
}

const runtime = window.__CHAIMIR_RUNTIME_CONFIG__
export const appConfig = {
  sandboxToolOrigin: parseHttpsOrigin(runtime?.sandboxToolOrigin, '沙箱工具 origin'),
  deploymentMode: parseDeploymentMode(runtime?.deploymentMode),
} as const

export const platformLayerEnabled = appConfig.deploymentMode === 'saas'
