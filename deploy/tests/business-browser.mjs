import assert from 'node:assert/strict'
import { mkdir, readdir, readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'

const [debuggerUrl, origin, evidence, workflow, ...inputs] = process.argv.slice(2)
const [contestId, problemId, practicalSeq] = inputs
assert(debuggerUrl && origin && evidence && process.env.ACCEPTANCE_PASSWORD)
assert(['business', 'theory', 'experiment-contest', 'experiment-release', 'student-chain'].includes(workflow))
assert(inputs.length === (workflow === 'theory' ? 2 : 3) && inputs.every(Boolean))
const socket = new WebSocket(debuggerUrl)
await new Promise((resolve, reject) => {
  socket.addEventListener('open', resolve, { once: true })
  socket.addEventListener('error', reject, { once: true })
})
let sequence = 0
const pending = new Map()
const requests = []
const requestMethods = new Map()
const roles = new Map()
const browserContexts = new Map()
const handshakes = []
const frames = []
const connections = []
const outbound = []
const clicks = []
const browserErrors = []
const apiReads = new Map()
const networkHeadersReady = new Set()
const editorContexts = new Set()
const editorSockets = new Set()
const editorAccess = { redirected: false, connected: false }
socket.addEventListener('message', ({ data }) => {
  const message = JSON.parse(data)
  if (process.env.ACCEPTANCE_EDITOR) {
    const { context, executionContextId, requestId, request, redirectResponse, response, url } = message.params ?? {}
    if (message.method === 'Runtime.executionContextCreated' && context.origin === 'https://tools.chaimir.io' && context.auxData?.isDefault) editorContexts.add(context.id)
    if (message.method === 'Runtime.executionContextDestroyed') editorContexts.delete(executionContextId)
    if (message.method === 'Network.requestWillBeSent' && redirectResponse?.status === 302 &&
      request.url.startsWith('https://tools.chaimir.io/') && new URL(redirectResponse.url).searchParams.has('ticket') &&
      !new URL(request.url).searchParams.has('ticket')) editorAccess.redirected = true
    if (message.method === 'Network.webSocketCreated' && url.startsWith('wss://tools.chaimir.io/')) editorSockets.add(requestId)
    if (message.method === 'Network.webSocketHandshakeResponseReceived' && editorSockets.has(requestId) && response.status === 101) editorAccess.connected = true
  }
  if (message.id) {
    const call = pending.get(message.id)
    if (!call) return
    pending.delete(message.id)
    clearTimeout(call.timer)
    if (message.error) call.reject(new Error(message.error.message))
    else call.resolve(message.result)
  } else if (message.method === 'Network.requestWillBeSent') {
    requestMethods.set(message.sessionId + ':' + message.params.requestId, message.params.request.method)
    const path = new URL(message.params.request.url).pathname
    if (path.startsWith('/api/')) {
      const key = message.sessionId + ':' + message.params.requestId
      const request = { role: roles.get(message.sessionId), path, method: message.params.request.method, state: 'started', started: message.params.timestamp, headersReady: networkHeadersReady.has(key) }
      outbound.push(request)
      apiReads.set(key, request)
    }
  } else if (message.method === 'Network.requestWillBeSentExtraInfo') {
    const key = message.sessionId + ':' + message.params.requestId
    networkHeadersReady.add(key)
    const request = apiReads.get(key)
    if (request) request.headersReady = true
  } else if (message.method === 'Network.responseReceived') {
    const response = message.params.response
    const path = new URL(response.url).pathname
    if (path.startsWith('/api/')) requests.push({ role: roles.get(message.sessionId), path, method: requestMethods.get(message.sessionId + ':' + message.params.requestId), status: response.status, time: message.params.timestamp })
  } else if (message.method === 'Network.loadingFinished' || message.method === 'Network.loadingFailed') {
    const request = apiReads.get(message.sessionId + ':' + message.params.requestId)
    if (request) {
      request.state = message.method === 'Network.loadingFinished' ? 'finished' : 'failed'
      if (message.params.errorText) request.error = message.params.errorText
    }
  } else if (message.method === 'Runtime.exceptionThrown') {
    browserErrors.push({ role: roles.get(message.sessionId), text: message.params.exceptionDetails.text, description: message.params.exceptionDetails.exception?.description })
  } else if (message.method === 'Runtime.consoleAPICalled' && ['error', 'warning'].includes(message.params.type)) {
    browserErrors.push({ role: roles.get(message.sessionId), type: message.params.type, description: message.params.args.map(argument => argument.description ?? argument.value).join(' ') })
  } else if (message.method === 'Network.webSocketHandshakeResponseReceived') {
    handshakes.push({ role: roles.get(message.sessionId), connection: message.params.requestId, status: message.params.response.status, time: message.params.timestamp })
  } else if (message.method === 'Network.webSocketClosed') {
    connections.push({ role: roles.get(message.sessionId), connection: message.params.requestId, kind: 'closed', time: message.params.timestamp })
  } else if (message.method === 'Network.webSocketFrameReceived' && message.params.response.opcode === 8) {
    const payload = Buffer.from(message.params.response.payloadData, 'base64')
    const reason = payload.subarray(2).toString()
    connections.push({ role: roles.get(message.sessionId), connection: message.params.requestId, kind: 'closing', time: message.params.timestamp, code: payload.length >= 2 ? payload.readUInt16BE() : undefined, reason: ['session_replaced', 'session_revoked'].includes(reason) ? reason : undefined })
  } else if (message.method === 'Network.webSocketFrameReceived' && message.params.response.opcode === 1) {
    let frame
    try { frame = JSON.parse(message.params.response.payloadData) } catch { return }
    if (frame?.type === 'ready' && typeof frame.inbox_topic === 'string') {
      frames.push({ role: roles.get(message.sessionId), connection: message.params.requestId, time: message.params.timestamp, kind: 'ready', topic: frame.inbox_topic })
    } else if (typeof frame?.topic === 'string' && frame.payload?.type === 'unread') {
      frames.push({ role: roles.get(message.sessionId), connection: message.params.requestId, time: message.params.timestamp, kind: 'unread', topic: frame.topic, keys: Object.keys(frame.payload) })
    }
  }
})
function call(method, params = {}, sessionId) {
  return new Promise((resolve, reject) => {
    const id = ++sequence
    const timer = setTimeout(() => {
      pending.delete(id)
      reject(new Error(`CDP timeout: ${method}`))
    }, 10000)
    pending.set(id, { resolve, reject, timer })
    socket.send(JSON.stringify({ id, method, params, sessionId }))
  })
}
async function page(role) {
  const { browserContextId } = await call('Target.createBrowserContext')
  const { targetId } = await call('Target.createTarget', { url: 'about:blank', browserContextId })
  const { sessionId } = await call('Target.attachToTarget', { targetId, flatten: true })
  roles.set(sessionId, role)
  browserContexts.set(sessionId, browserContextId)
  await call('Page.enable', {}, sessionId)
  await call('Network.enable', {}, sessionId)
  await call('Runtime.enable', {}, sessionId)
  return sessionId
}
async function inboxFrame(role, kind, after = 0) {
  const deadline = Date.now() + 10000
  while (Date.now() < deadline) {
    const frame = frames.slice(after).find(item => item.role === role && item.kind === kind)
    if (frame) return frame
    await delay(100)
  }
  const tickets = outbound.filter(request => request.role === role && request.path === '/api/v1/auth/ws-ticket')
  throw new Error(`Missing real inbox WebSocket ${role} ${kind}; tickets=${JSON.stringify(tickets)}; handshakes=${JSON.stringify(handshakes)}`)
}
async function evaluate(session, expression) {
  const result = await call('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true }, session)
  assert(!result.exceptionDetails, JSON.stringify({
    text: result.exceptionDetails?.text,
    exception: result.exceptionDetails?.exception?.description,
    expression,
  }))
  return result.result.value
}
async function until(session, label, expression, timeout = 30000) {
  const deadline = Date.now() + timeout
  while (Date.now() < deadline) {
    const value = await evaluate(session, expression)
    if (value) return value
    await delay(100)
  }
  throw new Error(`Browser timed out: ${label}; ${await evaluate(session, 'JSON.stringify({url:location.pathname,readyState:document.readyState,visibility:document.visibilityState,text:document.body.innerText})')}; errors=${JSON.stringify(browserErrors)}; reads=${JSON.stringify(outbound.filter(request => request.role === roles.get(session)).slice(-15))}`)
}
async function navigate(session, path) {
  await call('Page.bringToFront', {}, session)
  await call('Page.navigate', { url: origin + path }, session)
}
async function click(session, expression) {
  await call('Page.bringToFront', {}, session)
  await call('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 0, y: 0 }, session)
  const deadline = Date.now() + 10000
  let previous
  let point
  let stableSince
  const token = ++sequence
  while (Date.now() < deadline) {
    point = await evaluate(session, `(() => { const element = ${expression}; if (!element || element.disabled || element.getAttribute('aria-disabled') === 'true') return; element.scrollIntoView({block:'center',behavior:'instant'}); const r = element.getBoundingClientRect(); const x = r.x+r.width/2, y = r.y+r.height/2; if (!r.width || !r.height || !element.contains(document.elementFromPoint(x, y))) return; return {x,y}; })()`)
    if (point) await call('Input.dispatchMouseEvent', { type: 'mouseMoved', ...point }, session)
    if (point && previous && Math.abs(point.x - previous.x) < 0.5 && Math.abs(point.y - previous.y) < 0.5) {
      stableSince ??= Date.now()
      if (Date.now() - stableSince >= 240) break
    } else {
      stableSince = undefined
    }
    previous = point
    point = undefined
    await delay(80)
  }
  assert(point, 'Browser action target was missing, covered or moving: ' + expression)
  const armed = await evaluate(session, `(() => { const element = ${expression}; if (!element || element.disabled || element.getAttribute('aria-disabled') === 'true' || !element.contains(document.elementFromPoint(${point.x}, ${point.y}))) return false; const eventType = element.matches('[aria-haspopup],[role=combobox],[role=option],[role=menuitem]') ? 'pointerdown' : 'click'; const record = {token:${token}, expected:element.textContent.trim(), label:element.getAttribute('aria-label'), event:eventType, matched:false}; window.acceptanceClick = record; window.addEventListener(eventType, event => { record.actual = event.target instanceof Element ? event.target.closest('button,a,[role=option],[role=menuitem]')?.textContent.trim() : undefined; record.matched = element === event.target || element.contains(event.target); record.trusted = event.isTrusted; }, {capture:true,once:true}); return true; })()`)
  assert(armed, 'Browser action target changed before mouse press: ' + expression)
  await call('Input.dispatchMouseEvent', { type: 'mousePressed', ...point, button: 'left', clickCount: 1 }, session)
  await call('Input.dispatchMouseEvent', { type: 'mouseReleased', ...point, button: 'left', clickCount: 1 }, session)
  const record = await evaluate(session, 'window.acceptanceClick')
  clicks.push({ role: roles.get(session), expression, ...record })
  assert(record?.token === token && record.matched && record.trusted, 'Browser mouse click missed its target: ' + JSON.stringify({ expression, point, record }))
}
async function type(session, selector, text) {
  await click(session, `document.querySelector(${JSON.stringify(selector)})`)
  await call('Input.insertText', { text }, session)
}
async function screenshot(session, name) {
  await evaluate(session, "(async () => { const animations = document.getAnimations().filter(animation => animation.playState === 'running' && Number.isFinite(animation.effect?.getComputedTiming().endTime)); await Promise.all(animations.map(animation => animation.finished.catch(() => undefined))); await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))); return true; })()")
  const { data } = await call('Page.captureScreenshot', { format: 'png' }, session)
  await writeFile(join(evidence, name + '.png'), Buffer.from(data, 'base64'))
}
async function login(session, account, role) {
  const beforeLogin = frames.length
  await navigate(session, '/auth/login?view=account')
  await until(session, 'account login form', `Boolean(document.querySelector('input[autocomplete="username"]'))`)
  await type(session, 'input[autocomplete="organization"]', 'acceptance-chainlab')
  await type(session, 'input[autocomplete="username"]', account)
  await type(session, 'input[autocomplete="current-password"]', process.env.ACCEPTANCE_PASSWORD)
  await click(session, `document.querySelector('button[type="submit"]')`)
  await until(session, role + ' password login', `location.pathname.startsWith('/${role}/')`)
  await until(session, role + ' navigation shell', "Boolean(document.querySelector('nav[aria-label=主导航]'))")
  await inboxFrame(roles.get(session), 'ready', beforeLogin)
}
async function inbox(session, role) {
  const beforeNavigation = frames.length
  await navigate(session, `/${role}/notifications`)
  const title = '竞赛安全暂停'
  await until(session, role + ' safety inbox', `document.body.innerText.includes(${JSON.stringify(title)})`)
  const ready = await inboxFrame(role, 'ready', beforeNavigation)
  const beforeRead = frames.length
  await evaluate(session, "window.acceptanceSidebar = document.querySelector('nav[aria-label=主导航]'); true")
  const notice = `Array.from(document.querySelectorAll('button')).find(element => element.textContent.includes(${JSON.stringify(title)}))`
  await screenshot(session, role + '-safety-inbox')
  await click(session, notice)
  await until(session, role + ' notice navigation', `location.pathname === '/${role}/contests/${contestId}'`)
  await until(session, role + ' paused contest detail', `document.body.innerText.includes('安全') && document.body.innerText.includes('暂停')`)
  const hint = await inboxFrame(role, 'unread', beforeRead)
  assert.equal(hint.topic, ready.topic, 'Inbox read hint crossed its assigned personal topic')
  assert.deepEqual(hint.keys, ['type'], 'Inbox hint included derived state')
  assert.equal(hint.connection, ready.connection, 'Inbox read hint arrived through a replacement connection')
  assert(!connections.some(item => item.connection === ready.connection && item.kind === 'closed'), 'Page navigation released the shared inbox connection')
  assert(await evaluate(session, "document.querySelector('nav[aria-label=主导航]') === window.acceptanceSidebar && Boolean(window.acceptanceSidebar)"), 'Page navigation replaced the daily navigation shell')
}
async function contestEnvironmentRecovery(session) {
  const path = `/api/v1/contest/contests/${contestId}/problems/${practicalSeq}/env`
  const before = outbound.length
  const prepare = "Array.from(document.querySelectorAll('button')).find(button => button.textContent.includes('准备实操环境'))"
  await navigate(session, `/student/contests/${contestId}/workspace?problem=${practicalSeq}`)
  await until(session, 'contest environment read failure', `Boolean(document.querySelector('[role=alert] button') && document.body.innerText.includes('重新加载'))`)
  assert(!await evaluate(session, `Boolean(${prepare})`), 'A failed read offered environment creation')
  await screenshot(session, 'student-environment-read-failed')
  console.log('WAITING_FOR_ENV_READ_RETRY')
  const retry = await new Promise(resolve => process.stdin.once('data', resolve))
  process.stdin.pause()
  assert.equal(retry.toString().trim(), 'RETRY_ENV_READ')
  await clickText(session, '[role=alert] button', '重新加载')
  await until(session, 'missing environment after retry', `Boolean(${prepare} && !(${prepare}).disabled)`)
  const attempts = outbound.slice(before).filter(row => row.role === 'student' && row.path === path)
  assert.deepEqual(attempts.map(row => row.method), ['GET', 'GET'])
  await screenshot(session, 'student-environment-recovered')
  console.log('PASS M8 environment read failure and retry without creating a sandbox')
}
async function authorizationGate(session) {
  const intercepted = Promise.withResolvers()
  const deadline = setTimeout(() => intercepted.reject(new Error('Route authorization was not requested')), 10000)
  const onRequest = ({ data }) => {
    const message = JSON.parse(data)
    if (message.method === 'Fetch.requestPaused' && message.sessionId === session) intercepted.resolve(message.params.requestId)
  }
  socket.addEventListener('message', onRequest)
  try {
    await call('Fetch.enable', { patterns: [{ urlPattern: origin + '/api/v1/me', requestStage: 'Request' }] }, session)
    const before = outbound.length
    const beforeFrames = frames.length
    await evaluate(session, "window.acceptanceSidebar = document.querySelector('nav[aria-label=主导航]'); true")
    await click(session, "Array.from(document.querySelectorAll('a')).find(element => element.getAttribute('href') === '/teacher/grades')")
    const requestId = await intercepted.promise
    clearTimeout(deadline)
    assert(await evaluate(session, "document.querySelector('nav[aria-label=主导航]') === window.acceptanceSidebar && location.pathname === '/teacher/contests/" + contestId + "'"), 'Pending route authorization replaced the verified page')
    const trace = 'acceptance-route-authorization'
    await call('Fetch.fulfillRequest', { requestId, responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: 'application/json' }], body: Buffer.from(JSON.stringify({ code: '13027', message: '验收授权读取拒绝', trace_id: trace, data: null })).toString('base64') }, session)
    await until(session, 'route authorization denial', "document.body.innerText.includes('验收授权读取拒绝') && document.body.innerText.includes('重新校验')")
    assert.equal(await evaluate(session, 'document.body.innerText.split(' + JSON.stringify(trace) + ').length - 1'), 1)
    assert(!outbound.slice(before).some(row => row.role === 'teacher' && (row.path.startsWith('/api/v1/grade-center/') || row.path.startsWith('/api/v1/teaching/courses'))), 'Denied route mounted its business page')
    await call('Fetch.disable', {}, session)
    await click(session, "Array.from(document.querySelectorAll('button')).find(element => element.textContent.includes('重新校验'))")
    await until(session, 'route authorization retry', "Boolean(document.querySelector('h1')) && document.querySelector('h1').textContent === '成绩报送'")
    await inboxFrame('teacher', 'ready', beforeFrames)
    await writeFile(join(evidence, 'browser-authorization.json'), JSON.stringify({ pending_page_retained: true, failed_page_blocked: true, trace_once: true, retry: 'passed' }, null, 2))
  } finally {
    clearTimeout(deadline)
    socket.removeEventListener('message', onRequest)
    await call('Fetch.disable', {}, session)
  }
}
async function revokedImageBlocksRecovery(session, contestId) {
  const path = `/teacher/contests/${contestId}`
  for (let visit = 0; visit < 3; visit++) {
    const before = requests.length
    await navigate(session, path)
    await until(session, 'paused teacher contest detail', `document.body.innerText.includes('赛事因镜像安全撤销而暂停') && Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '补时恢复')`)
    assert(requests.slice(before).some(row => row.role === 'teacher' && row.path === '/api/v1/me' && row.status === 200), 'Reopening the teacher page must verify its session')
  }
  const before = requests.length
  await click(session, `Array.from(document.querySelectorAll('button')).find(button => button.textContent.trim() === '补时恢复')`)
  await until(session, 'compensation confirmation dialog', `document.body.innerText.includes('补时并恢复赛事') && Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '确认处理')`)
  await click(session, `Array.from(document.querySelectorAll('button')).find(button => button.textContent.trim() === '确认处理')`)
  await until(session, 'revoked image blocks contest recovery', `document.body.innerText.includes('竞赛环境暂时无法准备')`)
  assert(requests.slice(before).some(row => row.method === 'POST' && row.path === `/api/v1/contest/contests/${contestId}/safety-resolution`), 'Safety recovery confirmation did not call the real M8 endpoint')
  assert(await evaluate(session, `document.body.innerText.includes('赛事因镜像安全撤销而暂停')`), 'The UI hid the active safety pause after recovery validation failed')
  await screenshot(session, 'teacher-recovery-blocked-by-revoked-image')
}
async function clickText(session, selector, text, exact = true) {
  const value = JSON.stringify(text)
  const match = exact
    ? 'element.textContent.trim() === ' + value
    : 'element.textContent.includes(' + value + ')'
  const expression = 'Array.from(document.querySelectorAll(' + JSON.stringify(selector) + ')).find(element => !element.disabled && element.getClientRects().length > 0 && (' + match + '))'
  await click(session, expression)
}
async function controlKey(session, key) {
  const code = key.toUpperCase()
  for (const type of ['rawKeyDown', 'keyUp']) {
    await call('Input.dispatchKeyEvent', { type, key, code: 'Key' + code, windowsVirtualKeyCode: code.charCodeAt(0), modifiers: 2 }, session)
  }
}
async function replaceText(session, selector, text) {
  await click(session, 'document.querySelector(' + JSON.stringify(selector) + ')')
  await controlKey(session, 'a')
  await call('Input.insertText', { text }, session)
  await until(session, 'text replacement in ' + selector, `(() => {
    const element = document.querySelector(${JSON.stringify(selector)})
    return (element?.value ?? element?.textContent) === ${JSON.stringify(text)}
  })()`)
}
async function waitRequest(method, path, label, timeout = 30000, session) {
  const deadline = Date.now() + timeout
  while (Date.now() < deadline) {
    const match = requests.find((request) => request.method === method && request.path === path && request.status >= 200 && request.status < 300)
    if (match) return match
    await delay(100)
  }
  const page = session ? await evaluate(session, "JSON.stringify({url: location.href, alerts: Array.from(document.querySelectorAll('[role=alert]')).map(element => element.textContent.trim()), values: ['#wizard-name','#wizard-description','#wizard-course'].map(selector => { const element=document.querySelector(selector); return element ? {selector,value:element.value || element.textContent.trim()} : null }), buttons: Array.from(document.querySelectorAll('button')).filter(button => button.textContent.includes('保存并进入下一步')).map(button => ({text:button.textContent.trim(),disabled:button.disabled,focused:document.activeElement===button}))})") : ''
  throw new Error('Browser request timed out: ' + label + '; ' + JSON.stringify(requests.slice(-30)) + '; page=' + page)
}
async function verifyEditor(student, hash) {
  await clickText(student, '[role=tab]', 'code-server')
  await writeFile(process.env.ACCEPTANCE_EDITOR, '')
  let state
  let editing
  const deadline = Date.now() + 75000
  while (Date.now() < deadline) {
    for (const contextId of editorContexts) {
      if (editing && editing !== contextId) continue
      const result = await call('Runtime.evaluate', { contextId, returnByValue: true, expression: `(() => {
        if (!document.querySelector('.monaco-workbench')) return
        const file = Array.from(document.querySelectorAll('.monaco-list-row')).find(row => row.innerText.includes('contract.txt'))
        const editor = document.querySelector('.monaco-editor')
        if (file && !editor?.querySelector('.view-lines')?.textContent) file.click()
        const text = editor?.querySelector('.view-lines')?.textContent
        const match = document.title.includes('contract.txt') && text === ${JSON.stringify(hash)}
        const line = editor?.querySelector('.view-line')?.getBoundingClientRect()
        const point = line && { x: line.left + 10, y: line.top + line.height / 2 }
        return { file: !!file, title: document.title, point, match, modified: text === ${JSON.stringify('editor-' + hash)},
          dirty: !!document.querySelector('.tab.active.dirty'), focused: !!editor?.contains(document.activeElement) }
      })()` }, student).catch(error => {
        if (!error.message.includes('Cannot find context')) throw error
      })
      if (!result) continue
      assert(!result.exceptionDetails, result.exceptionDetails?.exception?.description)
      if (!result.result.value) continue
      state = result.result.value
      if (!editing && state.match && state.point && editorAccess.redirected && editorAccess.connected) {
        const frame = await evaluate(student, `document.querySelector('[role=tabpanel][data-state=active] iframe').getBoundingClientRect().toJSON()`)
        for (const type of ['mousePressed', 'mouseReleased']) {
          await call('Input.dispatchMouseEvent', { type, x: frame.x + state.point.x, y: frame.y + state.point.y, button: 'left', clickCount: 1 }, student)
        }
        editing = contextId
        await screenshot(student, 'student-editor')
        await controlKey(student, 'a')
        await call('Input.insertText', { text: 'editor-' + hash }, student)
        await controlKey(student, 's')
      } else if (editing && state.modified && !state.dirty) {
        await screenshot(student, 'student-editor-saved')
        await writeFile(join(evidence, 'editor.json'), JSON.stringify({ ...editorAccess, opened: true, ...state }, null, 2))
        console.log('PASS code-server recovery, ticket redirect, WebSocket, opened shared transaction and saved edit')
        return
      }
    }
    await delay(300)
  }
  await screenshot(student, 'editor-failed')
  throw new Error('Editor recovery failed ' + JSON.stringify({state, editorAccess, contexts: editorContexts.size, requests: requests.slice(-6)}))
}

async function studentChain(experimentId, instanceId, runtime) {
  const student = await page('student')
  await login(student, 'S20260001', 'student')
  await navigate(student, `/student/experiments/${experimentId}/workspace?instance=${instanceId}`)
  await until(student, 'student sandbox', `Array.from(document.querySelectorAll('[role=tab]')).some(t => t.textContent.includes('链操作'))`)
  await clickText(student, '[role=tab]', 'code-server')
  await until(student, 'unavailable web tool', `document.body.innerText.includes('暂时读不到工具状态')`)
  assert(!await evaluate(student, `document.querySelector('[role=tabpanel][data-state=active] iframe') !== null`))
  await clickText(student, '[role=tab]', '链操作')
  const panel = '[role=tabpanel][data-state=active]'
  await until(student, 'frozen runtime', `document.querySelector('${panel} [role=combobox]')?.textContent.trim() === ${JSON.stringify(runtime)}`)
  await clickText(student, panel + ' button', '发起交易')
  const payload = JSON.stringify({ target_ref: 'sample', data: '0x4321' })
  await replaceText(student, panel + ' textarea', payload)
  await clickText(student, panel + ' button', '部署合约')
  assert.deepEqual(JSON.parse(await evaluate(student, `document.querySelector('${panel} textarea').value`)), {})
  await clickText(student, panel + ' button', '查询链上状态')
  await replaceText(student, panel + ' input', 'blockNumber')
  await clickText(student, panel + ' button', '执行')
  const query = await until(student, 'block number', `document.querySelector('${panel} pre')?.textContent`)
  await clickText(student, panel + ' button', '发起交易')
  assert.equal(await evaluate(student, `document.querySelector('${panel} textarea').value`), payload)
  await clickText(student, panel + ' button', '执行')
  const transaction = await until(student, 'named transaction', `document.querySelector('${panel} pre')?.textContent`)
  const { receipt } = JSON.parse(transaction)
  assert.equal(parseInt(receipt.blockNumber, 16), Number(JSON.parse(query).block_number) + 1)
  await screenshot(student, 'student-chain')
  await clickText(student, '[role=tab]', '工具命令')
  await clickText(student, panel + ' button', `填入 ${runtime} 的发起交易结果`)
  const stdin = `document.querySelector('${panel} textarea').value`
  assert.equal(await evaluate(student, stdin), transaction)
  await clickText(student, panel + ' button', '执行')
  const output = await until(student, 'Gas summary', `document.querySelector('${panel} pre')?.textContent`)
  assert(output.endsWith('[结束状态 0]'), output)
  const summary = JSON.parse(output.slice(0, output.lastIndexOf('[')))
  const gas = parseInt(receipt.gasUsed, 16)
  assert.deepEqual(summary, {count: 1, total: gas, min: gas, max: gas, mean: gas})
  await screenshot(student, 'student-gas')
  await writeFile(join(evidence, 'gas.json'), JSON.stringify(summary, null, 2))
  await replaceText(student, panel + ' textarea', '{}')
  assert(!await evaluate(student, `document.querySelector('${panel} pre') !== null`))
  await clickText(student, panel + ' button', '执行')
  const invalid = await until(student, 'rejected receipt', `document.querySelector('${panel} pre')?.textContent`)
  assert(invalid.includes('gasUsed') && !invalid.endsWith('[结束状态 0]'), invalid)
  await clickText(student, panel + ' button', `填入 ${runtime} 的发起交易结果`)
  assert.equal(await evaluate(student, stdin), transaction)
  assert(!await evaluate(student, `document.querySelector('${panel} pre') !== null`))
  await clickText(student, '[role=tab]', '代码')
  await clickText(student, '[aria-label="工作区目录"] button', 'contract.txt', false)
  const editor = '[aria-label="contract.txt"]'
  await until(student, 'shared contract address', `document.querySelector('${editor}')?.textContent === ${JSON.stringify(receipt.to.toLowerCase())}`)
  await replaceText(student, editor, receipt.transactionHash)
  await clickText(student, panel + ' button', '写入')
  await until(student, 'transaction written', `document.body.innerText.includes('已写入工作区')`)
  await screenshot(student, 'student-workspace')
  await writeFile(join(evidence, 'receipt.json'), JSON.stringify(receipt, null, 2))
  if (process.env.ACCEPTANCE_EDITOR) {
    await verifyEditor(student, receipt.transactionHash)
    await clickText(student, '[role=tab]', '代码')
    await replaceText(student, editor, 'stale draft')
    await clickText(student, panel + ' button', '写入')
    await until(student, 'stale write rejected', `document.body.innerText.includes('工作区已更新，当前修改已保留')`)
    assert.equal(await evaluate(student, `document.querySelector('${editor}').textContent`), 'stale draft')
    await screenshot(student, 'student-conflict')
    await clickText(student, panel + ' button', '重新读取文件')
    await clickText(student, 'button', '放弃修改并重新读取')
    await until(student, 'editor edit after reload', `document.querySelector('${editor}')?.textContent === ${JSON.stringify('editor-' + receipt.transactionHash)}`)
    console.log('PASS stale draft retained on conflict and explicit reload restored code-server edit')
  }
  console.log('PASS student workspace query, per-action drafts, named transaction and shared file write')
}

async function repairExperimentDraft(experimentId, code, version) {
  const teacher = await page('teacher')
  await login(teacher, 'T20260002', 'teacher')
  const path = `/teacher/experiments/${experimentId}`
  const api = `/api/v1/experiment/experiments/${experimentId}`
  const original = JSON.stringify(`ledger: ${code} · ${version}`)
  const peer = JSON.stringify(`peer: ${code} · ${version}`)
  await navigate(teacher, path)
  await until(teacher, 'frozen version in historical draft', `document.body.innerText.includes(${original}) && document.body.innerText.includes(${peer}) && document.body.innerText.includes('gas-profiler')`)
  const opened = outbound.length
  const preview = '/api/v1/sandbox/catalog/composition-preview'
  await clickText(teacher, 'button', '编辑')
  const unavailable = [`原运行时 ${code} 已不可选`, `原镜像版本 ${version} 已不可选`]
  await until(teacher, 'unavailable version in editor', `${JSON.stringify(unavailable)}.some(text => document.querySelector('[role=dialog]')?.innerText.includes(text))`)
  await until(teacher, 'invalid environment cannot be saved', `[...document.querySelectorAll('[role=dialog] button')].some(b => b.innerText === '保存环境' && b.disabled)`)
  await screenshot(teacher, 'teacher-unavailable-version')
  assert(!outbound.slice(opened).some(r => r.path === preview), 'Editor previewed a known revoked version')
  await click(teacher, `document.querySelector('button[aria-label="移除运行时实例 ledger"]')`)
  await until(teacher, 'remaining revoked peer blocks save', `document.querySelector('#env-runtime-0-instance')?.value === 'peer' && !document.querySelector('#env-runtime-1-instance') && [...document.querySelectorAll('[role=dialog] button')].some(b => b.innerText === '保存环境' && b.disabled)`)
  await screenshot(teacher, 'teacher-remaining-peer')
  assert(!outbound.slice(opened).some(r => r.path === preview), 'Editor previewed the remaining revoked peer')
  const before = requests.length
  await click(teacher, `document.querySelector('button[aria-label="移除运行时实例 peer"]')`)
  await until(teacher, 'workspace and Gas preview', `document.querySelector('[role=dialog]')?.innerText.includes('当前组件无需额外连接') && !document.querySelector('#env-runtime-0-instance')`)
  assert.equal(requests.slice(before).filter(r => r.path === preview && r.method === 'POST' && r.status === 200).length, 1)
  await clickText(teacher, '[role=dialog] button', '保存环境')
  await until(teacher, 'chain removed from draft', `!document.querySelector('[role=dialog]') && !document.body.innerText.includes(${original}) && !document.body.innerText.includes(${peer})`)
  await clickText(teacher, 'button', '保存草稿')
  await waitRequest('PATCH', api, 'save repaired draft', 30000, teacher)
  await navigate(teacher, path)
  await until(teacher, 'saved environment after reload', `location.search.includes('step=2') && document.body.innerText.includes('gas-profiler') && !document.body.innerText.includes(${original}) && !document.body.innerText.includes(${peer})`)
  assert(requests.filter(r => r.path === api && r.method === 'GET' && r.status === 200).length >= 2)
  await screenshot(teacher, 'teacher-repaired-draft')
  console.log('PASS teacher reopens revoked draft, removes both unavailable chains separately, previews, saves and reloads Gas tool')
}

async function m7ExperimentWorkflow(teacher, student) {
  const courseName = '区块链系统设计与安全实践'
  const experimentName = 'M7 UI 联动验收 ' + Date.now()
  const firstRequest = requests.length

  await navigate(teacher, '/teacher/experiments/new')
  await until(teacher, 'new experiment wizard', "Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '开始编排')")
  await clickText(teacher, 'button', '开始编排')
  await until(teacher, 'server-owned experiment draft', "location.pathname.startsWith('/teacher/experiments/') && location.pathname !== '/teacher/experiments/new' && Boolean(document.querySelector('#wizard-name'))")
  const experimentId = await evaluate(teacher, "location.pathname.split('/').filter(Boolean).at(-1)")
  assert(experimentId && /^\d+$/.test(experimentId), 'Teacher wizard did not create a numeric M7 draft')
  await replaceText(teacher, '#wizard-name', experimentName)
  await replaceText(teacher, '#wizard-description', '在 Gas 计量与回滚推演中记录一次操作，提交并完成实验报告。')
  await click(teacher, "document.querySelector('label') && Array.from(document.querySelectorAll('label')).find(label => label.textContent.includes('要求学生提交实验报告'))")
  assert(await evaluate(teacher, "Array.from(document.querySelectorAll('[role=checkbox]')).some(box => box.getAttribute('aria-checked') === 'true')"), 'Report requirement checkbox did not become active')
  await click(teacher, "document.querySelector('#wizard-course')")
  await until(teacher, 'seeded course option', "Array.from(document.querySelectorAll('[role=option]')).some(option => option.textContent.trim() === " + JSON.stringify(courseName) + ")")
  await clickText(teacher, '[role=option]', courseName)
  await until(teacher, 'M7 basic information ready to save', "document.querySelector('#wizard-name').value === " + JSON.stringify(experimentName) + " && document.querySelector('#wizard-description').value.includes('Gas 计量与回滚推演') && document.querySelector('#wizard-course').textContent.includes(" + JSON.stringify(courseName) + ") && Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '保存并进入下一步' && !button.disabled)")
  const patchPath = '/api/v1/experiment/experiments/' + experimentId
  await clickText(teacher, 'button', '保存并进入下一步')
  await waitRequest('PATCH', patchPath, 'save M7 basic information and advance wizard', 30000, teacher)
  await until(teacher, 'experiment component step', "new URL(location.href).searchParams.get('step') === '2' && Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '添加场景')")
  await clickText(teacher, 'button', '添加场景')
  await until(teacher, 'simulation component dialog', "Boolean(document.querySelector('#sim-id') && document.querySelector('#sim-package'))")
  await type(teacher, '#sim-id', 'gas-metering')
  await click(teacher, "document.querySelector('#sim-package')")
  await type(teacher, 'input[placeholder="输入场景名称"]', 'Gas 计量与回滚推演')
  await until(teacher, 'published gas simulation option', "Array.from(document.querySelectorAll('[role=option]')).some(option => option.textContent.includes('Gas 计量与回滚推演'))")
  await clickText(teacher, '[role=option]', 'Gas 计量与回滚推演', false)
  await until(teacher, 'gas simulation version trigger', "Boolean(document.querySelector('#sim-version') && !document.querySelector('#sim-version').disabled)")
  await click(teacher, "document.querySelector('#sim-version')")
  await until(teacher, 'published gas simulation version', "Array.from(document.querySelectorAll('[role=option]')).some(option => option.textContent.trim() === '1.0.0')")
  await clickText(teacher, '[role=option]', '1.0.0')
  await clickText(teacher, '[role=dialog] button', '添加场景')
  await until(teacher, 'simulation component saved in wizard', "document.body.innerText.includes('builtin__runtime-gas-metering')")
  await clickText(teacher, 'button', '保存并进入下一步')
  await until(teacher, 'experiment stage step', "new URL(location.href).searchParams.get('step') === '3'")
  await clickText(teacher, 'button', '保存并进入下一步')
  await until(teacher, 'experiment checkpoint step', "new URL(location.href).searchParams.get('step') === '4'")
  await clickText(teacher, 'button', '校验并发布')
  await until(teacher, 'experiment validation result', "document.body.innerText.includes('发布前校验结果') && document.body.innerText.includes('校验通过')")
  await clickText(teacher, '[role=dialog] button', '确认发布')
  await until(teacher, 'published experiment listing', "location.pathname === '/teacher/experiments' && document.body.innerText.includes(" + JSON.stringify(experimentName) + ")")
  await waitRequest('POST', '/api/v1/experiment/experiments/' + experimentId + '/publish', 'publish M7 experiment')
  await screenshot(teacher, 'm7-experiment-published')

  await navigate(student, '/student/experiments')
  await until(student, 'published experiment available to course student', 'document.body.innerText.includes(' + JSON.stringify(experimentName) + ')')
  await clickText(student, 'a', experimentName)
  await until(student, 'student experiment detail', "location.pathname === '/student/experiments/' + " + JSON.stringify(experimentId) + " && Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '开始实验')")
  await clickText(student, 'button', '开始实验')
  await until(student, 'created experiment instance workspace', "location.pathname === '/student/experiments/' + " + JSON.stringify(experimentId) + " + '/workspace' && new URL(location.href).searchParams.has('instance') && document.body.innerText.includes('仿真场景')")
  const instanceId = await evaluate(student, "new URL(location.href).searchParams.get('instance')")
  assert(instanceId && /^\d+$/.test(instanceId), 'Student workspace did not expose the created M7 instance')
  await until(student, 'M7 simulation session ready', "Array.from(document.querySelectorAll('button')).some(button => button.textContent.includes('builtin__runtime-gas-metering'))")
  await click(student, "Array.from(document.querySelectorAll('button')).find(button => button.textContent.includes('builtin__runtime-gas-metering'))")
  await until(student, 'M4 simulation workbench route', "location.pathname.startsWith('/student/simulations/builtin__runtime-gas-metering/workspace') && new URL(location.href).searchParams.has('session')")
  const simSessionId = await evaluate(student, "new URL(location.href).searchParams.get('session')")
  assert(simSessionId && /^\d+$/.test(simSessionId), 'M7 workspace did not route through its bound M4 session')
  const attackAction = "(() => { const label = Array.from(document.querySelectorAll('span')).find(element => element.textContent.trim() === '降低 gasLimit'); const card = label && label.closest('div.rounded-md'); return card && Array.from(card.querySelectorAll('button')).find(button => button.textContent.trim() === '执行'); })()"
  await until(student, 'gas simulation action ready', 'Boolean((' + attackAction + ') && !(' + attackAction + ').disabled)')
  await screenshot(student, 'm7-simulation-workbench')
  const actionPath = '/api/v1/sim/sessions/' + simSessionId + '/actions'
  const actionStart = requests.length
  await click(student, attackAction)
  await clickText(student, 'button', '确认执行')
  const actionDeadline = Date.now() + 30000
  while (Date.now() < actionDeadline && !requests.slice(actionStart).some(request => request.method === 'POST' && request.path === actionPath && request.status >= 200 && request.status < 300)) await delay(100)
  assert(requests.slice(actionStart).some(request => request.method === 'POST' && request.path === actionPath && request.status >= 200 && request.status < 300), 'M4 UI action was not persisted through the bound session')

  await navigate(student, '/student/experiments/' + experimentId + '/workspace?instance=' + instanceId)
  await until(student, 'M7 report action', "Array.from(document.querySelectorAll('button')).some(button => button.textContent.trim() === '提交报告')")
  const reportFile = join(evidence, 'm7-report-' + instanceId + '.txt')
  await writeFile(reportFile, '验收报告：操作了 Gas 推演，检查了计量与回滚过程。\n')
  await clickText(student, 'button', '提交报告')
  await until(student, 'report submission dialog', "Boolean(document.querySelector('#report-file') && document.querySelector('[role=dialog]'))")
  const { root } = await call('DOM.getDocument', {}, student)
  const { nodeId } = await call('DOM.querySelector', { nodeId: root.nodeId, selector: '#report-file' }, student)
  assert(nodeId, 'Student report file input was not present in the submission dialog')
  await call('DOM.setFileInputFiles', { nodeId, files: [reportFile] }, student)
  await until(student, 'selected report filename', "document.body.innerText.includes('m7-report-' + " + JSON.stringify(instanceId) + " + '.txt')")
  await clickText(student, '[role=dialog] button', '提交报告')
  const reportPath = '/api/v1/experiment/instances/' + instanceId + '/report'
  await waitRequest('POST', reportPath, 'upload student experiment report')
  await until(student, 'report submitted to M7', "document.body.innerText.includes('报告已提交')")
  await clickText(student, 'button', '完成实验')
  await waitRequest('POST', '/api/v1/experiment/instances/' + instanceId + '/finish', 'finish and recycle M7 instance')

  await navigate(teacher, '/teacher/experiments/' + experimentId + '/reports')
  await until(teacher, 'submitted report in teacher queue', "Array.from(document.querySelectorAll('[role=option]')).some(option => option.textContent.includes('S20260001'))")
  const reportRow = await evaluate(teacher, "Array.from(document.querySelectorAll('[role=option]')).find(option => option.textContent.includes('S20260001'))?.id")
  assert(reportRow && reportRow.startsWith('report-'), 'Teacher report queue did not identify the student report')
  const [reportInstanceId, reportStudentId] = reportRow.slice('report-'.length).split(':')
  assert(reportInstanceId && reportStudentId, 'Teacher report queue did not expose its natural report key')
  await click(teacher, "document.getElementById(" + JSON.stringify(reportRow) + ")")
  await until(teacher, 'teacher grading form', "Boolean(document.querySelector('#report-score') && document.querySelector('#report-comment'))")
  await replaceText(teacher, '#report-score', '91.5')
  await replaceText(teacher, '#report-comment', '仿真步骤与费用观察符合要求。')
  const gradePath = '/api/v1/experiment/instances/' + reportInstanceId + '/reports/' + reportStudentId + '/grade'
  await clickText(teacher, 'button', '提交批阅并看下一份')
  await waitRequest('POST', gradePath, 'grade M7 experiment report')
  await navigate(student, '/student/experiments/' + experimentId + '/workspace?instance=' + instanceId)
  await until(student, 'student sees graded report and teacher feedback', "document.body.innerText.includes('报告得分：91.5') && document.body.innerText.includes('仿真步骤与费用观察符合要求。')")
  await screenshot(student, 'm7-graded-report-feedback')

  const m7Requests = requests.slice(firstRequest)
  assert(m7Requests.some(request => request.path === actionPath && request.method === 'POST' && request.status === 200), 'M7 workflow did not persist a successful M4 session action')
  await writeFile(join(evidence, 'm7-experiment.json'), JSON.stringify({
    experiment_id: experimentId,
    instance_id: instanceId,
    sim_session_id: simSessionId,
    report_instance_id: reportInstanceId,
    report_student_id: reportStudentId,
    course_name: courseName,
    experiment_name: experimentName,
    sim_package_code: 'builtin__runtime-gas-metering',
    sim_version: '1.0.0',
    manual_score: 91.5,
    teacher_comment: '仿真步骤与费用观察符合要求。',
    flow: {
      teacher_created_and_published: true,
      student_created_instance: true,
      student_recorded_simulation_action: true,
      student_uploaded_report: true,
      student_finished_and_recycled_instance: true,
      teacher_graded_report: true,
      student_saw_grade_and_feedback: true,
    },
    api_requests: m7Requests,
  }, null, 2))
  console.log('PASS M7 teacher UI publish → student instance → M4 bound simulation action → report upload/recycle → teacher grading → student feedback')
}
async function transferTasksWorkflow(teacher) {
  const downloads = join(evidence, 'downloads', String(Date.now()))
  await mkdir(downloads, { recursive: true })
  await call('Browser.setDownloadBehavior', { behavior: 'allow', downloadPath: downloads, browserContextId: browserContexts.get(teacher) })
  const before = requests.length
  await navigate(teacher, '/teacher/tasks')
  await until(teacher, 'completed course export in download center', "Array.from(document.querySelectorAll('li')).some(row => row.textContent.includes('课程成绩导出') && row.textContent.includes('已完成') && row.querySelector('button'))")
  assert(!(await evaluate(teacher, "Array.from(document.querySelectorAll('[role=tab]')).some(tab => ['导入', '导出'].includes(tab.textContent.trim()))")), 'Retired transfer channel selector remained in the page')
  await screenshot(teacher, 'teacher-export-tasks')
  await click(teacher, "Array.from(document.querySelectorAll('li')).find(row => row.textContent.includes('课程成绩导出') && row.textContent.includes('已完成')).querySelector('button')")
  const deadline = Date.now() + 15000
  let file
  while (Date.now() < deadline) {
    file = (await readdir(downloads)).find(name => name.endsWith('.xlsx'))
    if (file) break
    await delay(100)
  }
  assert(file, 'Course export download did not reach the browser filesystem')
  const contents = await readFile(join(downloads, file))
  assert.equal(contents.subarray(0, 2).toString(), 'PK', 'Downloaded course grades were not an XLSX archive')
  const flowRequests = requests.slice(before)
  assert(flowRequests.some(row => row.method === 'POST' && row.path.endsWith('/download-grant') && row.status === 200), 'UI did not request a fresh artifact grant')
  assert(flowRequests.some(row => row.path === '/api/v1/storage/download' && row.status === 200), 'UI did not consume the actual storage download')
  await writeFile(join(evidence, 'transfer-tasks.json'), JSON.stringify({ file_name: file, size: contents.length, xlsx_signature: true, requests: flowRequests }, null, 2))
  console.log('PASS teacher task list and actual XLSX download with derived artifact metadata')
}

async function courseScheduleWorkflow(teacher) {
  const courseName = '区块链系统设计与安全实践'
  await navigate(teacher, '/teacher/courses')
  await until(teacher, 'scheduled course link', 'Array.from(document.querySelectorAll("a")).some(element => element.textContent.includes(' + JSON.stringify(courseName) + ') && element.getAttribute("href")?.startsWith("/teacher/courses/"))')
  await clickText(teacher, 'a', courseName, false)
  await until(teacher, 'scheduled course detail', "Boolean(document.querySelector('button[aria-label=" + JSON.stringify('更多操作') + " ]'))")
  const openEdit = async () => {
    await click(teacher, "document.querySelector('button[aria-label=" + JSON.stringify('更多操作') + " ]')")
    await clickText(teacher, '[role=menuitem]', '编辑课程')
    await until(teacher, 'course schedule editor', "Boolean(document.querySelector('input[id$=" + JSON.stringify('-period-0') + " ]'))")
  }
  const period = (index) => 'input[id$="-period-' + index + '"]'
  const room = (index) => 'input[id$="-room-' + index + '"]'
  const weekday = (index) => 'button[id$="-weekday-' + index + '"]'
  const expectWeekday = async (index, label) => {
    await until(teacher, 'course weekday ' + index + ' is ' + label, 'document.querySelector(' + JSON.stringify(weekday(index)) + ')?.textContent.trim() === ' + JSON.stringify(label))
  }
  const credits = 'input[id$="-credits"]'
  await openEdit()
  await expectWeekday(0, '周二')
  assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(period(0)) + ').value'), '13:30-15:05')
  assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(room(0)) + ').value'), '链安实验室 A302')
  await clickText(teacher, 'button', '添加上课时段')
  await until(teacher, 'second course schedule slot', 'Boolean(document.querySelector(' + JSON.stringify(period(1)) + '))')
  await click(teacher, 'document.querySelector(' + JSON.stringify(weekday(1)) + ')')
  await clickText(teacher, '[role=option]', '周五')
  await expectWeekday(0, '周二')
  await expectWeekday(1, '周五')
  await replaceText(teacher, period(1), '第 5–6 节')
  await replaceText(teacher, room(1), '实验楼 B205')
  await replaceText(teacher, credits, '1.23456789')
  await clickText(teacher, 'button', '保存修改')
  await until(teacher, 'course schedule saved', '!document.querySelector(' + JSON.stringify(period(0)) + ') && document.body.innerText.includes("1.23456789 学分")')
  const semesterPath = '/api/v1/grade-center/semesters'
  await call('Fetch.enable', { patterns: [{ urlPattern: origin + semesterPath, requestStage: 'Request' }] }, teacher)
  try {
    const beforeEdit = requests.length
    await openEdit()
    await expectWeekday(0, '周二')
    await expectWeekday(1, '周五')
    assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(period(0)) + ').value'), '13:30-15:05')
    assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(room(0)) + ').value'), '链安实验室 A302')
    assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(period(1)) + ').value'), '第 5–6 节')
    assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(room(1)) + ').value'), '实验楼 B205')
    assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(credits) + ').value'), '1.23456789')
    await until(teacher, 'registered semester remains visible while the directory is pending', "document.querySelector('button[id$=-semester]')?.textContent.includes('2026-2027-1')")
    await screenshot(teacher, 'teacher-typed-course-schedule')
    await click(teacher, "document.querySelector('button[aria-label=" + JSON.stringify('移除上课时段 2') + " ]')")
    await replaceText(teacher, credits, '0')
    await clickText(teacher, 'button', '保存修改')
    await until(teacher, 'zero credit and schedule removal saved', '!document.querySelector(' + JSON.stringify(period(0)) + ') && document.body.innerText.includes("0 学分")')
    const editRequests = requests.slice(beforeEdit).filter((row) => row.role === 'teacher')
    assert(editRequests.some((row) => row.method === 'PATCH' && row.path.startsWith('/api/v1/teaching/courses/') && row.status === 200))
    assert(!editRequests.some((row) => row.path === semesterPath))
  } finally {
    await call('Fetch.disable', {}, teacher)
  }
  await openEdit()
  await expectWeekday(0, '周二')
  assert.equal(await evaluate(teacher, 'Boolean(document.querySelector(' + JSON.stringify(period(1)) + '))'), false)
  assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(period(0)) + ').value'), '13:30-15:05')
  assert.equal(await evaluate(teacher, 'document.querySelector(' + JSON.stringify(credits) + ').value'), '0')
  await clickText(teacher, 'button', '取消')
  await writeFile(join(evidence, 'course-schedule.json'), JSON.stringify({
    preserved_slot: { weekday: 2, period: '13:30-15:05', room: '链安实验室 A302' },
    added_slot: { weekday: 5, period: '第 5–6 节', room: '实验楼 B205' },
    added_slot_removed: true,
    decimal_credits: 1.23456789,
    zero_credits: true,
    saved_with_semester_directory_pending: true,
  }, null, 2))
  console.log('PASS teacher course weekday preservation and selection, add/remove slots, exact decimal and zero credits')
}

