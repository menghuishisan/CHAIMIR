import { invertedEffects } from '@codemirror/commands'
import { MapMode, RangeSet, RangeValue, StateEffect, StateField, Text, type EditorState, type Range } from '@codemirror/state'

class LineBreak extends RangeValue {
  readonly startSide = 1
  readonly endSide = 1
  readonly point = true
  readonly mapMode = MapMode.TrackAfter

  readonly separator: string

  constructor(separator: string) {
    super()
    this.separator = separator
  }
}

const restoreBreaks = StateEffect.define<RangeSet<LineBreak>>({ map: (marks, changes) => marks.map(changes) })

export function editorDocument(value: string) {
  const bom = value.startsWith('\ufeff') ? '\ufeff' : ''
  const parts = value.slice(bom.length).split(/(\r\n|\n|\r)/)
  const defaultBreak = parts[1] ?? '\n'
  const lines: string[] = []
  const exceptions: Range<LineBreak>[] = []
  let offset = 0
  for (let i = 0; i < parts.length; i += 2) {
    lines.push(parts[i])
    offset += parts[i].length
    const separator = parts[i + 1]
    if (separator && separator !== defaultBreak) exceptions.push(new LineBreak(separator).range(offset))
    offset += 1
  }

  const breaks = StateField.define({
    create: () => RangeSet.of(exceptions),
    update(marks, transaction) {
      return RangeSet.join([
        marks.map(transaction.changes),
        ...transaction.effects.flatMap(effect => effect.is(restoreBreaks) ? [effect.value] : []),
      ])
    },
  })

  return {
    doc: Text.of(lines),
    extensions: [
      breaks,
      invertedEffects.of(transaction => {
        const deleted: Range<LineBreak>[] = []
        const marks = transaction.startState.field(breaks)
        transaction.changes.iterChangedRanges((from, to) => {
          marks.between(from, to, (at, _, mark) => {
            if (at < to) deleted.push(mark.range(at))
          })
        })
        return deleted.length ? [restoreBreaks.of(RangeSet.of(deleted))] : []
      }),
    ],
    serialize(next: EditorState) {
      const marks = next.field(breaks)
      if (!marks.size) return bom + next.doc.sliceString(0, next.doc.length, defaultBreak)
      const mark = marks.iter()
      const cursor = next.doc.iter()
      let text = bom
      let position = 0
      let previousBreak = ''
      while (!cursor.next().done) {
        if (cursor.lineBreak) {
          const separator = mark.value && mark.from === position ? mark.value.separator : defaultBreak
          // Adjacent CR and LF would reopen as one CRLF and drop a line.
          text += previousBreak === '\r' && separator === '\n' ? '\r\n' : separator
          previousBreak = separator
          if (mark.value && mark.from === position) mark.next()
        } else {
          text += cursor.value
          previousBreak = ''
        }
        position += cursor.value.length
      }
      return text
    },
  }
}
