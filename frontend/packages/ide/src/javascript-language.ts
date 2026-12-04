import { autocompletion } from '@codemirror/autocomplete'
import { javascript } from '@codemirror/lang-javascript'
import { linter } from '@codemirror/lint'
import { hoverTooltip } from '@codemirror/view'
import { releaseProxy, wrap } from 'comlink'
import type { TypeScriptWorker } from './typescript.worker'

export async function javascriptLanguage(suffix: string, signal?: AbortSignal) {
  signal?.throwIfAborted()
  const path = `/document.${suffix}`
  const thread = new Worker(new URL('./typescript.worker.ts', import.meta.url), { type: 'module' })
  const service = wrap<TypeScriptWorker>(thread)
  const dispose = () => { service[releaseProxy](); thread.terminate() }
  const startup = new AbortController()
  const interrupted = new Promise<never>((_, reject) => {
    signal?.addEventListener('abort', () => reject(signal.reason), { signal: startup.signal })
    thread.addEventListener('error', event => {
      reject(new Error(event.message || 'TypeScript Worker failed to start'))
    }, { signal: startup.signal })
  })

  try {
    await Promise.race([service.ready(), interrupted])
    signal?.throwIfAborted()
  } catch (error) {
    dispose()
    throw error
  } finally {
    startup.abort()
  }

  return {
    extensions: [
      javascript({ typescript: ['ts', 'tsx', 'mts', 'cts'].includes(suffix), jsx: suffix === 'tsx' || suffix === 'jsx' }),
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
    ],
    dispose,
  }
}
