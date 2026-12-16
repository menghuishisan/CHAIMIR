import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router'
import { ApiError } from '@chaimir/api-client'
import { DashboardAttention } from './DashboardSections'

type Items = Parameters<typeof DashboardAttention>[0]['items']

function renderItems(items: Items) {
  return renderToStaticMarkup(createElement(MemoryRouter, null, createElement(DashboardAttention, { items })))
}

test('each failing attention item keeps its link and shows its own error and retry', () => {
  const markup = renderItems([
    { key: 'reviews', label: '待审核成绩', to: '/approvals', resource: {
      status: 'error', data: null, error: new ApiError('成绩读取失败'), reload() {}, retrying: false,
    } },
    { key: 'appeals', label: '待处理申诉', to: '/appeals', resource: {
      status: 'error', data: null, error: new ApiError('申诉读取失败'), reload() {}, retrying: false,
    } },
  ])

  assert.match(markup, /href="\/approvals".*?<\/a>.*?成绩读取失败.*?<button.*?重新加载.*?<\/button>/)
  assert.match(markup, /href="\/appeals".*?<\/a>.*?申诉读取失败.*?<button.*?重新加载.*?<\/button>/)
  assert.equal(markup.match(/role="alert"/g)?.length, 2)
  assert.doesNotMatch(markup, /<a\b[^>]*>(?:(?!<\/a>).)*<button/)
  assert.doesNotMatch(markup, /没有待处理/)
})

test('attention counts hide retained data during loading and only confirmed zero is empty', () => {
  const markup = renderItems([
    { key: 'reviews', label: '待审核成绩', to: '/approvals', resource: {
      status: 'loading', data: 4321, error: null, reload() {}, retrying: false,
    } },
    { key: 'appeals', label: '待处理申诉', to: '/appeals', resource: {
      status: 'success', data: 0, error: null, reload() {}, retrying: false,
    } },
    { key: 'alerts', label: '待处理告警', to: '/alerts', resource: {
      status: 'success', data: 3, error: null, reload() {}, retrying: false,
    } },
  ])

  assert.match(markup, /aria-busy="true"/)
  assert.doesNotMatch(markup, />4321</)
  assert.match(markup, /href="\/appeals"(?:(?!<\/a>).)*>0<.*?没有待处理/)
  assert.match(markup, /href="\/alerts"(?:(?!<\/a>).)*>3</)
  assert.equal(markup.match(/没有待处理/g)?.length, 1)
})
