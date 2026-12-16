// authFooter.test.ts 验证认证页页脚:平台管理员登录入口只在 SaaS 部署出现,在平台管理员登录页上换成回学校登录;
// 「联系本校管理员」只在面向师生的页面显示。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createElement } from 'react'
import { createRoutesFromElements, matchRoutes, Route } from 'react-router'
import { authRoutes } from '../../routes/authRoutes.tsx'
import { authFooterContent } from './authFooter.ts'

const toPlatform = { to: '/auth/platform-login', label: '平台管理员登录' }
const toSchool = { to: '/auth/login', label: '学校账号登录' }

test('SaaS 下学校登录页:联系本校管理员 + 平台管理员登录入口', () => {
  assert.deepEqual(authFooterContent(undefined, true), { showSchoolHelp: true, link: toPlatform })
})

test('私有化部署没有平台管理员,不显示入口', () => {
  assert.deepEqual(authFooterContent(undefined, false), { showSchoolHelp: true, link: null })
})

test('平台管理员登录页:链回学校账号登录,不提本校管理员', () => {
  assert.deepEqual(authFooterContent({ authAudience: 'platform' }, true), { showSchoolHelp: false, link: toSchool })
})

test('入驻申请页:申请人还没有本校管理员,但仍能进入平台管理员登录', () => {
  assert.deepEqual(authFooterContent({ authAudience: 'applicant' }, true), { showSchoolHelp: false, link: toPlatform })
})

test('页脚与 Router 的真实匹配一致，包括编码、大小写和尾斜杠', () => {
  const routes = createRoutesFromElements(createElement(Route, { path: '/auth' }, authRoutes(true)))
  for (const [path, expected] of [
    ['/AUTH/%70LATFORM-LOGIN/', { showSchoolHelp: false, link: toSchool }],
    ['/AUTH/%61PPLY/', { showSchoolHelp: false, link: toPlatform }],
    ['/auth/sso/demo', { showSchoolHelp: true, link: toPlatform }],
  ] as const) {
    const matches = matchRoutes(routes, path)
    assert.ok(matches, path)
    const handle: unknown = matches[matches.length - 1].route.handle
    assert.deepEqual(authFooterContent(handle, true), expected)
  }

  const school = createRoutesFromElements(createElement(Route, { path: '/auth' }, authRoutes(false)))
  assert.equal(matchRoutes(school, '/AUTH/%70LATFORM-LOGIN/'), null)
  assert.equal(matchRoutes(school, '/AUTH/%61PPLY/'), null)
})
