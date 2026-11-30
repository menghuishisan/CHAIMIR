import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { loadConfigFromFile } from 'vite'

const configFile = fileURLToPath(new URL('../vite.config.ts', import.meta.url))

test('only Vite preview loads the production frontend security headers, without HSTS', async () => {
  const build = await loadConfigFromFile({ command: 'build', mode: 'production', isPreview: false }, configFile)
  const dev = await loadConfigFromFile({ command: 'serve', mode: 'development', isPreview: false }, configFile)
  const preview = await loadConfigFromFile({ command: 'serve', mode: 'production', isPreview: true }, configFile)

  assert.ok(build)
  assert.ok(dev)
  assert.equal(build.config.preview, undefined)
  assert.equal(dev.config.preview, undefined)

  const headers = preview?.config.preview?.headers
  assert.ok(headers?.['Content-Security-Policy'])
  assert.ok(headers['Permissions-Policy'])
  assert.ok(headers['Referrer-Policy'])
  assert.ok(headers['X-Content-Type-Options'])
  assert.equal(headers['Strict-Transport-Security'], undefined)
})
