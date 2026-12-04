import assert from 'node:assert/strict'
import { test } from 'node:test'
import { EditorState } from '@codemirror/state'
import { editorDocument } from '../src/editor-document.ts'

test('file text round-trips without changing BOM or line ending style', () => {
  for (const value of [
    '\ufefffirst\r\nsecond\r\n',
    'first\nsecond\n',
    'first\rsecond\r',
    '\ufeffsingle line',
    '',
  ]) {
    const document = editorDocument(value)
    assert.equal(document.serialize(document.doc), value)
  }
})

test('edited file text preserves its original BOM and line ending style', () => {
  const document = editorDocument('\ufefffirst\r\nsecond')
  const edited = EditorState.create({ doc: document.doc })
    .update({ changes: { from: 5, insert: ' revised' } })
    .state.doc

  assert.equal(document.serialize(edited), '\ufefffirst revised\r\nsecond')
})
