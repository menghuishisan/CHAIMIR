import { createSystem, createVirtualTypeScriptEnvironment } from '@typescript/vfs'
import { expose } from 'comlink'
import ts from 'typescript'
import type { Diagnostic } from '@codemirror/lint'

const libraries = import.meta.glob<string>('../node_modules/typescript/lib/lib*.d.ts', {
  eager: true, query: '?raw', import: 'default',
})

const files = new Map(Object.entries(libraries).map(([path, text]) => [`/${path.split('/').pop()}`, text]))
const environment = createVirtualTypeScriptEnvironment(createSystem(files), [], ts, {
  target: ts.ScriptTarget.ESNext,
  allowJs: true,
  jsx: ts.JsxEmit.Preserve,
  noEmit: true,
  types: [],
})
const { languageService } = environment

function updateDocument(path: string, value: string) {
  // VFS treats an empty string as a missing snapshot. Offsets in empty documents remain zero.
  const text = value || ' '
  const previous = environment.getSourceFile(path)
  if (!previous) environment.createFile(path, text)
  else if (previous.text !== text) environment.updateFile(path, text)
}

const service = {
  ready() { return true },
  diagnostics(path: string, text: string): Diagnostic[] {
    updateDocument(path, text)
    return [...languageService.getSyntacticDiagnostics(path), ...languageService.getSemanticDiagnostics(path)]
      .flatMap(diagnostic => {
        if (diagnostic.start === undefined || diagnostic.length === undefined) return []
        const severity = diagnostic.category === ts.DiagnosticCategory.Error ? 'error'
          : diagnostic.category === ts.DiagnosticCategory.Warning ? 'warning' : 'info'
        return [{
          from: diagnostic.start,
          to: diagnostic.start + diagnostic.length,
          message: ts.flattenDiagnosticMessageText(diagnostic.messageText, '\n'),
          severity,
          source: 'TypeScript',
        }]
      })
  },
  completions(path: string, text: string, position: number) {
    updateDocument(path, text)
    const result = languageService.getCompletionsAtPosition(path, position, {})
    if (!result) return null
    const replacement = result.optionalReplacementSpan
    return {
      from: replacement?.start,
      to: replacement ? replacement.start + replacement.length : undefined,
      options: result.entries.filter(entry => entry.kind !== ts.ScriptElementKind.warning)
        .map(({ name, kind }) => ({ label: name, type: kind })),
    }
  },
  hover(path: string, text: string, position: number) {
    updateDocument(path, text)
    const result = languageService.getQuickInfoAtPosition(path, position)
    if (!result) return null
    return {
      from: result.textSpan.start,
      to: result.textSpan.start + result.textSpan.length,
      text: [ts.displayPartsToString(result.displayParts), ts.displayPartsToString(result.documentation)]
        .filter(Boolean).join('\n\n'),
    }
  },
}

export type TypeScriptWorker = typeof service
expose(service)
