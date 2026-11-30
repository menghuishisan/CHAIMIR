import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router'
import { useClientPagination } from './useUrlPage'

function renderPage(search: string, items: readonly string[] | null, size: number) {
  function Page() {
    const { page, total, pageItems } = useClientPagination(items, size)
    return createElement('p', null, `${page}:${total ?? 'unknown'}:${pageItems.join(',')}`)
  }
  return renderToStaticMarkup(createElement(MemoryRouter, { initialEntries: [`/list?${search}`] }, createElement(Page)))
}

test('a deep link selects the requested slice of the confirmed list', () => {
  assert.equal(renderPage('page=2', ['A', 'B', 'C'], 2), '<p>2:3:C</p>')
})

test('removing the only item on the last page renders the last remaining page', () => {
  assert.equal(renderPage('page=2', ['A', 'B'], 2), '<p>1:2:A,B</p>')
  assert.equal(renderPage('page=8', ['A', 'B', 'C'], 2), '<p>2:3:C</p>')
})

test('an unconfirmed list preserves the requested page; a confirmed empty list selects page one', () => {
  assert.equal(renderPage('page=2', null, 2), '<p>2:unknown:</p>')
  assert.equal(renderPage('page=2', [], 2), '<p>1:0:</p>')
})
