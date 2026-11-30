// useVisiblePolling 在条件成立且页面可见时按间隔执行一次检查(设计 §6.7:后台处理中的对象就地更新)。
// 页面切到后台标签页时停止,切回来立即补一次再继续;条件不成立时完全不读。
// 计时器只负责调度；异步资源的请求和结果归属由资源本身处理。

import { useLayoutEffect, useRef } from 'react'
import { startVisiblePolling } from './visiblePolling'

/** 返回异步任务的 tick 完成后再计时；不承担调用方请求结果的归属。 */
export function useVisiblePolling(active: boolean, tick: () => void | Promise<void>, intervalMs: number): void {
  // 始终调用最新的 tick,计时器不因调用方重新渲染而重建
  const tickRef = useRef(tick)
  const pollingRef = useRef<ReturnType<typeof startVisiblePolling> | null>(null)
  useLayoutEffect(() => {
    tickRef.current = tick
  }, [tick])

  useLayoutEffect(() => {
    const polling = startVisiblePolling(() => tickRef.current())
    pollingRef.current = polling
    return () => {
      polling.dispose()
      pollingRef.current = null
    }
  }, [])

  useLayoutEffect(() => {
    pollingRef.current?.setDelay(active ? intervalMs : undefined)
  }, [active, intervalMs])
}
