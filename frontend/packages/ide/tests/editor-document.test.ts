import assert from 'node:assert/strict'
import { test } from 'node:test'
import { history, redo, undo } from '@codemirror/commands'
import { EditorState } from '@codemirror/state'
import { editorDocument } from '../src/editor-document.ts'

test('file text round-trips without changing BOM or line ending style', () => {
  for (const value of [
    '\ufefffirst\r\nsecond\r\n',
    'first\nsecond\n',
    'first\rsecond\r',
    '\ufefffirst\nsecond\r\nthird\rfourth',
    '\ufeffsingle line',
    '',
  ]) {
    const document = editorDocument(value)
    assert.equal(document.serialize(EditorState.create({ doc: document.doc, extensions: document.extensions })), value)
  }
})

test('edited file text preserves its original BOM and line ending style', () => {
  const document = editorDocument('\ufefffirst\r\nsecond')
  const edited = EditorState.create({ doc: document.doc, extensions: document.extensions })
    .update({ changes: { from: 5, insert: ' revised' } })
    .state

  assert.equal(document.serialize(edited), '\ufefffirst revised\r\nsecond')
})

test('replace and delete mixed line breaks, then restore them with grouped undo and redo', () => {
  const value = '\ufeffa\nb\r\nc\rd'
  const document = editorDocument(value)
  let state = EditorState.create({ doc: document.doc, extensions: [history({ joinToEvent: () => true }), document.extensions] })
  state = state.update({ changes: { from: 3, to: 4 }, userEvent: 'delete' }).state
  state = state.update({ changes: { from: 4, to: 5 }, userEvent: 'delete' }).state
  assert.equal(document.serialize(state), '\ufeffa\nbcd')
  const dispatch = (transaction: ReturnType<EditorState['update']>) => { state = transaction.state }
  assert.equal(undo({ state, dispatch }), true)
  assert.equal(document.serialize(state), value)
  assert.equal(redo({ state, dispatch }), true)
  assert.equal(document.serialize(state), '\ufeffa\nbcd')
  assert.equal(undo({ state, dispatch }), true)
  state = state.update({ changes: { from: 3, insert: '\nnew' } }).state
  assert.equal(document.serialize(state), '\ufeffa\nb\nnew\r\nc\rd')
})

test('adjacent CR and LF retain two line boundaries after deleting their intervening text', () => {
  const document = editorDocument('a\nb\rx\nc')
  const state = EditorState.create({ doc: document.doc, extensions: document.extensions })
    .update({ changes: { from: 4, to: 5 } }).state
  assert.equal(document.serialize(state), 'a\nb\r\r\nc')
})
