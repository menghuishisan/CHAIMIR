/// <reference types="vite/client" />


interface ChaimirRuntimeConfig {
  /** 部署形态:saas 保留平台层入口,school 为学校私有化 */
  deploymentMode?: string
  /** 独立 HTTPS 工具 origin,用于沙箱 iframe 边界 */
  sandboxToolOrigin?: string
}

interface Window {
  __CHAIMIR_RUNTIME_CONFIG__?: ChaimirRuntimeConfig
}
