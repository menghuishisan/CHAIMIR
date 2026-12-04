import { defineConfig } from 'vite'
import type { Plugin } from 'vite'
import { fontAssetsPlugin } from './tooling/fontAssets.ts'
import { webJavaScriptBudget, workerJavaScriptBudget } from './tooling/javascriptBudget.ts'
import { roleBundleBoundary } from './tooling/roleBundleBoundary.ts'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import fs from 'node:fs'
import { createRequire } from 'node:module'
import path from 'path'

const resolveUI = createRequire(path.resolve(import.meta.dirname, '../../packages/ui/package.json')).resolve
const ideSource = path.resolve(import.meta.dirname, '../../packages/ide/src')
const fonts = [
  { name: 'noto-sans-sc', stylesheet: resolveUI('@fontsource-variable/noto-sans-sc') },
  { name: 'jetbrains-mono', stylesheet: resolveUI('@fontsource-variable/jetbrains-mono') },
  { name: 'zcool-qingke-huangyou', stylesheet: resolveUI('@fontsource/zcool-qingke-huangyou/400.css') },
]

/**
 * readFrontendSecurityHeaders 从生产前端 Nginx 的唯一安全头配置读取本地入口策略。
 * Vite preview 入口承载构建产物，复用生产 Nginx 的 CSP、Referrer-Policy 与防嗅探头；
 * dev 入口保留 Vite React 预注入与 HMR 所需的开发协议，正式验收使用 HTTPS Ingress。
 */
function readFrontendSecurityHeaders(): Record<string, string> {
  const configPath = path.resolve(import.meta.dirname, '../../../images/service/frontend/security-headers.conf')
  const config = fs.readFileSync(configPath, 'utf8')
  const headers: Record<string, string> = {}
  const declaration = /^\s*add_header\s+([A-Za-z0-9-]+)\s+"([^"]*)"\s+always;\s*$/gm
  for (const match of config.matchAll(declaration)) {
    headers[match[1]] = match[2]
  }
  delete headers['Strict-Transport-Security']
  return headers
}

/**
 * tailwindAppStylesPlugins 只让 Tailwind 处理应用的唯一 CSS 入口。
 * Tailwind v4 会为每个 CSS 模块建立扫描器;第三方依赖的 CSS
 * 没有 Tailwind 指令,在 Alpine 构建基座中反复扫描源码会把冷构建放大到不可接受。
 * 应用入口已经通过 @import 引入设计系统,因此收窄 transform 不会改变最终 CSS。
 */
function tailwindAppStylesPlugins(): Plugin[] {
  const appStylesPattern = /[\\/]apps[\\/]web[\\/]src[\\/]styles[\\/]app\.css(?:\?.*)?$/
  return tailwindcss({ optimize: false }).map((plugin) => {
    const transform = plugin.transform
    if (!transform || typeof transform !== 'object' || typeof transform.handler !== 'function') return plugin
    return {
      ...plugin,
      transform: {
        ...transform,
        filter: { id: { include: [appStylesPattern] } },
      },
    }
  })
}

export default defineConfig(({ isPreview }) => ({
  envDir: false,
  envPrefix: [],
  // Tailwind 插件的 Lightning CSS 优化与 Vite 生产 CSS 处理重复;
  // 关闭前者,保留 Vite 单一 CSS 产物链,避免 Alpine 构建基座重复执行原生优化。
  plugins: [roleBundleBoundary(), webJavaScriptBudget(ideSource), fontAssetsPlugin(fonts), react(), ...tailwindAppStylesPlugins()],
  worker: { plugins: () => [workerJavaScriptBudget(ideSource)] },
  ...(isPreview && { preview: { headers: readFrontendSecurityHeaders() } }),
  // 路径别名不设:tsconfig 未声明对应 paths,只在 Vite 侧配别名会让 tsc 与打包解析结果不一致;
  // 全站统一用相对路径导入,单一解析规则。
  build: {
    // Docker 构建阶段会统一生成 gzip 静态资源;Vite 再逐文件计算压缩体积只增加构建耗时,
    // 不改变产物内容或运行期压缩策略。
    reportCompressedSize: false,
  },
}))
