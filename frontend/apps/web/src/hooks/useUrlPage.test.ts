import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router'
import { useClientPagination, useConfirmedPage } from './useUrlPage'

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

test('page correction uses the confirmed response range and actual page', () => {
  const cases = [
    { requested: 9, result: null, expected: 9 },
    { requested: 9, result: { page: 9, size: 20, total: 0 }, expected: 1 },
    { requested: 9, result: { page: 9, size: 20, total: 41 }, expected: 3 },
    { requested: 99, result: { page: 4, size: 20, total: 100 }, expected: 4 },
    { requested: 2, result: { page: 2, size: 20, total: 100 }, expected: 2 },
  ]
  for (const { requested, result, expected } of cases) {
    function Page() {
      const page = useConfirmedPage(requested, () => {}, result)
      return createElement('p', null, page)
    }
    assert.equal(renderToStaticMarkup(createElement(Page)), `<p>${expected}</p>`)
  }
})
