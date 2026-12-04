import { resolve } from 'node:path'
import { normalizePath, type Plugin, type Rolldown } from 'vite'

const ordinaryLimit = 550_000
function staticClosure(entries: Rolldown.OutputChunk[], chunks: Map<string, Rolldown.OutputChunk>) {
  const visited = new Set<Rolldown.OutputChunk>()
  const pending = [...entries]
  while (pending.length) {
    const chunk = pending.pop()!
    if (visited.has(chunk)) continue
    visited.add(chunk)
    for (const name of chunk.imports) {
      const target = chunks.get(name)
      if (target) pending.push(target)
    }
  }
  return visited
}

function checkBytes(context: Rolldown.PluginContext, label: string, chunks: Iterable<Rolldown.OutputChunk>, limit: number) {
  let size = 0
  for (const chunk of chunks) size += Buffer.byteLength(chunk.code)
  if (size > limit) context.error(`${label}: ${size} B exceeds the JavaScript budget of ${limit} B`)
}

export function webJavaScriptBudget(ideSource: string): Plugin {
  const runtime = normalizePath(resolve(ideSource, 'code-editor-view.ts'))
  const mount = normalizePath(resolve(ideSource, 'code-editor.ts'))
  return {
    name: 'chaimir-web-javascript-budget',
    apply: 'build',
    // Replaces the generic Vite warning with a failing build check on actual load boundaries.
    config: () => ({ build: { chunkSizeWarningLimit: Infinity } }),
    generateBundle: { order: 'post', handler(_, bundle) {
      const chunks = new Map(Object.values(bundle).filter(chunk => chunk.type === 'chunk').map(chunk => [chunk.fileName, chunk]))
      const startup = staticClosure([...chunks.values()].filter(chunk => chunk.isEntry), chunks)
      checkBytes(this, 'Web startup', startup, ordinaryLimit)
      for (const chunk of chunks.values()) {
        checkBytes(this, chunk.fileName, [chunk], ordinaryLimit)
        if (!chunk.moduleIds.includes(runtime)) continue
        const info = this.getModuleInfo(runtime)
        if (startup.has(chunk) || !info || info.importers.length !== 0 ||
          info.dynamicImporters.length !== 1 || info.dynamicImporters[0] !== mount) {
          this.error('The CodeMirror view may only load through its editor mount')
        }
      }
    } },
  }
}

export function workerJavaScriptBudget(ideSource: string): Plugin {
  const typescriptWorker = normalizePath(resolve(ideSource, 'typescript.worker.ts'))
  return {
    name: 'chaimir-worker-javascript-budget',
    generateBundle: { order: 'post', handler(_, bundle) {
      const chunks = Object.values(bundle).filter(chunk => chunk.type === 'chunk')
      const entries = chunks.filter(chunk => chunk.isEntry)
      if (entries.length !== 1) this.error('Each Worker build must have one entry')
      const entry = entries[0]
      const source = normalizePath(entry.facadeModuleId ?? '')
      if (source === typescriptWorker) return
      checkBytes(this, `Worker ${entry.name}`, chunks, ordinaryLimit)
    } },
  }
}
