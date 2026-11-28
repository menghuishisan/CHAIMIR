const CONFIG_LOAD_TIMEOUT_MS = 30_000

/** 在加载应用路由前读取同源配置；缺失或超时由启动错误屏处理。 */
export function loadRuntimeConfiguration(): Promise<void> {
  return new Promise((resolve, reject) => {
    const script = document.createElement('script')
    script.src = '/runtime-config.js'

    const finish = (error?: Error) => {
      window.clearTimeout(timer)
      script.onload = null
      script.onerror = null
      script.remove()
      if (error) reject(error)
      else resolve()
    }

    const timer = window.setTimeout(
      () => finish(new Error('部署配置读取超时')),
      CONFIG_LOAD_TIMEOUT_MS,
    )
    script.onload = () => finish()
    script.onerror = () => finish(new Error('部署配置读取失败'))
    document.head.append(script)
  })
}
