import { createContext, useContext } from 'react'
import { sandboxToolOrigin } from '@chaimir/api-client'

const CONFIG_LOAD_TIMEOUT_MS = 30_000

export interface AppConfig {
  readonly sandboxToolOrigin: string
  readonly platformLayerEnabled: boolean
}

export async function loadAppConfig(): Promise<AppConfig> {
  const response = await fetch('/runtime-config.json', {
    mode: 'same-origin',
    cache: 'no-store',
    signal: AbortSignal.timeout(CONFIG_LOAD_TIMEOUT_MS),
  })
  if (!response.ok) throw new Error('部署配置读取失败')

  const config: unknown = await response.json()
  if (
    !config ||
    typeof config !== 'object' ||
    !('deploymentMode' in config) ||
    (config.deploymentMode !== 'saas' && config.deploymentMode !== 'school') ||
    !('sandboxToolOrigin' in config) ||
    typeof config.sandboxToolOrigin !== 'string'
  ) {
    throw new Error('部署运行时配置缺失或无效')
  }

  return {
    platformLayerEnabled: config.deploymentMode === 'saas',
    sandboxToolOrigin: sandboxToolOrigin(config.sandboxToolOrigin, window.location.origin),
  }
}

export const AppConfigContext = createContext<AppConfig | null>(null)

export function useAppConfig(): AppConfig {
  const config = useContext(AppConfigContext)
  if (!config) throw new Error('应用配置未装配')
  return config
}
