import { useContext, useEffect, useEffectEvent, useState } from 'react'
import { useLocation } from 'react-router'
import { useReducedMotion } from '@chaimir/ui'
import { ShellNavigationContext } from './shellNavigation'

interface AnchorTarget {
  id: string
  focusId?: string
}

function focusAnchor(anchor: AnchorTarget, root: HTMLElement, behavior: ScrollBehavior): boolean {
  const target = document.getElementById(anchor.id)
  if (!target || !root.contains(target)) return false
  const focus = anchor.focusId ? document.getElementById(anchor.focusId) : target
  focus?.focus({ preventScroll: true })
  target.scrollIntoView({ block: 'start', behavior })
  return true
}

function currentAnchor(root: HTMLElement, targets: readonly HTMLElement[]): string | undefined {
  const first = targets[0]?.id
  if (root.scrollTop <= 1) return first
  if (root.scrollHeight - root.clientHeight - root.scrollTop <= 1) return targets[targets.length - 1]?.id

  const top = root.getBoundingClientRect().top + root.clientTop
  let current = first
  for (const target of targets) {
    const margin = Number.parseFloat(getComputedStyle(target).scrollMarginTop) || 0
    // A section reached via scrollIntoView also counts in short windows.
    const offset = Math.max(root.clientHeight * 0.4, Math.min(margin, root.clientHeight))
    if (target.getBoundingClientRect().top - top <= offset + 1) current = target.id
  }
  return current
}

/** Track the visible section in the shell and focus a mounted target when jumping. */
export function useAnchorNavigation(items: readonly AnchorTarget[]) {
  const scrollport = useContext(ShellNavigationContext)?.scrollport
  const { hash, pathname } = useLocation()
  const reducedMotion = useReducedMotion()
  const [activeId, setActive] = useState<string | undefined>(items[0]?.id)

  useEffect(() => {
    const root = scrollport?.current
    if (!root) return
    const targets = items.flatMap(({ id }) => {
      const target = document.getElementById(id)
      return target && root.contains(target) ? [target] : []
    })
    let frame: number | undefined
    const schedule = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined
        setActive(currentAnchor(root, targets))
      })
    }
    const observer = new ResizeObserver(schedule)
    observer.observe(root)
    if (root.firstElementChild) observer.observe(root.firstElementChild)
    for (const target of targets) observer.observe(target)
    root.addEventListener('scroll', schedule, { passive: true })
    schedule()
    return () => {
      root.removeEventListener('scroll', schedule)
      observer.disconnect()
      if (frame !== undefined) cancelAnimationFrame(frame)
    }
  }, [items, scrollport])

  const focusFragment = useEffectEvent((fragment: string) => {
    const root = scrollport?.current
    if (!root || !fragment) return
    let id: string
    try {
      id = decodeURIComponent(fragment.slice(1))
    } catch {
      return
    }
    const anchor = items.find((item) => item.id === id)
    if (anchor) focusAnchor(anchor, root, 'instant')
  })
  useEffect(() => {
    focusFragment(hash)
  }, [hash, pathname])

  function onSelect(id: string): boolean {
    const root = scrollport?.current
    const anchor = items.find((item) => item.id === id)
    return !!root && !!anchor && focusAnchor(anchor, root, reducedMotion ? 'instant' : 'smooth')
  }

  return { activeId, onSelect }
}
