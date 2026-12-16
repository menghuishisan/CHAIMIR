import { useMemo, useSyncExternalStore } from 'react'

export function useMediaQuery(query: string): boolean {
  const { subscribe, snapshot } = useMemo(() => {
    const media = typeof window === 'undefined' ? undefined : window.matchMedia(query)
    return {
      subscribe(notify: () => void) {
        media?.addEventListener('change', notify)
        return () => media?.removeEventListener('change', notify)
      },
      snapshot: () => media?.matches ?? false,
    }
  }, [query])

  return useSyncExternalStore(subscribe, snapshot, () => false)
}

/** 与日常壳和沉浸工作台的 Tailwind lg 布局边界一致。 */
export function useDesktopLayout(): boolean {
  return useMediaQuery('(min-width: 64rem)')
}

export function useReducedMotion(): boolean {
  return useMediaQuery('(prefers-reduced-motion: reduce)')
}
