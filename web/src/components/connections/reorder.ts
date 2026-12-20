import type { ProviderConnection } from '../../api/client'
import { isBannedConnection } from '../../lib/ban'
import { isConnectionError } from './types'

/**
 * The rows the connection tabs show, in display order.
 *
 * The priority arrows act on this filtered list. `providerConnections` holds
 * every status (active, error, banned); using its index on a tab's rows shifts
 * the indices whenever error/banned rows sit in between, so an arrow then
 * targets a different connection than the one that was clicked.
 */
export function visibleConnections(
  connections: ProviderConnection[],
  tab: 'active' | 'error' | 'banned',
): ProviderConnection[] {
  if (tab === 'banned') return connections.filter(isBannedConnection)
  return connections.filter((c) => !isBannedConnection(c) && (tab === 'error' ? isConnectionError(c) : !isConnectionError(c)))
}

/**
 * The neighbour a chevron swap touches, for the row at `idx` in `visible`.
 * Returns null at either end of the list, which is also what disables the
 * button, so the click path and the disabled state can never disagree.
 */
export function neighbor(visible: ProviderConnection[], idx: number, delta: -1 | 1): ProviderConnection | null {
  const target = visible[idx + delta]
  return target ?? null
}