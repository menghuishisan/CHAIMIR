import { StreamLanguage } from '@codemirror/language'
import { linter } from '@codemirror/lint'
import type { Extension } from '@codemirror/state'

interface EditorLanguage {
  extensions: Extension
  dispose?: () => void
}

const languages = new Map<string, () => Promise<Extension>>([
  ['css', async () => (await import('@codemirror/lang-css')).css()],
  ['go', async () => (await import('@codemirror/lang-go')).go()],
  ['html', async () => (await import('@codemirror/lang-html')).html()],
  ['java', async () => (await import('@codemirror/lang-java')).java()],
  ['json', async () => {
    const { json, jsonParseLinter } = await import('@codemirror/lang-json')
    return [json(), linter(jsonParseLinter())]
  }],
  ['md', async () => (await import('@codemirror/lang-markdown')).markdown()],
  ['py', async () => (await import('@codemirror/lang-python')).python()],
  ['rs', async () => (await import('@codemirror/lang-rust')).rust()],
  ['sh', async () => {
    const { shell } = await import('@codemirror/legacy-modes/mode/shell')
    return StreamLanguage.define(shell)
  }],
  ['sol', async () => (await import('@replit/codemirror-lang-solidity')).solidity],
  ['toml', async () => {
    const { toml } = await import('@codemirror/legacy-modes/mode/toml')
    return StreamLanguage.define(toml)
  }],
  ['yaml', async () => (await import('@codemirror/lang-yaml')).yaml()],
])

export async function editorLanguage(path: string, signal?: AbortSignal): Promise<EditorLanguage> {
  const name = path.slice(path.lastIndexOf('/') + 1)
  const dot = name.lastIndexOf('.')
  const suffix = dot < 0 ? '' : name.slice(dot + 1).toLowerCase()
  if (suffix === 'ts' || suffix === 'tsx' || suffix === 'js' || suffix === 'jsx' || suffix === 'mjs' || suffix === 'mts' || suffix === 'cts' || suffix === 'cjs') {
    const { javascriptLanguage } = await import('./javascript-language')
    return javascriptLanguage(suffix, signal)
  }
  const load = languages.get(suffix === 'yml' ? 'yaml' : suffix)
  return { extensions: load ? await load() : [] }
}
