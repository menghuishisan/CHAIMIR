import type { PaginatedResponse } from '@chaimir/api-client'
import { useAsyncResource } from '../../hooks'

/** One row is enough to read the server's total for the dashboard item's scope. */
export function useDashboardTotal(
  load: (page: { page: number; size: number }) => Promise<PaginatedResponse<unknown>>,
  refreshVersion: number,
) {
  return useAsyncResource(async () => (await load({ page: 1, size: 1 })).total, [], undefined, refreshVersion)
}
