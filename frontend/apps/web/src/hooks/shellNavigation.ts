import { createContext, useContext, useRef, useState, type RefObject } from 'react'
import { useLocation } from 'react-router'

export const ShellNavigationContext = createContext<{
  scrollport: RefObject<HTMLDivElement | null>
  focusContent: () => void
} | null>(null)

/** On the same page Radix restores focus. When the trigger is gone, focus belongs to the page. */
export function useShellOverlay(enabled = true) {
  const { pathname } = useLocation()
  const shell = useContext(ShellNavigationContext)
  const [openPath, setOpenPath] = useState<string>()
  const openedAt = useRef(pathname)
  const open = enabled && openPath === pathname
  if (openPath !== undefined && !open) setOpenPath(undefined)

  function onOpenChange(next: boolean) {
    if (next) openedAt.current = pathname
    setOpenPath(next ? pathname : undefined)
  }

  function onCloseAutoFocus(event: Event) {
    if (enabled && openedAt.current === pathname) return
    event.preventDefault()
    // A modal can retain focus until its closing animation ends.
    if (document.activeElement === document.body) shell?.focusContent()
  }

  return { open, onOpenChange, onCloseAutoFocus }
}
