import type { DisposableHandle, EditorMountOptions } from './types'

export async function mountCodeEditor(container: HTMLElement, options: EditorMountOptions): Promise<DisposableHandle> {
  const { createCodeEditor } = await import('./code-editor-view')
  return createCodeEditor(container, options)
}
