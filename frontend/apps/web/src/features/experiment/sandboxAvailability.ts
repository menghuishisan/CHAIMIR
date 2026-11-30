import { useCallback, useEffect, useLayoutEffect, useMemo, useState } from 'react'
import type { SandboxInstance } from '@chaimir/api-client'
import { useVisiblePolling } from '../../hooks/useVisiblePolling'
import { sandboxAvailability, type SandboxAvailability } from '../sandbox/rules'

interface SandboxDetails {
  getInstance(id: string): Promise<Pick<SandboxInstance, 'phase' | 'status'>>
}
type PublishAvailability = (id: string, value: SandboxAvailability) => void

export function createBackgroundSandboxReads(boundIds: readonly string[], openedId?: string) {
  const ids = boundIds.filter((id) => id !== openedId)
  let latest = 0
  return {
    ids,
    invalidate() {
      latest += 1
    },
    async refresh(sandbox: SandboxDetails, publish: PublishAvailability) {
      const request = ++latest
      await Promise.all(ids.map(async (id) => {
        let availability: SandboxAvailability
        try {
          availability = sandboxAvailability(await sandbox.getInstance(id))
        } catch {
          availability = 'unavailable'
        }
        if (request === latest) publish(id, availability)
      }))
    },
  }
}

export function experimentSandboxGates(
  boundIds: readonly string[],
  stageIds: readonly string[],
  availabilityOf: (id: string) => SandboxAvailability | undefined,
) {
  const allReady = boundIds.every((id) => availabilityOf(id) === 'ready')
  return {
    allReady,
    stageReady: stageIds.every((id) => availabilityOf(id) === 'ready'),
    hasFailure: boundIds.some((id) => {
      const state = availabilityOf(id)
      return state === 'failed' || state === 'unavailable'
    }),
  }
}

export function useExperimentSandboxAvailability(
  boundIds: readonly string[],
  stageIds: readonly string[],
  openedId: string | undefined,
  observeBackground: boolean,
  refreshKey: number,
  sandbox: SandboxDetails,
) {
  // M7 can return fresh instance objects without changing resource membership.
  const boundIdsKey = JSON.stringify([...boundIds].sort())
  const background = useMemo(
    () => createBackgroundSandboxReads(observeBackground ? JSON.parse(boundIdsKey) as string[] : [], openedId),
    [boundIdsKey, observeBackground, openedId],
  )
  const session = useMemo(() => ({ openedId }), [openedId])
  const [selected, setSelected] = useState<{ session: typeof session; value: SandboxAvailability }>()
  const [snapshot, setSnapshot] = useState<{
    scope: typeof background
    values: Record<string, SandboxAvailability>
  }>()

  const onAvailabilityChange = useCallback<PublishAvailability>((id, value) => {
    if (id === session.openedId) setSelected({ session, value })
  }, [session])

  const refresh = useCallback(() => background.refresh(sandbox, (id, value) => {
    setSnapshot((previous) => ({
      scope: background,
      values: { ...(previous?.scope === background ? previous.values : {}), [id]: value },
    }))
  }), [background, sandbox])

  useLayoutEffect(() => () => background.invalidate(), [background, refresh, refreshKey])
  useEffect(() => {
    void refresh()
  }, [refresh, refreshKey])

  const others = snapshot?.scope === background ? snapshot.values : undefined
  useVisiblePolling(background.ids.some((id) => {
    const value = others?.[id]
    return value === undefined || value === 'preparing' || value === 'unavailable'
  }), refresh, 3000)

  const gates = experimentSandboxGates(boundIds, stageIds, (id) =>
    id === openedId ? (selected?.session === session ? selected.value : undefined) : others?.[id]
  )
  return { ...gates, onAvailabilityChange }
}
