// 工程职责静态门禁:按总-工程目录设计检查后端模块分层与前端目录边界。
// 用法:node scripts/audit/structure-responsibilities.mjs
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const violations = []
const backendModules = path.join(ROOT, 'backend/internal/modules')
const expectedDomains = [
  'admin',
  'content',
  'contest',
  'experiment',
  'grade',
  'identity',
  'judge',
  'notify',
  'sandbox',
  'sim',
  'teaching',
]

/** collectFiles 递归收集指定扩展名的文件。 */
function collectFiles(directory, extensions) {
  if (!fs.existsSync(directory)) return []
  const files = []
  for (const entry of fs.readdirSync(directory, { withFileTypes: true })) {
    const fullPath = path.join(directory, entry.name)
    if (entry.isDirectory()) files.push(...collectFiles(fullPath, extensions))
    else if (extensions.has(path.extname(entry.name))) files.push(fullPath)
  }
  return files
}

/** relative 返回用于审计输出的仓库相对路径。 */
function relative(file) {
  return path.relative(ROOT, file).split(path.sep).join('/')
}

/** sortedDirectoryNames 返回目录下一级子目录的稳定名称集合。 */
function sortedDirectoryNames(directory) {
  return fs
    .readdirSync(directory, { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .map((entry) => entry.name)
    .sort()
}

for (const moduleName of expectedDomains) {
  const moduleDir = path.join(backendModules, moduleName)
  for (const file of collectFiles(moduleDir, new Set(['.go']))) {
    const rel = relative(file)
    if (rel.includes('/internal/sqlcgen/')) continue
    const name = path.basename(file)
    const source = fs.readFileSync(file, 'utf8')

    if (!name.endsWith('_test.go')) {
      if (/\bhttp\.(?:DefaultClient|DefaultTransport|Get|Post|Head)\b|(?:&\s*)?http\.(?:Client|Transport)\s*\{/.test(source)) {
        violations.push(`${rel}: external HTTP traffic must use the validated netx client, not a module-owned transport`)
      }
      if (/"(?:github\.com\/(?:redis\/go-redis|nats-io\/nats\.go|minio\/minio-go|golang-jwt\/jwt)|github\.com\/gin-gonic\/gin\/binding)"/.test(source)) {
        violations.push(`${rel}: modules must use platform-owned infrastructure and HTTP binding clients`)
      }
    }

    if (/^api(?:_.+)?\.go$/.test(name) && !name.endsWith('_test.go')) {
      if (/\bc\.(?:ShouldBind[A-Za-z]*|Bind(?:JSON|XML|YAML|TOML|Query|Uri|Header|Form)?|JSON)\s*\(/.test(source)) {
        violations.push(`${rel}: API handler must use the shared strict HTTP binding and response boundary`)
      }
      if (/json\.(?:NewDecoder|Unmarshal)\s*\(/.test(source)) {
        violations.push(`${rel}: API request JSON must use httpx.BindJSON and jsonvalue semantics`)
      }
      if (/strconv\.(?:ParseInt|ParseUint|Atoi)\s*\(\s*(?:strings\.TrimSpace\s*\(\s*)?c\.Param\s*\(/.test(source)) {
        violations.push(`${rel}: numeric path parameters must use a typed httpx parser`)
      }
      if (/strconv\.ParseFloat\s*\(/.test(source)) {
        violations.push(`${rel}: floating-point query parameters must use a typed httpx parser`)
      }
      if (/timex\.ParseRFC3339\s*\(/.test(source)) {
        violations.push(`${rel}: RFC3339 query parameters must use httpx.QueryRFC3339`)
      }
    }
    if (moduleName !== 'notify' && !name.endsWith('_test.go') && /\.Broadcast\s*\(/.test(source)) {
      violations.push(`${rel}: 业务模块不得绕过 M10 事件契约直接调用 WebSocket Hub.Broadcast`)
    }
    if (!name.endsWith('_test.go') && /\.Subscribe\s*\(\s*contracts\.SubjectNotifyPushRequested\s*,/.test(source)) {
      violations.push(`${rel}: SubjectNotifyPushRequested 必须使用 M10 Fanout 订阅,不得退回持久单队列`)
    }

    for (const match of source.matchAll(/^type ([A-Z][A-Za-z0-9]*DTO)\b/gm)) {
      if (name !== 'dto.go') violations.push(`${rel}: 公共 DTO ${match[1]} 必须放 dto.go`)
    }

    if (
      /func \(s \*Service\)/.test(source) &&
      !/^service(?:_.+)?\.go$/.test(name) &&
      !['audit.go', 'events.go'].includes(name)
    ) {
      violations.push(`${rel}: Service 方法必须放 service*.go、audit.go 或 events.go`)
    }
    if (name === 'service_contract.go') {
      for (const match of source.matchAll(/^func \(s \*Service\) (\w+)\([^{}]*?\) [^{]*\{\s*return s\.\w+\(\s*\w+(?:\s*,\s*\w+)*\s*\)\s*\}/gm)) {
        violations.push(`${rel}: ${match[1]} 仅转发同一 Service 方法，应将契约名直接用于业务实现`)
      }
    }
    if (
      /internal\/modules\/.+\/internal\/sqlcgen/.test(source) &&
      !/^repo(?:_.+)?\.go$/.test(name) &&
      !['row_convert.go', 'row_convert_test.go'].includes(name)
    ) {
      violations.push(`${rel}: sqlcgen 只能由 repo*.go、row_convert.go 及其同包测试使用`)
    }
    if (
      /^api(?:_.+)?\.go$/.test(name) &&
      /internal\/platform\/(?:db|eventbus)|internal\/sqlcgen/.test(source)
    ) {
      violations.push(`${rel}: API 层不得直接依赖 db、eventbus 或 sqlcgen`)
    }
    if (['enum.go', 'dto.go'].includes(name) && /^func /m.test(source)) {
      violations.push(`${rel}: ${name} 只放枚举或 DTO,不得放顶层函数`)
    }
    if (/^func (?:cloneMap|cloneAnyMap|cloneMapStrict|formatTime|formatOptionalTime|stringMapFromAny|mapAny|stringFromAny|stringValue|sliceValue)\(/m.test(source)) {
      violations.push(`${rel}: 不得复制 jsonx/timex 小工具,应直接复用共享能力`)
    }
    if (/strconv\.FormatInt\(/.test(source)) {
      violations.push(`${rel}: 雪花 ID 字符串必须复用 ids.Format`)
    }
    for (const match of source.matchAll(/chaimir\/internal\/modules\/([^/'"]+)/g)) {
      if (match[1] !== moduleName) {
        violations.push(`${rel}: 禁止直接 import 其他业务模块 ${match[1]}`)
      }
    }
  }
}

for (const file of collectFiles(path.join(ROOT, 'backend'), new Set(['.go']))) {
  const rel = relative(file)
  if (rel.includes('/internal/sqlcgen/') || rel.endsWith('_test.go') || rel.endsWith('/internal/platform/timex/timex.go')) continue
  const source = fs.readFileSync(file, 'utf8')
  if (rel.startsWith('backend/cmd/server/') && rel !== 'backend/cmd/server/main.go' && /\bconfig\s*\.\s*Config\b/.test(source)) {
    violations.push(`${rel}: 模块装配只接收所用配置，不接收完整 config.Config`)
  }
  if (
    rel !== 'backend/cmd/server/main.go' &&
    !rel.startsWith('backend/internal/platform/eventbus/') &&
    /\.\s*(?:ManagedBus\b|StopConsumers\s*\()/.test(source)
  ) {
    violations.push(`${rel}: 事件消费生命周期只由组合根管理，业务模块只注册与发布`)
  }
  if (rel.startsWith('backend/') && /"github\.com\/google\/uuid"/.test(source)) {
    violations.push(`${rel}: UUID 生成必须使用 Go 标准库 uuid`)
  }
  if (/\.Format\(time\.RFC3339\)/.test(source) || /time\.Now\(\)\.UTC\(\)/.test(source)) {
    violations.push(`${rel}: UTC/RFC3339 边界必须复用 timex`)
  }
  if (/time\.Parse\(\s*time\.RFC3339(?:Nano)?\s*,/.test(source)) {
    violations.push(`${rel}: RFC3339/RFC3339Nano 时间解析必须复用 timex.ParseRFC3339`)
  }
  if (/(?:\b[A-Za-z_]\w*\s*,\s*_\s*|_\s*,\s*_\s*)(?::=|=)\s*json\.Marshal(?:Indent)?\s*\(/.test(source)) {
    violations.push(`${rel}: JSON 编码失败不得被丢弃`)
  }
}

const actualBackendDomains = sortedDirectoryNames(backendModules)
if (actualBackendDomains.join(',') !== [...expectedDomains].sort().join(',')) {
  violations.push(`backend/internal/modules: 模块目录应为 ${expectedDomains.join(',')}`)
}

const webSource = path.join(ROOT, 'frontend/apps/web/src')
const routesSource = path.join(webSource, 'routes')
const featuresSource = path.join(webSource, 'features')
const attachmentDownloadHelper = path.join(webSource, 'utils/downloadAttachment.ts')
const appConfig = path.join(webSource, 'app/config.ts')
for (const file of collectFiles(routesSource, new Set(['.ts', '.tsx']))) {
  const source = fs.readFileSync(file, 'utf8')
  if (/from ['"].*app\/api['"]|\bapi\.[A-Za-z]/.test(source)) {
    violations.push(`${relative(file)}: routes 只做路由与权限装配,不得调用业务 API`)
  }
}

for (const file of collectFiles(webSource, new Set(['.ts', '.tsx']))) {
  const source = fs.readFileSync(file, 'utf8')
  // 组合根可直接读取唯一的静态部署资源；此文件的其他请求也要走业务客户端。
  const httpSource = file === appConfig
    ? source.replace(/\bfetch\(\s*['"]\/runtime-config\.json['"]\s*,/, '')
    : source
  if (/\buseSearchParams\b/.test(source)) {
    violations.push(`${relative(file)}: 查询参数写入必须通过 useRouteSearch；只读使用 useLocation`)
  }
  if (/\bfetch\s*\(|\baxios\.|XMLHttpRequest/.test(httpSource)) {
    violations.push(`${relative(file)}: 业务 HTTP 请求必须通过 api-client`)
  }
  if (
    file !== attachmentDownloadHelper &&
    (/URL\.createObjectURL\(/.test(source) || /\.download\s*=/.test(source))
  ) {
    violations.push(`${relative(file)}: 浏览器附件下载必须复用 utils/downloadAttachment`)
  }
}

for (const file of collectFiles(featuresSource, new Set(['.ts', '.tsx']))) {
  const source = fs.readFileSync(file, 'utf8')
  if (/['\"`]\/api\/v1\//.test(source)) {
    violations.push(`${relative(file)}: 页面不得散落 /api/v1 路径,应复用 api-client 契约常量或模块方法`)
  }
}

const uiSource = path.join(ROOT, 'frontend/packages/ui/src')
for (const file of collectFiles(uiSource, new Set(['.ts', '.tsx']))) {
  const source = fs.readFileSync(file, 'utf8')
  if (/@chaimir\/api-client|frontend\/apps\/web|\/api\/v1/.test(source)) {
    violations.push(`${relative(file)}: packages/ui 不得依赖应用层或后端 API`)
  }
}

const featureDomains = sortedDirectoryNames(path.join(webSource, 'features'))
const expectedFeatureDomains = [...expectedDomains, 'transfer'].sort()
if (featureDomains.join(',') !== expectedFeatureDomains.join(',')) {
  violations.push(`frontend/apps/web/src/features: 应为 11 个业务域加 transfer,当前 ${featureDomains.join(',')}`)
}

const unknownLabelDomains = fs
  .readdirSync(path.join(webSource, 'utils/labels'))
  .filter((name) => name.endsWith('.ts'))
  .map((name) => path.basename(name, '.ts'))
  .filter((domain) => !expectedDomains.includes(domain))
if (unknownLabelDomains.length > 0) {
  violations.push(`frontend/apps/web/src/utils/labels: 只存放后端业务域的共用文案,未知域 ${unknownLabelDomains.sort().join(',')}`)
}

if (violations.length > 0) {
  console.error('工程职责检查失败:')
  for (const violation of violations) console.error(`- ${violation}`)
  process.exitCode = 1
} else {
  console.log('工程职责检查通过:后端模块分层、跨模块依赖、前端路由/HTTP/UI 包边界和领域目录均符合规范。')
}
