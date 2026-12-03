declare module '*?worker' {
  const WorkerConstructor: {
    new (): Worker
  }

  export default WorkerConstructor
}

declare module '@xterm/xterm/css/xterm.css'
