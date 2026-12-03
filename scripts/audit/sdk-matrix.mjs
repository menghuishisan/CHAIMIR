// 路由、服务边界和角色检查共用同一份 SDK 请求清单。
import { execFileSync } from 'node:child_process'
import { readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { join, relative, basename } from 'node:path'

const ROOT = process.cwd()
const ts = createRequire(join(ROOT, 'frontend/package.json'))('typescript')
const SDK_PACKAGE = join(ROOT, 'frontend/packages/api-client')
const SDK = join(SDK_PACKAGE, 'src')
const ENTRY = join(SDK, 'index.ts')
const WEB_SRC = 'frontend/apps/web/src/'
const rel = (file) => relative(ROOT, file).replaceAll('\\', '/')
const at = (node) => {
  const file = node.getSourceFile()
  return `${rel(file.fileName)}:${file.getLineAndCharacterOfPosition(node.getStart()).line + 1}`
}

function filesIn(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name)
    if (entry.isDirectory()) {
      return ['node_modules', 'dist'].includes(entry.name) ? [] : filesIn(path)
    }
    return /(?<!\.d)\.tsx?$/.test(entry.name) ? [path] : []
  })
}

function visit(node, fn) {
  fn(node)
  ts.forEachChild(node, (child) => visit(child, fn))
}

const moduleFiles = filesIn(join(SDK, 'modules'))
const webConfig = ts.getParsedCommandLineOfConfigFile(join(ROOT, 'frontend/apps/web/tsconfig.json'), {}, {
  ...ts.sys,
  onUnRecoverableConfigFileDiagnostic: (error) => {
    throw new Error(ts.flattenDiagnosticMessageText(error.messageText, '\n'))
  },
})
if (webConfig.errors.length) {
  throw new Error(webConfig.errors.map((error) => ts.flattenDiagnosticMessageText(error.messageText, '\n')).join('\n'))
}
const program = ts.createProgram([ENTRY, ...moduleFiles, ...webConfig.fileNames.filter((path) => !/\.(?:test|spec)\.tsx?$/.test(path))], webConfig.options)
const checker = program.getTypeChecker()
const source = (path) => program.getSourceFile(path)
const symbolAt = (node) => {
  const symbol = checker.getSymbolAtLocation(node)
  return symbol && symbol.flags & ts.SymbolFlags.Alias ? checker.getAliasedSymbol(symbol) : symbol
}
const httpConstants = source(join(SDK, 'constants/http.ts'))
const apiBase = checker.getExportsOfModule(symbolAt(httpConstants)).find((symbol) => symbol.name === 'API_BASE_PATH')
const basePath = apiBase?.valueDeclaration?.initializer
if (!basePath || !ts.isStringLiteral(basePath)) throw new Error('API_BASE_PATH 必须声明为字符串字面量')

const SEGMENT = '{}'
const TAIL = '{*}'
function pathShape(node, dynamicSegment = false, active = new Set()) {
  if (!node || active.has(node)) throw new Error('请求路径必须有可静态解析的结构')
  if (ts.isStringLiteralLike(node)) return node.text
  active.add(node)
  try {
    if (ts.isTemplateExpression(node)) {
      return node.head.text + node.templateSpans.map((span) =>
        pathShape(span.expression, true, active) + span.literal.text,
      ).join('')
    }
    if (ts.isParenthesizedExpression(node)) return pathShape(node.expression, dynamicSegment, active)
    if (ts.isIdentifier(node)) {
      const decl = symbolAt(node)?.valueDeclaration
      if (decl && ts.isVariableDeclaration(decl) && decl.parent.flags & ts.NodeFlags.Const) {
        return pathShape(decl.initializer, dynamicSegment, active)
      }
    }
    if (dynamicSegment && ts.isCallExpression(node) && ts.isIdentifier(node.expression)) {
      if (node.expression.text === 'encodePathSegment') return SEGMENT
      if (node.expression.text === 'normalizeProxyPath') return TAIL
    }
    throw new Error(`无法解析请求路径表达式 ${node.getText()}`)
  } finally {
    active.delete(node)
  }
}

// 参数位置和前缀由 client.ts 的传输方法决定；路径定义来自后端注册。
const RELATIVE = new Map([
  ['get', 'GET'], ['getAttachment', 'GET'], ['browserPath', 'GET'],
  ['post', 'POST'], ['postWithoutClientTimeout', 'POST'], ['upload', 'POST'],
  ['put', 'PUT'], ['patch', 'PATCH'], ['delete', 'DELETE'],
])
function requestFor(name, { arguments: args }) {
  let method = RELATIVE.get(name)
  let index = 0
  let prefix = method ? basePath.text : ''
  if (name === 'sendFormData') {
    if (!args[0] || !ts.isStringLiteral(args[0]) || !['POST', 'PATCH'].includes(args[0].text)) {
      throw new Error('sendFormData 必须声明 POST 或 PATCH')
    }
    method = args[0].text
    index = 1
    prefix = basePath.text
  } else if (name === 'wsURL' || name === 'browserURLAtOrigin') {
    method = 'GET'
    index = name === 'browserURLAtOrigin' ? 1 : 0
  }
  if (!method) throw new Error(`未建模的 ApiClient 调用 ${name}`)
  return { method, path: requestPath(args[index], prefix) }
}

