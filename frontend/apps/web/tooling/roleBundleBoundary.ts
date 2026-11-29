import path from 'node:path'
import { normalizePath, type Plugin } from 'vite'

export function roleBundleBoundary(): Plugin {
  let src: string
  return {
    name: 'chaimir-role-bundle-boundary',
    apply: 'build',
    configResolved(config) {
      src = normalizePath(path.resolve(config.root, 'src')) + '/'
    },
    generateBundle(_, bundle) {
      const chunks = new Map(Object.values(bundle).filter(chunk => chunk.type === 'chunk').map(chunk => [chunk.fileName, chunk]))
      const pending = [...chunks.values()].filter(chunk => chunk.isEntry)
      const visited = new Set<string>()
      while (pending.length) {
        const chunk = pending.pop()!
        if (visited.has(chunk.fileName)) continue
        visited.add(chunk.fileName)
        for (const id of chunk.moduleIds) {
          if (!id.startsWith(src)) continue
          const local = id.slice(src.length)
          if (local.startsWith('routes/sections/') || /^features\/[^/]+\/pages\/(student|teacher|school-admin|platform-admin)\//.test(local)) {
            this.error(`公共入口加载了角色模块 ${local} (${chunk.fileName})`)
          }
        }
        for (const name of chunk.imports) {
          const target = chunks.get(name)
          if (target) pending.push(target)
        }
        for (const name of chunk.dynamicImports) {
          const target = chunks.get(name)
          if (!target) continue
          // Rollup can combine a lazy section with its navigation and omit the facade ID.
          const targetModules = new Set(target.moduleIds)
          const edges = chunk.moduleIds.flatMap(importer =>
            (this.getModuleInfo(importer)?.dynamicallyImportedIds ?? [])
              .filter(id => targetModules.has(id))
              .map(id => ({ importer, id })),
          )
          const guarded = edges.length > 0 && edges.every(({ importer, id }) =>
            importer === src + 'routes/roleRoutes.tsx' &&
            id.startsWith(src + 'routes/sections/') && id.endsWith('Section.tsx'),
          )
          if (guarded) continue
          pending.push(target)
        }
      }
    },
  }
}
