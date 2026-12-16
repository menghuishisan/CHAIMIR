import { createHash } from 'node:crypto'
import { readFileSync, readdirSync } from 'node:fs'
import { basename, dirname, join } from 'node:path'
import type { Plugin } from 'vite'

type Font = { name: string; stylesheet: string }

const assetDirectory = 'assets/fonts'
const fontFile = /^[\w.-]+\.woff2?$/

// Keep a font and its fragments together so the upstream CSS needs no rewriting.
export function fontAssetsPlugin(fonts: readonly Font[]): Plugin {
  const directories = new Map<string, string>()

  return {
    name: 'chaimir-font-assets',
    apply: 'build',
    buildStart() {
      directories.clear()
      for (const { name, stylesheet } of fonts) {
        const root = dirname(stylesheet)
        const fragments = readdirSync(join(root, 'files'), { withFileTypes: true })
          .filter((entry) => entry.isFile() && fontFile.test(entry.name))
          .map((entry) => `files/${entry.name}`)
          .sort()
        if (fragments.length === 0) throw new Error(`No font fragments found for ${name}`)
        const hash = createHash('sha256')
        const assets = [basename(stylesheet), ...fragments].map((fileName) => {
          const file = join(root, fileName)
          const source = readFileSync(file)
          this.addWatchFile(file)
          hash.update(fileName).update('\0').update(createHash('sha256').update(source).digest())
          return { fileName, source }
        })
        const directory = `${assetDirectory}/${name}/${hash.digest('hex').slice(0, 32)}`
        directories.set(name, directory)
        for (const { fileName, source } of assets) {
          this.emitFile({ type: 'asset', fileName: `${directory}/${fileName}`, source })
        }
      }
    },
    transformIndexHtml() {
      return fonts.map(({ name, stylesheet }) => {
        const directory = directories.get(name)
        if (!directory) throw new Error(`No built font assets for ${name}`)
        return {
          tag: 'link',
          attrs: { rel: 'stylesheet', href: `/${directory}/${basename(stylesheet)}` },
          injectTo: 'head-prepend',
        }
      })
    },
  }
}
