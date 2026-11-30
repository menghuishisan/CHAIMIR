import { createHash } from 'node:crypto'
import { createReadStream, existsSync, readFileSync, readdirSync } from 'node:fs'
import { basename, dirname, extname, join } from 'node:path'
import type { Plugin } from 'vite'

type Font = { name: string; stylesheet: string }

const assetDirectory = 'assets/fonts'
const fontFile = /^[\w.-]+\.woff2?$/

// Keep a font and its fragments together so the upstream CSS needs no rewriting.
export function fontAssetsPlugin(fonts: readonly Font[]): Plugin {
  let production = false
  const directories = new Map<string, string>()

  return {
    name: 'chaimir-font-assets',
    configResolved({ command }) {
      production = command === 'build'
    },
    buildStart() {
      if (!production) return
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
    configureServer(server) {
      server.middlewares.use(`/${assetDirectory}`, (request, response, next) => {
        const [, name, ...parts] = (request.url ?? '').split('?')[0].split('/')
        const font = fonts.find((candidate) => candidate.name === name)
        if (!font) return next()

        const relative = parts.join('/')
        const isStylesheet = relative === basename(font.stylesheet)
        if (!isStylesheet && !(parts.length === 2 && parts[0] === 'files' && fontFile.test(parts[1]))) return next()

        const file = join(dirname(font.stylesheet), relative)
        if (!existsSync(file)) return next()
        response.setHeader('Cache-Control', 'no-cache')
        response.setHeader('Content-Type', isStylesheet ? 'text/css; charset=utf-8' : `font/${extname(file).slice(1)}`)
        createReadStream(file).on('error', next).pipe(response)
      })
    },
    transformIndexHtml() {
      return fonts.map(({ name, stylesheet }) => {
        const directory = production ? directories.get(name) : `${assetDirectory}/${name}`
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
