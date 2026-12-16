import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'

const frontend = fileURLToPath(new URL('../../frontend/', import.meta.url))
const oxlint = dirname(createRequire(join(frontend, 'package.json')).resolve('oxlint/package.json'))
const web = 'apps/web/src'
const ui = 'packages/ui/src'

test('frontend lint enforces React correctness and project boundaries', () => {
  const temp = resolve(tmpdir())
  const root = mkdtempSync(join(temp, 'chaimir-frontend-lint-'))
  function write(file, source) {
    const path = join(root, file)
    mkdirSync(dirname(path), { recursive: true })
    writeFileSync(path, source)
  }
  function lint(status, ...diagnostics) {
    const result = spawnSync(process.execPath, [join(oxlint, 'bin/oxlint'), '-c', 'oxlint.config.mjs', '.'], {
      cwd: root, encoding: 'utf8',
    })
    assert.ifError(result.error)
    const out = `${result.stdout}\n${result.stderr}`
    assert.equal(result.status, status, out)
    for (const diagnostic of diagnostics) assert.match(out, diagnostic)
  }

  try {
    mkdirSync(join(root, 'tooling'))
    symlinkSync(join(frontend, 'node_modules'), join(root, 'node_modules'), 'junction')
    for (const file of ['oxlint.config.mjs', 'tooling/lint-rules.mjs']) copyFileSync(join(frontend, file), join(root, file))

    write(`${ui}/charts/Trend.tsx`, "export { Line } from 'recharts'")
    write(`${ui}/components/Control.tsx`, "export { Checkbox } from 'radix-ui'")
    write(`${web}/hooks/ticketedWebSocket.ts`, 'export const connect = (url: string) => new WebSocket(url)')
    write(`${web}/hooks/useTicketedWebSocket.ts`, 'export const ticket = { webSocketTicketProvider: () => null }')
    write(`${web}/features/notify/NotificationInboxProvider.tsx`, 'export const unread = (sdk: { getUnreadCount(): number }) => sdk.getUnreadCount()')
    write(`${web}/hooks/useEventSubscription.ts`, 'export const stream = (sdk: { eventWebSocketUrl(): string }) => sdk.eventWebSocketUrl()')
    write(`${web}/features/demo/Valid.tsx`, `export const view = <iframe title="Tool" sandbox="allow-scripts" />
      export const stateClass = 'data-[state=open]'
      export const rows = [1, 2].map(id => <div key={id}>{id}</div>)`)
    lint(0)

    write(`${web}/features/demo/BadBoundaries.tsx`, `export { Line } from 'recharts'
      export { Checkbox } from '@radix-ui/react-checkbox'
      export { useUrlPage } from '../../hooks/useUrlPage'
      export const makeSocket = () => new globalThis.WebSocket('')
      export const makeOtherSocket = () => new WebSocket('')
      export const color = '#aabbcc'
      export const spacing = \`h-[24px]\`
      export const read = (sdk: { getUnreadCount(): number }) => sdk.getUnreadCount()
      export const connect = (sdk: { eventWebSocketUrl(): string }) => sdk.eventWebSocketUrl()
      export const ticket = (sdk: { webSocketTicketProvider(): string }) => sdk.webSocketTicketProvider()
      export const issue = (sdk: { issueWebSocketTicket(): string }) => sdk.issueWebSocketTicket()`)
    write(`${web}/layouts/main/BadFeatureDependency.tsx`, "export { view } from '../../features/demo/Valid'")
    write(`${web}/features/demo/BadReact.tsx`, `import { useEffect, useState } from 'react'
      import * as dom from 'react-dom'
      export const legacy = () => dom.flushSync(() => {})
      export const badFrame = <iframe sandbox="allow-scripts allow-same-origin" />
      export const badHtml = <div dangerouslySetInnerHTML={{ __html: '' }}>child</div>
      export const children = <div children="first">second</div>
      export const rows = [1, 2].map(id => <div>{id}</div>)
      export function BadHooks({ id }: { id: number }) {
        const [value, setValue] = useState(0)
        if (id) useState(false)
        useEffect(() => { setValue(id) }, [])
        return <div>{value}</div>
      }
      export function BadRender() {
        const [value, setValue] = useState(0)
        setValue(1)
        return <div>{value}</div>
      }`)
    lint(1,
      /shared chart components/, /design system components/, /useUrlState/,
      /BadBoundaries\.tsx:4:.*no-restricted-globals/, /BadBoundaries\.tsx:5:.*no-restricted-globals/,
      /CSS color token/, /theme token/, /notification inbox owner/, /useEventSubscription/,
      /manage path-bound tickets/, /issuing WebSocket tickets/, /reusable app layers must not import features/,
      /legacy-react-dom/, /iframe-sandbox/, /no-danger-with-children/, /jsx-children/, /jsx-key/,
      /rules-of-hooks/, /exhaustive-deps/, /set-state-in-effect/, /set-state-in-render/,
    )
    rmSync(join(root, `${web}/features/demo/BadBoundaries.tsx`))
    rmSync(join(root, `${web}/features/demo/BadReact.tsx`))
    rmSync(join(root, `${web}/layouts/main/BadFeatureDependency.tsx`))
    write(`${web}/features/demo/BadText.tsx`, `import { hydrate as boot } from 'react-dom'
      export const start = boot
      export const strayDollar = <div>Value: \u0024{1}</div>
      export const straySemicolon = <div><span />;</div>
      export const keyAfterSpread = [1].map(id => <div {...{ title: '' }} key={id} />)
      export const namespace = <svg:path />
      export const unsafeLink = <a href="javascript:alert(1)">link</a>
      export const invalidVoid = <input>child</input>`)
    lint(1, /react-dom\.hydrate/, /leaked template delimiter/, /leaked semicolon/, /jsx-key/,
      /no-namespace/, /jsx-no-script-url/, /void-dom-elements-no-children/)
    rmSync(join(root, `${web}/features/demo/BadText.tsx`))
    write(`${web}/features/demo/ValidText.tsx`, `export const cost = <div>\u0024{1}</div>
      export const escaped = <div>&#36;{1}</div>
      export const propChildren = <div children="text">{/* comment */}</div>
      export const value = (object: { flushSync(): void }) => object.flushSync()
      export const className = 'aria-[expanded=true]'
      export const color = 'var(--color-primary)'`)
    // The children-prop style warning is also part of the existing gate.
    lint(1, /no-children-prop/)
    write(`${web}/features/demo/ValidText.tsx`, `export const cost = <div>\u0024{1}</div>
      export const escaped = <div>&#36;{1}</div>
      export const value = (object: { flushSync(): void }) => object.flushSync()
      export const className = 'aria-[expanded=true]'
      export const color = 'var(--color-primary)'`)
    lint(0)
    write(`${web}/features/demo/ComputedSandbox.tsx`, `const flags = 'allow-scripts allow-same-origin'
      export const direct = <iframe sandbox={flags} />
      const scripts = 'allow-scripts'
      const attrs = { sandbox: scripts + ' allow-same-origin' }
      export const spread = <iframe {...attrs} />
      const typed = 'allow-scripts allow-same-origin' as const
      export const assertion = <iframe sandbox={typed} />
      export const template = <iframe sandbox={\u0060\u0024{scripts} allow-same-origin\u0060} />
      const empty = null as { title?: string } | null
      const absent = undefined as { title?: string } | undefined
      export const afterNull = <iframe sandbox="allow-scripts allow-same-origin" {...empty} />
      export const afterUndefined = <iframe sandbox="allow-scripts allow-same-origin" {...absent} />
      export const dynamic = (props: { title: string }) => <iframe sandbox={flags} {...props} />`)
    lint(1, /ComputedSandbox\.tsx:2:.*iframe-sandbox/, /ComputedSandbox\.tsx:5:.*iframe-sandbox/,
      /ComputedSandbox\.tsx:7:.*iframe-sandbox/, /ComputedSandbox\.tsx:8:.*iframe-sandbox/,
      /ComputedSandbox\.tsx:11:.*iframe-sandbox/, /ComputedSandbox\.tsx:12:.*iframe-sandbox/,
      /ComputedSandbox\.tsx:13:.*iframe-sandbox/)
    write(`${web}/features/demo/ComputedSandbox.tsx`, `const safe = { sandbox: 'allow-scripts' } as const
      export const spread = <iframe {...safe} />
      export const override = <iframe {...{sandbox: 'allow-scripts allow-same-origin'}} sandbox="allow-forms" />
      export function Parent() {
        function Child() { return <span>child</span> }
        return <Child />
      }`)
    lint(0)
    write(`${ui}/components/BadPrimitive.tsx`, "export { Checkbox } from '@radix-ui/react-checkbox'")
    lint(1, /named primitive from radix-ui/)
    rmSync(join(root, `${ui}/components/BadPrimitive.tsx`))
    write(`${web}/features/demo/UnusedDirective.ts`, '// oxlint-disable-next-line no-debugger\nexport const ok = 1')
    lint(1, /Unused oxlint-disable directive/)
  } finally {
    assert.equal(dirname(root), temp)
    rmSync(root, { recursive: true })
  }
})