function requestPath(node, prefix = '') {
  const path = pathShape(node)
  if (!path.startsWith('/') || path.includes('//') || /[?#\\]/.test(path)) {
    throw new Error(`非法请求路径结构 ${path}`)
  }
  return prefix + path
}

const matrix = JSON.parse(execFileSync(process.execPath, [join(ROOT, 'scripts/audit/route-matrix.mjs'), '--json'], {
  encoding: 'utf8', maxBuffer: 64 * 1024 * 1024,
}))
const routeAt = new Map(matrix.routes.map((route) => [
  `${route.method} ${route.path.replace(/:\w+/g, SEGMENT).replace(/\*\w+$/, TAIL)}`, route,
]))
const errors = []
const methods = new Map()
const bySymbol = new Map()

function addMethod(key, node, name, body, isPublic) {
  if (methods.has(key)) throw new Error(`SDK 方法重复 ${key} [${at(node)}]`)
  const entry = { key, node, body, isPublic, routes: new Set(), calls: new Set() }
  methods.set(key, entry)
  const symbol = symbolAt(name)
  if (symbol) bySymbol.set(symbol, entry)
}

for (const path of moduleFiles) {
  const module = basename(path, '.ts')
  for (const statement of source(path).statements.filter(ts.isClassDeclaration)) {
    for (const member of statement.members.filter(ts.isMethodDeclaration)) {
      if (!member.body) continue
      const isPublic = !ts.isPrivateIdentifier(member.name) && !member.modifiers?.some((mod) =>
        mod.kind === ts.SyntaxKind.PrivateKeyword || mod.kind === ts.SyntaxKind.ProtectedKeyword,
      )
      addMethod(`${module}.${member.name.getText()}`, member, member.name, member.body, isPublic)
    }
  }
}
// 全局事件流等工厂回调也持有正式请求契约。
const factory = source(ENTRY).statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === 'createApi')
const returned = factory?.body?.statements.find(ts.isReturnStatement)?.expression
if (!returned || !ts.isObjectLiteralExpression(returned)) throw new Error('createApi 必须直接返回 API 对象')
for (const property of returned.properties.filter(ts.isPropertyAssignment)) {
  if (ts.isArrowFunction(property.initializer)) {
    addMethod(property.name.getText(), property, property.name, property.initializer.body, true)
  }
}

const clientFile = source(join(SDK, 'client.ts'))
const clientClass = clientFile.statements.find((node) =>
  ts.isClassDeclaration(node) && node.name?.text === 'ApiClient',
)
const clientType = symbolAt(clientClass.name)
const owners = new Map([...methods.values()].map((entry) => [entry.body, entry]))
let requests = 0
function matchedRoute(method, path) {
  requests++
  const route = routeAt.get(`${method} ${path}`)
  if (!route) throw new Error(`未注册路由 ${method} ${path}`)
  if (/\/internal(?:\/|$)/.test(route.path) || route.guards.split('+').includes('ServiceMiddleware')) {
    throw new Error(`浏览器 SDK 调用了服务内部路由 ${method} ${route.path}`)
  }
  return route
}

for (const file of [ENTRY, ...moduleFiles].map(source)) {
  visit(file, (node) => {
    if (!ts.isPropertyAccessExpression(node) && !ts.isElementAccessExpression(node)) return
    const isClient = checker.getTypeAtLocation(node.expression).getSymbol() === clientType
    const target = ts.isPropertyAccessExpression(node) && bySymbol.get(symbolAt(node.name))
    if (!isClient && !target) return
    const call = node.parent
    const directCall = ts.isCallExpression(call) && call.expression === node
    let owner
    for (let current = node; current && !owner; current = current.parent) owner = owners.get(current)
    if (target && owner && directCall) owner.calls.add(target)
    if (!isClient) return
    try {
      if (!owner || !ts.isPropertyAccessExpression(node) || !directCall) {
        throw new Error('ApiClient 方法须在 SDK 方法或工厂回调内直接调用')
      }
      const { method, path } = requestFor(node.name.text, call)
      owner.routes.add(matchedRoute(method, path))
    } catch (error) {
      errors.push(`${owner?.key ?? 'SDK'} [${at(node)}] ${error.message}`)
    }
  })
}

// 独立 Axios 客户端的自动续期不经过模块，也不属于任何特定页面角色。
const axiosImport = clientFile.statements.find((node) => ts.isImportDeclaration(node) && node.moduleSpecifier.text === 'axios')
const axiosName = axiosImport?.importClause?.name
const axios = axiosName && checker.getSymbolAtLocation(axiosName)
if (axios) visit(clientFile, (node) => {
  if (!ts.isIdentifier(node) || node === axiosName || checker.getSymbolAtLocation(node) !== axios) return
  const access = node.parent
  const call = access.parent
  try {
    if (!ts.isPropertyAccessExpression(access) || !ts.isCallExpression(call) || call.expression !== access) {
      throw new Error('独立 Axios 方法须直接调用')
    }
    const name = access.name.text
    if (name === 'create') return
    if (name !== 'post') throw new Error(`未建模的独立 Axios 调用 ${name}`)
    matchedRoute('POST', requestPath(call.arguments[0]))
  } catch (error) {
    errors.push(`ApiClient [${at(node)}] ${error.message}`)
  }
})

