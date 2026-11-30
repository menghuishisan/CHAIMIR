import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, posix } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { build, loadConfigFromFile } from 'vite'
import { fontAssetsPlugin } from './fontAssets'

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

test('font stylesheets and relative fragments share a content-addressed production directory', async () => {
  const root = mkdtempSync(join(tmpdir(), 'chaimir-font-build-'))
  const stylesheet = join(root, 'fixture.css')
  const fragment = join(root, 'files', 'a.woff2')
  const css = '@font-face { font-family: Fixture; src: url(./files/a.woff2); unicode-range: U+0020-007F; }'
  const compile = async (expectedCss: string, expectedFont: string) => {
    const result = await build({ root, configFile: false, logLevel: 'silent', build: { write: false },
      plugins: [fontAssetsPlugin([{ name: 'fixture', stylesheet }])],
    })
    assert.ok('output' in result)
    const contents = (fileName: string) => {
      const asset = result.output.find((entry) => entry.fileName === fileName)
      assert.ok(asset?.type === 'asset', `Missing asset ${fileName}`)
      return Buffer.from(asset.source).toString()
    }
    const fileName = contents('index.html').match(/href="\/(assets\/fonts\/fixture\/[a-f0-9]{32}\/fixture\.css)"/)?.[1]
    assert.ok(fileName)
    assert.equal(contents(fileName), expectedCss)
    assert.equal(contents(posix.join(posix.dirname(fileName), 'files/a.woff2')), expectedFont)
    return fileName
  }

  try {
    mkdirSync(join(root, 'files'))
    writeFileSync(join(root, 'index.html'), '<!doctype html><html><head></head><body></body></html>')
    writeFileSync(stylesheet, css)
    writeFileSync(fragment, 'font-v1')
    const initial = await compile(css, 'font-v1')
    assert.equal(await compile(css, 'font-v1'), initial)

    writeFileSync(fragment, 'font-v2')
    const changedFragment = await compile(css, 'font-v2')
    assert.notEqual(changedFragment, initial)

    const changedCss = `${css}\n/* New stylesheet */`
    writeFileSync(stylesheet, changedCss)
    assert.notEqual(await compile(changedCss, 'font-v2'), changedFragment)
  } finally {
    rmSync(root, { recursive: true })
  }
})