async function classEnrollmentWorkflow(teacher) {
  const courseId = await evaluate(teacher, "location.pathname.split('/').at(-1)")
  const before = requests.length
  await clickText(teacher, '[role=tab]', '成员', false)
  await clickText(teacher, 'button', '按班级添加')
  await click(teacher, "document.querySelector('#add-members-class')")
  await clickText(teacher, '[role=option]', '区块链工程 2026-1 班')
  await clickText(teacher, 'button', '添加学生')
  await until(teacher, 'enrolled class members visible', "!document.querySelector('#add-members-class') && ['S20260001', 'S20260002'].every(no => Array.from(document.querySelectorAll('tr')).some(row => row.textContent.includes(no)))")
  const calls = requests.slice(before).filter((row) => row.role === 'teacher' && row.status === 200)
  const path = '/api/v1/teaching/courses/' + courseId + '/members'
  assert(calls.some((row) => row.path === '/api/v1/org/classes' && row.method === 'GET'))
  assert(calls.some((row) => row.path === path + '/batch' && row.method === 'POST'))
  assert(!calls.some((row) => row.path === '/api/v1/accounts'))
  await screenshot(teacher, 'teacher-class-enrollment')
  console.log('PASS teacher selected a class, submitted it and viewed the enrolled students in the course')
}