function reachableMethods(entry, visited = new Set()) {
  if (!visited.has(entry)) {
    visited.add(entry)
    for (const target of entry.calls) reachableMethods(target, visited)
  }
  return visited
}

const ROLE_DIRS = new Map(Object.entries({
  student: 'Student', teacher: 'Teacher', 'school-admin': 'SchoolAdmin',
  schoolAdmin: 'SchoolAdmin', platform: 'Platform', 'platform-admin': 'Platform',
}))
const usedMethods = new Set()
const roleRows = new Set()
const sdkName = JSON.parse(readFileSync(join(SDK_PACKAGE, 'package.json'), 'utf8')).name
const sdkEntry = symbolAt(source(ENTRY))
const coverageErrors = []
let sawWebSdkImport = false

function checkWebSdkImport(specifier) {
  if (!specifier || !ts.isStringLiteralLike(specifier) || specifier.text !== sdkName) return
  sawWebSdkImport = true
  if (symbolAt(specifier) !== sdkEntry) {
    coverageErrors.push(`Web SDK 导入未解析到工作区入口 ${sdkName} [${at(specifier)}]`)
  }
}

function admitsRole(guards, role) {
  const parts = guards.split('+')
  if (role !== 'Platform' && parts.includes('RequirePlatformIdentity')) return false
  return parts.every((part, index) => {
    if (!part.startsWith('[')) return true
    return role === 'Platform' ? parts[index - 1] === 'RequirePlatformOrAnyRole'
      : part.slice(1, -1).split(',').includes(role)
  })
}

function recordUsage(symbol, file, role) {
  for (const root of symbol ? checker.getRootSymbols(symbol) : []) {
    recordMethod(bySymbol.get(root), file, role)
  }
}

function recordMethod(entry, file, role) {
  if (!entry?.isPublic) return
  for (const target of reachableMethods(entry)) {
    usedMethods.add(target)
    if (!role) continue
    for (const route of target.routes) {
      const request = `${route.method} ${route.path}`
      const row = `${file}|${entry.key}|${request}`
      if (roleRows.has(row)) continue
      roleRows.add(row)
      if (!admitsRole(route.guards, role)) {
        errors.push(`[${role}] ${file}: ${entry.key} -> ${request} (${route.guards})`)
      }
    }
  }
}

for (const ast of program.getSourceFiles()) {
  const file = rel(ast.fileName)
  if (ast.isDeclarationFile || file.includes('/node_modules/') || /\.(?:test|spec)\.tsx?$/.test(file)) continue
  const isWeb = file.startsWith(WEB_SRC)
  if (!isWeb && !file.startsWith('frontend/packages/')) continue
  if (file.startsWith('frontend/packages/api-client/')) continue
  const role = isWeb && file.split('/').map((part) => ROLE_DIRS.get(part)).find(Boolean)
  visit(ast, (node) => {
    if (ts.isCallExpression(node)) {
      if (isWeb && node.expression.kind === ts.SyntaxKind.ImportKeyword) checkWebSdkImport(node.arguments[0])
      recordUsage(symbolAt(node.expression), file, role)
    } else if (isWeb && (ts.isImportDeclaration(node) || ts.isExportDeclaration(node))) {
      checkWebSdkImport(node.moduleSpecifier)
    } else if (isWeb && ts.isImportTypeNode(node) && ts.isLiteralTypeNode(node.argument)) {
      checkWebSdkImport(node.argument.literal)
    } else if (ts.isJsxExpression(node) && ts.isJsxAttribute(node.parent) && node.expression) {
      const contract = checker.getContextualType(node.expression)
      if (!contract) return
      const binding = checker.getTypeAtLocation(node.expression)
      // 组件只取得其属性契约暴露的方法，不取得整个 SDK 模块。
      for (const member of contract.getNonNullableType().getProperties()) {
        recordUsage(binding.getProperty(member.name), file, role)
      }
    }
  })
}

const published = [...methods.values()].filter((entry) => entry.isPublic)
console.log(`SDK 公开方法 ${published.length} 个 | 传输调用 ${requests} 条 | 角色检查 ${roleRows.size} 组`)
if (!sawWebSdkImport) coverageErrors.push(`Web 源码中未发现 SDK 包导入 ${sdkName}`)
if (!roleRows.size && !coverageErrors.length) coverageErrors.push('未发现可核对的 Web 角色 SDK 调用，请检查 Web 审查输入')
if (!coverageErrors.length) {
  for (const entry of published) {
    if (!usedMethods.has(entry)) console.log(`未发现调用候选：${entry.key} [${at(entry.node)}]`)
  }
}
errors.push(...coverageErrors)
if (errors.length) {
  for (const error of errors) console.error(error)
  process.exitCode = 1
}
