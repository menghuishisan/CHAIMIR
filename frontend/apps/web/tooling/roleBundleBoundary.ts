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
      const roleName = (name: string) => name.replace(/([a-z])([A-Z])/g, '$1-$2').toLowerCase()
      const pending = [...chunks.values()].filter(chunk => chunk.isEntry).map(chunk => ({ chunk, role: '' }))
      const visited = new Set<string>()
      while (pending.length) {
        const { chunk, role } = pending.pop()!
        const key = `${role}:${chunk.fileName}`
        if (visited.has(key)) continue
        visited.add(key)
        for (const id of chunk.moduleIds) {
          if (!id.startsWith(src)) continue
          const local = id.slice(src.length)
          const section = /^routes\/sections\/(.+?)(?:Section|Navigation|ImmersiveRoutes)\.tsx?$/.exec(local)
          const page = /^features\/[^/]+\/pages\/(student|teacher|school-admin|platform-admin)\//.exec(local)
          const owner = section ? roleName(section[1]) : page?.[1]
          if ((owner && owner !== role) || (!role && local.startsWith('routes/sections/'))) {
            this.error(role
              ? `${role} 跨角色加载 ${local} (${chunk.fileName})`
              : `公共入口加载了角色模块 ${local} (${chunk.fileName})`)
          }
        }
        for (const name of chunk.imports) {
          const target = chunks.get(name)
          if (target) pending.push({ chunk: target, role })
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
          if (guarded) {
            for (const { id } of edges) {
              const section = path.basename(id, '.tsx').replace(/Section$/, '')
              pending.push({ chunk: target, role: roleName(section) })
            }
          } else {
            pending.push({ chunk: target, role })
          }
        }
      }
    },
  }
}
