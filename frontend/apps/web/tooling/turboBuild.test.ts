import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { copyFileSync, mkdirSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const frontend = fileURLToPath(new URL('../../../', import.meta.url))
const turbo = createRequire(join(frontend, 'package.json')).resolve('turbo/bin/turbo')

test('Turbo build keys in an exported workspace track source and exclude generated state', (t) => {
  const root = mkdtempSync(join(tmpdir(), 'chaimir-turbo-build-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const copy = (file: string) => {
    mkdirSync(dirname(join(root, file)), { recursive: true })
    copyFileSync(join(frontend, file), join(root, file))
  }
  const write = (file: string, contents: string) => {
    mkdirSync(dirname(join(root, file)), { recursive: true })
    writeFileSync(join(root, file), contents)
  }
  const buildKeys = () => {
    const { tasks } = JSON.parse(execFileSync(process.execPath, [turbo, 'run', 'build', '--dry=json'], {
      cwd: root, encoding: 'utf8', env: { ...process.env, TURBO_TELEMETRY_DISABLED: '1' },
      stdio: ['ignore', 'pipe', 'pipe'],
    })) as { tasks: { taskId: string; hash: string }[] }
    return Object.fromEntries(tasks.map(({ taskId, hash }) => [taskId, hash]))
  }

  for (const file of ['package.json', 'pnpm-workspace.yaml', 'pnpm-lock.yaml', 'tsconfig.base.json', 'turbo.json']) copy(file)
  for (const group of ['apps', 'packages']) {
    for (const entry of readdirSync(join(frontend, group), { withFileTypes: true })) {
      if (entry.isDirectory()) copy(join(group, entry.name, 'package.json'))
    }
  }
  const web = '@chaimir/web#build'
  const baseline = buildKeys()
  assert.ok(baseline[web])
  for (const pkg of ['apps/web', 'packages/ui']) {
    for (const artifact of ['.turbo/turbo-build.log', 'dist/index.js', 'node_modules/.bin/tool']) {
      write(`${pkg}/${artifact}`, 'generated')
    }
  }
  assert.deepEqual(buildKeys(), baseline)

  const source = 'apps/web/src/cache-test.ts'
  write(source, 'export const value = 1')
  const withSource = buildKeys()[web]
  assert.notEqual(withSource, baseline[web])
  write(source, 'export const value = 2')
  assert.notEqual(buildKeys()[web], withSource)
  rmSync(join(root, source))
  assert.deepEqual(buildKeys(), baseline)

  write('packages/ui/src/cache-test.ts', 'export const value = 3')
  const withDependency = buildKeys()
  assert.notEqual(withDependency['@chaimir/ui#build'], baseline['@chaimir/ui#build'])
  assert.notEqual(withDependency[web], baseline[web])
})
