import { test } from 'node:test'
import assert from 'node:assert/strict'
import { parseHttpUrl, parseHttpsUrl, safeInternalNavigation } from './browserUrl.ts'

test('HTTP地址使用原生解析与序列化，保留路径和查询语义', () => {
  assert.equal(parseHttpUrl(' HTTPS://EXAMPLE.ORG:443/a?limit=2 ')?.href, 'https://example.org/a?limit=2')
  assert.equal(parseHttpUrl('http://example.org:8080/a')?.href, 'http://example.org:8080/a')
  assert.equal(parseHttpUrl('https://example.org/学习')?.href, 'https://example.org/%E5%AD%A6%E4%B9%A0')
})

test('残缺地址、非法主机端口、其它协议和嵌入凭据均不可提交', () => {
  for (const value of ['', 'http://', 'https://', 'https://exa mple.org', 'https://[invalid',
    'https://example.org:99999', 'ftp://example.org/a', 'https://user:placeholder@example.org/a']) {
    assert.equal(parseHttpUrl(value), undefined)
  }
})

test('认证外链必须使用 HTTPS，但保留认证请求的查询参数', () => {
  assert.equal(parseHttpsUrl('https://school.example/cas?service=callback')?.searchParams.get('service'), 'callback')
  assert.equal(parseHttpsUrl('http://school.example/cas'), undefined)
  assert.equal(parseHttpsUrl('https://u:placeholder@school.example/cas'), undefined)
})

test('站内导航在路径规范化后仍不能改变目标来源', (t) => {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'window')
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'window', original)
    else Reflect.deleteProperty(globalThis, 'window')
  })
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: { location: new URL('https://school.example/student/notifications') },
  })
  assert.equal(safeInternalNavigation('/student/./contests?q=demo#team'), '/student/contests?q=demo#team')
  for (const path of ['//other.example/a', '/.//other.example/a', '/student/..//other.example/a',
    '/%2e//other.example/a', '/student/\ncontests', '/student/\\contests']) {
    assert.equal(safeInternalNavigation(path), undefined, path)
  }
})