async function assignmentPenaltyWorkflow(teacher) {
  const courseName = '区块链系统设计与安全实践'
  const title = '迟交扣分原生字段验收 ' + Date.now()
  await navigate(teacher, '/teacher/courses')
  await until(teacher, 'teaching course link', 'Array.from(document.querySelectorAll("a")).some(element => element.textContent.includes(' + JSON.stringify(courseName) + ') && element.getAttribute("href")?.startsWith("/teacher/courses/"))')
  await clickText(teacher, 'a', courseName, false)
  await until(teacher, 'teaching course detail', "location.pathname.startsWith('/teacher/courses/') && Boolean(document.querySelector('[role=tablist]'))")
  const courseId = await evaluate(teacher, "location.pathname.split('/').at(-1)")
  await navigate(teacher, '/teacher/courses/' + courseId + '?tab=assignments')
  await until(teacher, 'course assignment list', "Array.from(document.querySelectorAll('button')).some(element => element.textContent.trim() === '新建作业')")
  await clickText(teacher, 'button', '新建作业')
  await until(teacher, 'new assignment form', "Boolean(document.querySelector('#assignment-title'))")
  await type(teacher, '#assignment-title', title)
  await evaluate(teacher, "(() => { const input = document.querySelector('#assignment-due'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, '2099-05-01T12:00'); input.dispatchEvent(new Event('input', {bubbles:true})); return true; })()")
  await click(teacher, "document.querySelector('#assignment-late')")
  await clickText(teacher, '[role=option]', '迟交按规则扣分')
  await until(teacher, 'late penalty form', "Boolean(document.querySelector('#assignment-penalty-value'))")
  await replaceText(teacher, '#assignment-penalty-value', '0')
  await clickText(teacher, 'button', '从题库选题')
  await until(teacher, 'available theory question', "Array.from(document.querySelectorAll('button')).some(element => element.textContent.trim() === '选择' && !element.disabled)")
  await clickText(teacher, 'button', '选择')
  await clickText(teacher, 'button', '添加 1 道题目')
  await until(teacher, 'selected assignment question', "Boolean(document.querySelector('#assignment-title')) && document.body.innerText.includes('合计') && !document.body.innerText.includes('还没有题目')")
  await clickText(teacher, 'button', '创建作业')
  await until(teacher, 'assignment created', '!document.querySelector("#assignment-title") && document.body.innerText.includes(' + JSON.stringify(title) + ')')
  const menu = 'Array.from(document.querySelectorAll("button")).find(element => element.getClientRects().length > 0 && element.getAttribute("aria-label") === ' + JSON.stringify(title + ' 的更多操作') + ')'
  await click(teacher, menu)
  await clickText(teacher, '[role=menuitem]', '编辑作业')
  await until(teacher, 'zero penalty restored', "document.querySelector('#assignment-penalty-value')?.value === '0' && document.querySelector('#assignment-penalty-kind')?.textContent.includes('固定分值')")
  await click(teacher, "document.querySelector('#assignment-penalty-kind')")
  await clickText(teacher, '[role=option]', '总得分百分比')
  await replaceText(teacher, '#assignment-penalty-value', '12.5')
  await clickText(teacher, 'button', '保存修改')
  await until(teacher, 'fractional penalty saved', '!document.querySelector("#assignment-title") && Boolean(' + menu + ')')
  await click(teacher, menu)
  await clickText(teacher, '[role=menuitem]', '编辑作业')
  await until(teacher, 'fractional percentage restored', "document.querySelector('#assignment-penalty-value')?.value === '12.5' && document.querySelector('#assignment-penalty-kind')?.textContent.includes('总得分百分比')")
  await screenshot(teacher, 'teacher-native-late-penalty')
  await clickText(teacher, 'button', '取消')
  console.log('PASS teacher assignment create/edit with zero and fractional late penalties')
}

