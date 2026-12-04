import { autocompletion, closeBrackets, closeBracketsKeymap, completionKeymap } from '@codemirror/autocomplete'
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands'
import { bracketMatching, HighlightStyle, foldGutter, foldKeymap, indentOnInput, indentUnit, syntaxHighlighting } from '@codemirror/language'
import { lintKeymap } from '@codemirror/lint'
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search'
import { EditorState } from '@codemirror/state'
import { EditorView, drawSelection, highlightActiveLine, highlightActiveLineGutter, highlightSpecialChars, keymap, lineNumbers } from '@codemirror/view'
import { tags } from '@lezer/highlight'
import { editorDocument } from './editor-document'
import { editorLanguage } from './editor-language'
import type { DisposableHandle, EditorMountOptions } from './types'

const theme = EditorView.theme({
  '&': { height: '100%', backgroundColor: 'var(--color-terminal)', color: 'var(--color-on-dark)' },
  '.cm-scroller': { overflow: 'auto', font: '14px var(--font-mono)' },
  '.cm-gutters': { backgroundColor: 'var(--color-terminal)', color: 'var(--color-on-dark-sub)', borderColor: 'var(--color-dark-line)' },
  '.cm-activeLine, .cm-activeLineGutter': { backgroundColor: 'var(--color-dark-surface)' },
  '.cm-cursor': { borderLeftColor: 'var(--color-accent)' },
  '.cm-tooltip, .cm-panels': { backgroundColor: 'var(--color-dark-elevated)', borderColor: 'var(--color-dark-line)' },
  '.cm-type-info': { margin: 0, padding: '0.5rem', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' },
}, { dark: true })

const codeHighlight = HighlightStyle.define([
  { tag: [tags.comment, tags.meta], color: 'var(--color-on-dark-sub)' },
  { tag: [tags.keyword, tags.operatorKeyword], color: 'var(--color-on-dark-violet)' },
  { tag: [tags.bool, tags.atom, tags.number, tags.regexp], color: 'var(--color-on-dark-amber)' },
  { tag: [tags.string, tags.character], color: 'var(--color-accent)' },
  { tag: [tags.typeName, tags.className, tags.tagName, tags.attributeName], color: 'var(--color-on-dark-blue)' },
  { tag: tags.link, textDecoration: 'underline' },
  { tag: [tags.heading, tags.strong], fontWeight: 'bold' },
  { tag: tags.emphasis, fontStyle: 'italic' },
  { tag: tags.strikethrough, textDecoration: 'line-through' },
  { tag: tags.invalid, color: 'var(--color-on-dark-danger)' },
])

const editing = [
  lineNumbers(), highlightActiveLine(), highlightActiveLineGutter(), highlightSpecialChars(),
  drawSelection(), history(), foldGutter(), syntaxHighlighting(codeHighlight),
  indentOnInput(), indentUnit.of('  '), EditorState.tabSize.of(2), bracketMatching(), closeBrackets(),
  autocompletion(), highlightSelectionMatches(),
  keymap.of([
    ...closeBracketsKeymap,
    // Workbench grading and submission own this shortcut.
    ...defaultKeymap.filter(({ key }) => key !== 'Mod-Enter'),
    ...historyKeymap, ...searchKeymap, ...foldKeymap, ...completionKeymap, ...lintKeymap,
  ]),
]

export async function createCodeEditor(container: HTMLElement, options: EditorMountOptions): Promise<DisposableHandle> {
  const document = editorDocument(options.value)
  const language = await editorLanguage(options.path, options.signal)
  try {
    options.signal?.throwIfAborted()
    const view = new EditorView({
      parent: container,
      state: EditorState.create({
        doc: document.doc,
        extensions: [
          editing, theme, language.extensions,
          EditorState.readOnly.of(options.readOnly ?? false),
          EditorView.editable.of(!options.readOnly),
          EditorView.contentAttributes.of({ 'aria-label': options.path, tabindex: '0' }),
          EditorView.updateListener.of(update => {
            if (update.docChanged) options.onChange?.(document.serialize(update.state.doc))
          }),
        ],
      }),
    })
    return { dispose() {
      try { view.destroy() } finally { language.dispose?.() }
    } }
  } catch (error) {
    language.dispose?.()
    throw error
  }
}
