export function handOffRemovedFocus(
  element: HTMLElement | null,
  replacement?: () => HTMLElement | null,
) {
  if (!element) return
  const { ownerDocument } = element
  const pathname = ownerDocument.location.pathname
  return () => {
    if (!element.contains(ownerDocument.activeElement)) return
    const container = element.closest<HTMLElement>('form[tabindex], [role="dialog"][tabindex], [role="region"][tabindex], main[tabindex]')
    const dialog = replacement ? element.closest('[role="dialog"]') : null
    // A dialog's focus trap may park focus on the dialog itself before this runs.
    queueMicrotask(() => {
      const active = ownerDocument.activeElement
      if (element.isConnected || ownerDocument.location.pathname !== pathname ||
        (active !== ownerDocument.body && (!dialog || active !== dialog))) return
      const target = replacement ? replacement() : container
      if (target?.isConnected && target.dataset.state !== 'closed' &&
        (!dialog || (dialog.contains(target) && dialog.getAttribute('data-state') !== 'closed'))) {
        target.focus({ preventScroll: true })
      }
    })
  }
}