async function adminDatabaseWorkflow() {
  const session = await page('school-admin')
  await login(session, 'T20260001', 'school-admin')
  await navigate(session, '/school-admin/dashboard?range=custom&from=2026-06-19&to=2026-06-19')
  await until(session, 'school historical typed trend', "document.body.innerText.includes('最新快照') && document.body.innerText.includes('共 1 天数据') && document.body.innerText.includes('3,600')")
  await screenshot(session, 'school-admin-historical-trend')
  await navigate(session, '/school-admin/system-alerts?tab=rules')
  await until(session, 'school alert rules', "Array.from(document.querySelectorAll('button')).some(element => element.textContent.trim() === '新建规则')")
  await clickText(session, 'button', '新建规则')
  await until(session, 'typed alert form', "Boolean(document.querySelector('#rule-name'))")
  const name = '数据库原生条件 ' + Date.now()
  await type(session, '#rule-name', name)
  await replaceText(session, '#rule-threshold', '1.25')
  await replaceText(session, '#rule-duration', '0')
  await clickText(session, 'button', '创建规则')
  const row = `Array.from(document.querySelectorAll('li')).find(element => element.textContent.includes(${JSON.stringify(name)}))`
  await until(session, 'new native alert condition', `!document.querySelector('#rule-name') && Boolean(${row}) && (${row}).textContent.includes('1.25') && (${row}).textContent.includes('立即触发')`)
  await click(session, `Array.from((${row}).querySelectorAll('button')).find(element => element.textContent.trim() === '编辑')`)
  await until(session, 'edit native alert condition', "Boolean(document.querySelector('#rule-threshold'))")
  assert.equal(await evaluate(session, "document.querySelector('#rule-threshold').value"), '1.25')
  assert.equal(await evaluate(session, "document.querySelector('#rule-duration').value"), '0')
  await replaceText(session, '#rule-threshold', '0')
  await replaceText(session, '#rule-duration', '1')
  await clickText(session, 'button', '保存规则')
  await until(session, 'updated native alert condition', `!document.querySelector('#rule-name') && Boolean(${row}) && (${row}).textContent.includes('持续 1 秒')`)
  await screenshot(session, 'school-admin-native-alert-condition')
  console.log('PASS school-admin historical typed trend and native alert create/edit with zero values')
}

