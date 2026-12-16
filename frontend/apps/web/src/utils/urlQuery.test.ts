// urlQuery.test.ts 验证地址参数读写:不认识的值回到默认值、写回时去掉默认值并清掉页码、页码只接受正整数。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readPage, readQuery, writePage, writeQuery } from './urlQuery.ts'

const schema = {
  status: { defaultValue: 'all', allowed: ['all', 'running', 'ended'] },
  q: { defaultValue: '' },
}

test('缺失或不认识的值回到默认值', () => {
  assert.deepEqual(readQuery(new URLSearchParams(''), schema), { status: 'all', q: '' })
  assert.deepEqual(readQuery(new URLSearchParams('status=bogus'), schema), { status: 'all', q: '' })
})

test('认识的值原样读出,搜索词去掉首尾空白', () => {
  assert.deepEqual(readQuery(new URLSearchParams('status=running&q=%20链%20'), schema), {
    status: 'running',
    q: '链',
  })
})

test('写回时去掉默认值、清掉页码、保留别的参数', () => {
  const next = new URLSearchParams('tab=members&status=running&page=3')
  writeQuery(next, schema, { status: 'all' }, ['page'])
  assert.equal(next.toString(), 'tab=members')
})

test('写回非默认值', () => {
  const next = new URLSearchParams('page=2')
  writeQuery(next, schema, { status: 'ended', q: '共识' }, ['page'])
  assert.equal(next.get('status'), 'ended')
  assert.equal(next.get('q'), '共识')
  assert.equal(next.has('page'), false)
})

test('筛选只重置所属列表的页码，另一个列表保留地址页码', () => {
  const next = new URLSearchParams('page=4&notice_page=2')
  writeQuery(next, schema, { status: 'running' }, ['notice_page'])
  assert.deepEqual(readQuery(next, schema), { status: 'running', q: '' })
  assert.equal(readPage(next, 'notice_page'), 1)
  assert.equal(readPage(next, 'page'), 4)
})

test('提交等价筛选时保留当前页', () => {
  const next = new URLSearchParams('q=chain&page=4')
  writeQuery(next, schema, { q: ' chain ' }, ['page'])
  assert.equal(next.toString(), 'q=chain&page=4')
})

test('页码只接受正整数,其余都回到第一页', () => {
  for (const raw of ['abc', '0', '-2', '2.5', '', '1e3']) {
    assert.equal(readPage(new URLSearchParams(`page=${raw}`), 'page'), 1, raw)
  }
  assert.equal(readPage(new URLSearchParams(''), 'page'), 1)
  assert.equal(readPage(new URLSearchParams('page=3'), 'page'), 3)
  assert.equal(readPage(new URLSearchParams('page=9007199254740993'), 'page'), 1)
  assert.equal(readPage(new URLSearchParams(`page=${'9'.repeat(400)}`), 'page'), 1)
})

test('page writes preserve filters and other lists', () => {
  const next = new URLSearchParams('tab=members&q=alex&page=4&notice_page=2')
  writePage(next, 'page', 3)
  assert.equal(next.toString(), 'tab=members&q=alex&page=3&notice_page=2')
  for (const page of [1, 0, 2.5, Infinity, Number.MAX_SAFE_INTEGER + 1]) {
    writePage(next, 'page', page)
    assert.equal(next.toString(), 'tab=members&q=alex&notice_page=2')
  }
})
