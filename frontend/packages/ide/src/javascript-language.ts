import { autocompletion } from '@codemirror/autocomplete'
import { javascript } from '@codemirror/lang-javascript'
import { linter } from '@codemirror/lint'
import { Compartment } from '@codemirror/state'
import { ViewPlugin, hoverTooltip } from '@codemirror/view'
import { releaseProxy, wrap } from 'comlink'
import type { TypeScriptWorker } from './typescript.worker'

const LANGUAGE_STARTUP_TIMEOUT_MS = 30_000

export function javascriptLanguage(suffix: string, onServiceError?: (error: unknown) => void) {
  const analysis = new Compartment()
  const workerPlugin = ViewPlugin.define((view) => {
    const lifetime = new AbortController()
    const { signal } = lifetime
    let stop = () => lifetime.abort()

    function fail(error: unknown) {
      if (signal.aborted) return
      stop()
      view.dispatch({ effects: analysis.reconfigure([]) })
      onServiceError?.(error)
    }

    // Start after the view is usable. Syntax and text editing do not depend on the Worker.
    void Promise.resolve().then(async () => {
      if (signal.aborted) return
      const thread = new Worker(new URL('./typescript.worker.ts', import.meta.url), { type: 'module' })
      const service = wrap<TypeScriptWorker>(thread)
      const timeout = setTimeout(() => fail(new Error('TypeScript Worker startup timed out')), LANGUAGE_STARTUP_TIMEOUT_MS)
      stop = () => {
        if (signal.aborted) return
        lifetime.abort()
        clearTimeout(timeout)
        try { service[releaseProxy]() } finally { thread.terminate() }
      }
      thread.addEventListener('error', event => fail(event.error ?? new Error(event.message || 'TypeScript Worker failed')), { signal })
      thread.addEventListener('messageerror', () => fail(new Error('TypeScript Worker response could not be read')), { signal })
      await service.ready()
      if (signal.aborted) return
      clearTimeout(timeout)
      view.dispatch({ effects: analysis.reconfigure(languageAnalysis(service, `/document.${suffix}`)) })
    }).catch(fail)

    return { destroy: () => stop() }
  })

  return [
    javascript({ typescript: ['ts', 'tsx', 'mts', 'cts'].includes(suffix), jsx: suffix === 'tsx' || suffix === 'jsx' }),
    analysis.of([]),
    workerPlugin,
  ]
}

function languageAnalysis(service: ReturnType<typeof wrap<TypeScriptWorker>>, path: string) {
  return [
    linter(view => service.diagnostics(path, view.state.doc.toString())),
    autocompletion({ override: [async context => {
      const word = context.matchBefore(/[\w$]*/)
      if (!context.explicit && !word?.text && context.state.sliceDoc(Math.max(0, context.pos - 1), context.pos) !== '.') return null
      const result = await service.completions(path, context.state.doc.toString(), context.pos)
      return result && {
        from: result.from ?? word?.from ?? context.pos,
        to: result.to ?? context.pos,
        options: result.options,
      }
    }] }),
    hoverTooltip(async (view, position) => {
      const state = view.state
      const hover = await service.hover(path, state.doc.toString(), position)
      if (!hover || view.state.doc !== state.doc) return null
      return {
        pos: hover.from,
        end: hover.to,
        above: true,
        create: () => {
          const dom = document.createElement('pre')
          dom.className = 'cm-type-info'
          dom.textContent = hover.text
          return { dom }
        },
      }
    }),
  ]
}