async function theoryWorkflow() {
  const student = await page('student')
  await login(student, 'S20260001', 'student')
  await navigate(student, `/student/contests/${contestId}`)
  await until(student, 'registered before scheduled start', `document.body.innerText.includes('已报名,开赛后可以进入答题')`)
  await screenshot(student, 'student-theory-signup')
  await until(student, 'automatic start on contest detail', `Boolean(document.querySelector('a[href="/student/contests/${contestId}/workspace"]'))`)
  await clickText(student, 'a', '进入答题')
  await until(student, 'four answer choices', `document.querySelectorAll('button[role=radio]').length === 4`)
  await click(student, `document.querySelectorAll('button[role=radio]')[1]`)
  await clickText(student, 'button', '提交答案', false)
  await until(student, 'accepted submission', `document.body.innerText.includes('重读判定结果')`)
  await until(student, 'J7 score, progress and ranking', `
    document.body.innerText.includes('已通过') &&
    document.body.innerText.includes('100 分 · 通过 1 题') &&
    Boolean(document.querySelector('[aria-label="已解题数:1/1 已完成"]'))`)
  await screenshot(student, 'student-theory-result')
  const teacher = await page('teacher')
  await login(teacher, 'T20260002', 'teacher')
  await navigate(teacher, '/teacher/monitoring?tab=judge&judge=all')
  await clickText(teacher, 'td span', '竞赛提交', false)
  const id = await until(teacher, 'completed contest submission', `document.querySelector('[role=dialog]')?.innerText.match(/竞赛提交编号 ([0-9]+)/)?.[1]`)
  await screenshot(teacher, 'teacher-theory-judgement')
  await clickText(teacher, 'button', '重判这次提交')
  await until(teacher, 'M8 rejudge accepted', `!document.querySelector('[role=dialog]')`)
  const opponent = await page('opponent')
  await login(opponent, 'S20260002', 'student')
  const workspace = `/student/contests/${contestId}/workspace?problem=${problemId}`
  await navigate(opponent, workspace)
  await click(opponent, `document.querySelectorAll('button[role=radio]')[0]`)
  await clickText(opponent, 'button', '提交答案', false)
  const wrong = `document.body.innerText.includes('未通过') &&
    Array.from(document.querySelectorAll('span')).some(el => el.textContent === '0 分') &&
    document.body.innerText.includes('0 分 · 通过 0 题')`
  await until(opponent, 'second team zero score', wrong)
  const retryAt = Date.now() + Number(process.env.THEORY_RETRY_SECONDS) * 1000
  await navigate(opponent, workspace)
  await until(opponent, 'restored incorrect answer result', wrong)
  await screenshot(opponent, 'opponent-theory-zero')
  await click(opponent, `document.querySelectorAll('button[role=radio]')[1]`)
  await clickText(opponent, 'button', '提交答案', false)
  await until(opponent, 'rate limited without clearing answer', `document.body.innerText.includes('提交过于频繁') &&
    document.querySelectorAll('button[role=radio]')[1]?.getAttribute('aria-checked') === 'true'`)
  await delay(Math.max(0, retryAt - Date.now()))
  await clickText(opponent, 'button', '提交答案', false)
  const standings = `document.body.innerText.includes('第 2 名 · 理论赛第二队') &&
    document.body.innerText.includes('90 分 · 通过 1 题') && document.body.innerText.includes('100 分 · 通过 1 题')`
  await until(opponent, 'dynamic score after retry', `${standings} && document.body.innerText.includes('已通过') &&
    Boolean(document.querySelector('[aria-label="已解题数:1/1 已完成"]'))`)
  await screenshot(opponent, 'opponent-theory-retry')
  await call('Page.bringToFront', {}, student)
  await until(student, 'first team sees second team score', standings)
  await screenshot(student, 'student-theory-standings')
  const submit = `/api/v1/contest/contests/${contestId}/problems/${problemId}/submit`
  const writes = requests.filter(row => row.method === 'POST' && (row.path.endsWith('/submit') || row.path.endsWith('/rejudge')))
  assert.deepEqual(writes.map(row => [row.role, row.path]), [
    ['student', submit], ['teacher', `/api/v1/contest/submissions/${id}/rejudge`],
    ['opponent', submit], ['opponent', submit], ['opponent', submit],
  ])
  console.log('PASS teacher rejudge, restored zero, rate limit, dynamic scoring and live ranking across two teams')
}

