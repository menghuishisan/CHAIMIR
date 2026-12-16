import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { createMemoryRouter, MemoryRouter, RouterProvider } from 'react-router'
import { createSearchNavigation, SearchNavigationContext } from '../app/searchNavigation'
import { writePage } from '../utils/urlQuery'
import { useClientPagination, useConfirmedPage } from './useUrlPage'

function renderPage(search: string, items: readonly string[] | null, size: number) {
  function Page() {
    const { page, total, pageItems } = useClientPagination(items, size)
    return createElement('p', null, `${page}:${total ?? 'unknown'}:${pageItems.join(',')}`)
  }
  const router = createMemoryRouter([{ path: '/list', Component: Page }], { initialEntries: [`/list?${search}`] })
  try {
    return renderToStaticMarkup(createElement(SearchNavigationContext.Provider, { value: createSearchNavigation(router) },
      createElement(RouterProvider, { router })))
  } finally {
    router.dispose()
  }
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
    assert.equal(renderToStaticMarkup(createElement(MemoryRouter, null, createElement(Page))), `<p>${expected}</p>`)
  }
})

test('query edits from two lists are composed into one replace without dropping the hash or route state', async (t) => {
  const router = createMemoryRouter([{ path: '/list' }], {
    initialEntries: [{ pathname: '/list', search: '?q=chain&page=8&notice_page=7', hash: '#notice', state: { from: 'home' } }],
  })
  t.after(() => router.dispose())
  const original = router.state.location
  const originalState = original.state as unknown
  const write = createSearchNavigation(router)
  const committedSearches: string[] = []
  t.after(router.subscribe(({ location }) => { committedSearches.push(location.search) }))
  write(original, (params) => writePage(params, 'page', 1))
  write(original, (params) => writePage(params, 'notice_page', 2))
  await Promise.resolve()
  assert.deepEqual(committedSearches, ['?q=chain&notice_page=2'])
  assert.equal(router.state.location.hash, '#notice')
  assert.deepEqual(router.state.location.state, originalState)
  assert.equal(router.state.historyAction, 'REPLACE')

  write(original, (params) => params.set('stale', '1'))
  write(router.state.location, (params) => writePage(params, 'notice_page', 2))
  await Promise.resolve()
  assert.equal(committedSearches.length, 1)
})

test('a queued correction cannot interrupt a pending route loader or a rejected leave prompt', async (t) => {
  let release!: () => void
  const gate = new Promise<null>((resolve) => { release = () => resolve(null) })
  const router = createMemoryRouter([
    { path: '/list' },
    { path: '/detail', loader: () => gate },
  ], { initialEntries: ['/list?page=8'] })
  t.after(() => { release(); router.dispose() })
  const write = createSearchNavigation(router)
  const origin = router.state.location
  const correct = () => write(origin, (params) => writePage(params, 'page', 1))

  router.getBlocker('unsaved', ({ nextLocation }) => nextLocation.pathname === '/detail')
  await router.navigate('/detail')
  const blocker = router.state.blockers.get('unsaved')
  assert.equal(blocker?.state, 'blocked')
  correct()
  await Promise.resolve()
  assert.equal(router.state.location.search, '?page=8')
  assert.deepEqual(router.state.blockers.get('unsaved'), blocker)
  router.deleteBlocker('unsaved')

  correct()
  const navigation = router.navigate('/detail')
  await Promise.resolve()
  correct()
  await Promise.resolve()
  assert.equal(router.state.navigation.location?.pathname, '/detail')
  assert.equal(router.state.location.search, '?page=8')
  release()
  await navigation
  assert.equal(router.state.location.pathname, '/detail')
})
