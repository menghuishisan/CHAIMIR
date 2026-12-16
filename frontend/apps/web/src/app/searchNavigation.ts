import { createContext } from 'react'
import type { DataRouter, Location } from 'react-router'

export type SearchEdit = (params: URLSearchParams) => void

type WriteSearch = (origin: Location, edit: SearchEdit) => void

export const SearchNavigationContext = createContext<WriteSearch | null>(null)

export function createSearchNavigation(router: Pick<DataRouter, 'state' | 'navigate'>): WriteSearch {
  let pending: { key: string; edits: SearchEdit[] } | undefined

  function mayWrite(key: string) {
    const { location, navigation, blockers } = router.state
    return location.key === key && navigation.state === 'idle'
      && !Array.from(blockers.values()).some((blocker) => blocker.state !== 'unblocked')
  }

  return (origin, edit) => {
    if (!mayWrite(origin.key)) return
    if (pending?.key === origin.key) {
      pending.edits.push(edit)
      return
    }
    const batch = { key: origin.key, edits: [edit] }
    pending = batch
    queueMicrotask(() => {
      if (pending !== batch) return
      pending = undefined
      if (!mayWrite(batch.key)) return

      const { pathname, search, hash, state } = router.state.location
      const params = new URLSearchParams(search)
      const previous = params.toString()
      for (const apply of batch.edits) apply(params)
      const next = params.toString()
      if (next !== previous) {
        void router.navigate({ pathname, search: next && `?${next}`, hash }, { replace: true, state })
      }
    })
  }
}