async function businessWorkflow() {
  if (workflow === 'business') await adminDatabaseWorkflow()
  const student = await page('student')
  await login(student, 'S20260001', 'student')
  await contestEnvironmentRecovery(student)
  const beforeWorkspace = frames.length
  await navigate(student, `/student/contests/${contestId}/workspace?problem=${problemId}`)
  const answerSelector = 'button[role="radio"]'
  await until(student, 'unpaused student answer control', `Boolean(document.querySelector(${JSON.stringify(answerSelector)}) && !document.querySelector(${JSON.stringify(answerSelector)}).disabled)`)
  await click(student, `document.querySelector(${JSON.stringify(answerSelector)})`)
  await until(student, 'unsubmitted theory answer', `document.querySelector(${JSON.stringify(answerSelector)}).getAttribute('aria-checked') === 'true'`)
  await evaluate(student, `window.acceptanceAnswerControl = document.querySelector(${JSON.stringify(answerSelector)}); true`)
  await screenshot(student, 'student-answer-before-pause')
  const studentInbox = await inboxFrame('student', 'ready', beforeWorkspace)
  const beforePause = frames.length
  console.log('WAITING_FOR_SAFETY_EVENT')
  await until(student, 'automatic safety pause refresh', `document.body.innerText.includes('当前输入会保留')`, 45000)
  assert(await evaluate(student, `(() => { const input = document.querySelector(${JSON.stringify(answerSelector)}); return input === window.acceptanceAnswerControl && input.getAttribute('aria-checked') === 'true' && input.disabled; })()`), 'Safety pause lost the answer or replaced its editing session')
  assert(await evaluate(student, `(() => { const buttons = Array.from(document.querySelectorAll('button')).filter(button => button.textContent.includes('提交答案')); return buttons.length > 0 && buttons.every(button => button.disabled); })()`), 'Safety pause allowed an answer submission')
  await screenshot(student, 'student-answer-after-pause')
  assert.equal((await inboxFrame('student', 'unread', beforePause)).topic, studentInbox.topic)
  await inbox(student, 'student')
  const teacher = await page('teacher')
  await login(teacher, 'T20260002', 'teacher')
  await inbox(teacher, 'teacher')
  await authorizationGate(teacher)
  await revokedImageBlocksRecovery(teacher, contestId)
  if (workflow === 'business') {
    await transferTasksWorkflow(teacher)
    await courseScheduleWorkflow(teacher)
    await classEnrollmentWorkflow(teacher)
    await assignmentPenaltyWorkflow(teacher)
  }
  await m7ExperimentWorkflow(teacher, student)
  assert(requests.some(row => row.path === '/api/v1/auth/login/no' && row.status === 200))
  assert(requests.some(row => row.path.endsWith('/read') && row.path.startsWith('/api/v1/notify/inbox/')))
  console.log('PASS browser password logins, student input retention, disabled submit, persistent inbox WebSocket hints, role-specific safety navigation, route authorization denial/retry, and real M7/M4 report grading flow')
}

