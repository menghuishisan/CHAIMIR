import { Text } from '@codemirror/state'

export function editorDocument(value: string) {
  const bom = value.startsWith('\ufeff') ? '\ufeff' : ''
  const content = value.slice(bom.length)
  const separator = content.match(/\r\n|\n|\r/)?.[0] ?? '\n'
  const doc = Text.of(content.split(/\r\n|\n|\r/))
  return { doc, serialize: (next: Text) => bom + next.sliceString(0, next.length, separator) }
}
