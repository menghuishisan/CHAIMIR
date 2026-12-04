interface ImportMeta {
  glob<T>(pattern: string, options: { eager: true; query: '?raw'; import: 'default' }): Record<string, T>
}

declare module '@xterm/xterm/css/xterm.css'