try {
  if (workflow === 'student-chain') await studentChain(...inputs)
  else if (workflow === 'experiment-release') await repairExperimentDraft(...inputs)
  else if (workflow === 'theory') await theoryWorkflow()
  else await businessWorkflow()
  assert.deepEqual(browserErrors.filter(error => !error.type), [], 'Business workflow raised an uncaught browser exception')
} catch (error) {
  await Promise.allSettled([...roles.entries()].map(([session, role]) => screenshot(session, 'failure-' + role)))
  throw error
} finally {
  await writeFile(join(evidence, 'browser-clicks.json'), JSON.stringify(clicks, null, 2))
  await writeFile(join(evidence, 'browser-errors.json'), JSON.stringify(browserErrors, null, 2))
  await writeFile(join(evidence, 'browser-requests.json'), JSON.stringify(outbound, null, 2))
  await writeFile(join(evidence, 'browser-api-paths.json'), JSON.stringify(requests, null, 2))
  await writeFile(join(evidence, 'browser-websocket.json'), JSON.stringify({ handshakes, frames, connections }, null, 2))
  const closed = new Promise(resolve => socket.addEventListener('close', resolve, { once: true }))
  try {
    await Promise.race([call('Browser.close'), closed])
  } finally {
    socket.close()
    for (const call of pending.values()) clearTimeout(call.timer)
  }
}
