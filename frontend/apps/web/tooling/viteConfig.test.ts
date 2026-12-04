import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, posix } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { build, loadConfigFromFile } from 'vite'
import { fontAssetsPlugin } from './fontAssets'
import { webJavaScriptBudget, workerJavaScriptBudget } from './javascriptBudget'

const configFile = fileURLToPath(new URL('../vite.config.ts', import.meta.url))

test('only Vite preview loads the production frontend security headers, without HSTS', async () => {
  const build = await loadConfigFromFile({ command: 'build', mode: 'production', isPreview: false }, configFile, undefined, undefined, undefined, 'native')
  const dev = await loadConfigFromFile({ command: 'serve', mode: 'development', isPreview: false }, configFile, undefined, undefined, undefined, 'native')
  const preview = await loadConfigFromFile({ command: 'serve', mode: 'production', isPreview: true }, configFile, undefined, undefined, undefined, 'native')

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

test('the editor loads only through its mount and obeys the ordinary chunk budget', async () => {
  const root = mkdtempSync(join(tmpdir(), 'chaimir-web-budget-'))
  const write = (file: string, code: string) => writeFileSync(join(root, file), code)
  const compile = () => build({ root, configFile: false, logLevel: 'silent', build: { write: false },
    plugins: [webJavaScriptBudget(root)],
  })
  const large = `console.log('${'x'.repeat(551_000)}')`
  try {
    write('index.html', '<script type="module" src="/main.ts"></script>')
    write('main.ts', "import './code-editor'")
    write('code-editor.ts', "window.onclick = () => import('./code-editor-view')")
    write('code-editor-view.ts', 'console.log("editor")')
    await compile()
    write('code-editor-view.ts', large)
    await assert.rejects(compile(), /code-editor-view-.*\.js: .* exceeds the JavaScript budget/)
    write('code-editor-view.ts', 'console.log("editor")')
    for (const link of ["import './code-editor-view'", "window.onclick = () => import('./code-editor-view')"]) {
      write('main.ts', link)
      await assert.rejects(compile(), /CodeMirror view may only load through its editor mount/)
    }

    write('main.ts', large)
    await assert.rejects(compile(), /Web startup: .* exceeds the JavaScript budget/)
    write('main.ts', "window.onclick = () => import('./ordinary')")
    write('ordinary.ts', large)
    await assert.rejects(compile(), /ordinary-.*\.js: .* exceeds the JavaScript budget/)
  } finally {
    rmSync(root, { recursive: true })
  }
})

test('only the IDE TypeScript Worker source is exempt from ordinary Worker budgets', async () => {
  const root = mkdtempSync(join(tmpdir(), 'chaimir-worker-budget-'))
  const write = (file: string, code: string) => writeFileSync(join(root, file), code)
  const ideSource = join(root, 'ide')
  const compile = () => build({ root, configFile: false, logLevel: 'silent', build: { write: false },
    worker: { plugins: () => [workerJavaScriptBudget(ideSource)] },
  })
  try {
    mkdirSync(ideSource)
    write('index.html', '<script type="module" src="/main.ts"></script>')
    write('main.ts', "new Worker(new URL('./ide/typescript.worker.ts', import.meta.url), { type: 'module' })")
    write('ide/typescript.worker.ts', `self.postMessage('${'x'.repeat(551_000)}')`)
    const result = await compile()
    assert.ok('output' in result)
    assert.ok(result.output.some(asset => asset.type === 'asset' && /typescript\.worker-.*\.js/.test(asset.fileName)))

    write('main.ts', "import Worker from './typescript.worker?worker'; new Worker()")
    write('typescript.worker.ts', `self.postMessage('${'x'.repeat(551_000)}')`)
    await assert.rejects(compile(), /Worker typescript\.worker: .* exceeds the JavaScript budget/)
  } finally {
    rmSync(root, { recursive: true })
  }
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
