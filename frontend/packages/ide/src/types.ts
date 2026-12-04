export interface DisposableHandle {
  dispose: () => void
}

export interface EditorMountOptions {
  path: string
  value: string
  signal?: AbortSignal
  readOnly?: boolean
  onChange?: (value: string) => void
}

export interface TerminalDimensions {
  cols: number
  rows: number
}

export interface TerminalMountOptions {
  initialText?: string
  onData?: (data: string) => void
  /** xterm生成的非UTF-8输入按字节透传,不经字符串编码。 */
  onBinary?: (data: ArrayBuffer) => void
  onResize?: (size: TerminalDimensions) => void
}

export interface MountedTerminal extends DisposableHandle {
  write: (data: string | Uint8Array) => void
  clear: () => void
  focus: () => void
  getSize: () => TerminalDimensions
}
