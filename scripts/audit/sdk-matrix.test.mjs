import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'

test('SDK audit shares precise routes and transitive guards across checks', () => {
  const temp = resolve(tmpdir())
  const root = mkdtempSync(join(temp, 'chaimir-sdk-audit-'))
  const audit = fileURLToPath(new URL('./sdk-matrix.mjs', import.meta.url))
  const require = createRequire(new URL('../../frontend/package.json', import.meta.url))
  const sdk = 'frontend/packages/api-client/src'
  const studentPage = 'frontend/apps/web/src/features/demo/pages/student/demo.tsx'
  function write(path, content) {
    const target = join(root, path)
    mkdirSync(dirname(target), { recursive: true })
    writeFileSync(target, content)
  }
  function run(status, pattern) {
    const result = spawnSync(process.execPath, [audit], { cwd: root, encoding: 'utf8' })
    assert.ifError(result.error)
    const output = `${result.stdout}\n${result.stderr}`
    assert.equal(result.status, status, output)
    assert.match(output, pattern)
    return output
  }

  try {
    write('frontend/package.json', '{}')
    write('frontend/apps/web/tsconfig.json', JSON.stringify({
      compilerOptions: { moduleResolution: 'bundler', module: 'esnext', jsx: 'preserve', strict: true },
      include: ['src'],
    }))
    mkdirSync(join(root, 'frontend/node_modules'))
    symlinkSync(dirname(require.resolve('typescript/package.json')), join(root, 'frontend/node_modules/typescript'), 'junction')
    write(`${sdk}/constants/http.ts`, 'export const API_BASE_PATH = "/api/v1"')
    const client = `import axios from 'axios'
    import { API_BASE_PATH } from './constants/http'
    export class ApiClient {
      private refresh() { return axios.post(\`${'${API_BASE_PATH}'}/auth/refresh\`) }
      wsURL(path: string) { return path }
      sendFormData(verb: 'POST' | 'PATCH', path: string) { return path }
      browserPath(path: string) { return path }
      browserURLAtOrigin(origin: string, path: string) { return path }
    }
    export function encodePathSegment(id: string) { return id }`
    write(`${sdk}/client.ts`, client)
    write(`${sdk}/index.ts`, `import { ApiClient } from './client'
      export function createApi() {
        const client = new ApiClient()
        return { eventWebSocketUrl: () => client.wsURL('/api/ws') }
      }`)
    const methods = [
      "private socket(id: string) { return this.client.wsURL(`${base}/sessions/${encodePathSegment(id)}/stream`) }",
      'stream(id: string) { return this.publicSocket(id) }',
      'publicSocket(id: string) { return this.socket(id) }',
      "edit() { return this.client.sendFormData('PATCH', '/packages') }",
      "file<T>(value: T) { this.client.browserPath('/storage/download'); return value }",
      'tool(id: string, rest: string) { const p = `${base}/tools/${encodePathSegment(id)}`; const path = `${p}/${normalizeProxyPath(rest)}`; return this.client.browserURLAtOrigin("https://tools.example", path) }',
    ].join('\n')
    function writeModule(body = methods) {
      write(`${sdk}/modules/demo.ts`, `import { API_BASE_PATH as base } from '../constants/http'
        import { ApiClient, encodePathSegment } from '../client'
        function normalizeProxyPath(path: string) { return path }
        export class DemoApi { constructor(private client: ApiClient) {} ${body} }`)
    }
    const routes = [
      ['GET', '/api/ws', 'Student'],
      ['GET', '/api/v1/sessions/:id/stream', 'Student'],
      ['PATCH', '/api/v1/packages', 'Student'],
      ['GET', '/api/v1/storage/download', 'Student'],
      ['GET', '/api/v1/tools/:id/*proxy_path', 'Student'],
      ['POST', '/api/v1/auth/refresh', 'Student'],
    ]
    function writeRoutes() {
      const payload = { routes: routes.map(([method, path, roles]) => ({ method, path, guards: `RequireTenantAnyRole+[${roles}]` })) }
      write('scripts/audit/route-matrix.mjs', `console.log(JSON.stringify(${JSON.stringify(payload)}))`)
    }
    write('frontend/apps/web/src/app/api.ts', `import { createApi } from '../../../../packages/api-client/src/index'
      import { ApiClient } from '../../../../packages/api-client/src/client'
      import { DemoApi } from '../../../../packages/api-client/src/modules/demo'
      export const api = { ...createApi(), demo: new DemoApi(new ApiClient()) }`)
    const pageImport = "import { api } from '../../../../app/api'"
    const directCalls = `${pageImport}; api.eventWebSocketUrl(); api.demo.stream('1'); api.demo.edit(); api.demo.file('1'); api.demo.tool('1', '')`
    write(studentPage, directCalls)
    writeModule()
    writeRoutes()
    run(0, /方法 6 个.*调用 6 条.*检查 5 组/)
    routes[1][2] = 'Teacher'
    writeRoutes()
    run(1, /\[Student\].*demo\.stream -> GET \/api\/v1\/sessions\/:id\/stream/)
    routes[1][2] = 'Student'
    routes[2][2] = 'Teacher'
    writeRoutes()
    write(studentPage, `${pageImport}
      declare function Workspace(props: { capability: { stream(id: string): string } }): null
      const gateway = api.demo
      const demo = { edit() {} }
      demo.edit()
      export const page = <Workspace capability={gateway} />`)
    write(`${sdk}/modules/other.ts`, 'export class OtherApi { stream() {} }')
    const usage = run(0, /检查 1 组/)
    assert.match(usage, /未发现调用候选：other\.stream /)
    assert.match(usage, /未发现调用候选：demo\.edit /)
    assert.doesNotMatch(usage, /未发现调用候选：demo\.(stream|publicSocket) /)
    routes[1][2] = 'Teacher'
    writeRoutes()
    run(1, /\[Student\].*demo\.stream -> GET \/api\/v1\/sessions\/:id\/stream/)
    routes[1][2] = 'Student'
    routes[2][2] = 'Student'
    write(studentPage, directCalls)
    routes[2][0] = 'POST'
    writeRoutes()
    run(1, /未注册路由 PATCH \/api\/v1\/packages/)
    routes[2][0] = 'PATCH'
    writeRoutes()
    writeModule(methods.replace('/stream`', '/missing`'))
    run(1, /未注册路由 GET \/api\/v1\/sessions\/\{\}\/missing/)
    writeModule(methods.replace('`${base}/sessions/${encodePathSegment(id)}/stream`', 'id'))
    run(1, /无法解析请求路径表达式 id/)
    writeModule(methods.replace('encodePathSegment(id)}/stream', 'normalizeProxyPath(id)}/stream'))
    run(1, /未注册路由 GET \/api\/v1\/sessions\/\{\*\}\/stream/)
    writeModule(methods.replace('normalizeProxyPath(rest)', 'encodePathSegment(rest)'))
    run(1, /未注册路由 GET \/api\/v1\/tools\/\{\}\/\{\}/)
    writeModule()
    write(`${sdk}/client.ts`, client.replace('/auth/refresh', '/auth/missing'))
    run(1, /未注册路由 POST \/api\/v1\/auth\/missing/)
  } finally {
    assert.equal(dirname(root), temp)
    rmSync(root, { recursive: true })
  }
})
