// Connection grouping, sorting and pagination helpers.
import { calculatePercentage } from './format'
import {
  DEPLETED_QUOTA_THRESHOLD,
  QUOTA_CACHE_KEY,
  type NormalizedQuota,
  type Pagination,
  type ProviderConnectionLike,
  type QuotaEntry,
  type Totals,
} from './types'


export function getConnectionLabel(connection: ProviderConnectionLike): string | null {
  return (
    connection.name?.trim() ||
    connection.email?.trim() ||
    connection.displayName?.trim() ||
    null
  )
}

// Stable group-by-provider: first-seen provider order, original order within group.
function groupByProviderStable<T extends ProviderConnectionLike>(connections: T[]): T[] {
  const seen = new Map<string, T[]>()
  for (const conn of connections) {
    const key = conn.provider || ''
    if (!seen.has(key)) seen.set(key, [])
    seen.get(key)!.push(conn)
  }
  return Array.from(seen.values()).flat()
}

export interface ProviderConnectionGroup<T> {
  provider: string
  connections: T[]
}

// Fold a sorted connection list into per-provider groups. Order within a group
// follows the input order (the caller's sort), and providers keep first-seen
// order, so a grouped list reads the same way as the flat one.
export function groupConnectionsByProvider<T extends { provider: string }>(
  connections: T[],
): ProviderConnectionGroup<T>[] {
  const groups = new Map<string, T[]>()
  for (const conn of connections) {
    const key = conn.provider || ''
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key)!.push(conn)
  }
  return Array.from(groups, ([provider, list]) => ({ provider, connections: list }))
}

/**
 * Reorders provider groups to honour the operator's saved order.
 *
 * The stored list is a preference, not the source of truth for which providers
 * exist: a provider the operator arranged but has since removed from the
 * catalog is dropped, and a provider that appeared after they arranged the list
 * lands after the ones they placed instead of vanishing or appearing on top.
 * Without that repair a new provider would render below every arranged one —
 * and a stale id would be a group that can never render.
 */
export function orderProviderGroups<T>(
  groups: ProviderConnectionGroup<T>[],
  order: readonly string[],
): ProviderConnectionGroup<T>[] {
  if (order.length === 0) return groups
  const rank = new Map<string, number>()
  order.forEach((provider, index) => rank.set(provider, index))
  const arranged = groups
    .filter((group) => rank.has(group.provider))
    .sort((a, b) => rank.get(a.provider)! - rank.get(b.provider)!)
  const rest = groups.filter((group) => !rank.has(group.provider))
  return [...arranged, ...rest]
}

// Upstream emits Codex quota rows in this order. Unknown keys sort last but
// keep a stable relative position, so a new window never displaces the known
// ones.
export function getConnectionQuotaRemaining(
  connection: ProviderConnectionLike,
  quotaData: Record<string, QuotaEntry | undefined>,
): number {
  const quota = quotaData[connection.id]?.quotas?.[0]
  if (!quota) return Number.POSITIVE_INFINITY
  if (typeof quota.remaining === 'number') return quota.remaining
  return Number.POSITIVE_INFINITY
}

// A connection with no finite quota total is not healthy by default: Ollama
// Cloud reports "no usage limits" and must be unknown, never bulk-enabled as
// available. Explicitly classified rows keep their status.
export function getQuotaStatus(quota: NormalizedQuota): 'available' | 'depleted' | 'unknown' {
  if (quota.quotaStatus) return quota.quotaStatus
  if (!Number.isFinite(quota.total) || quota.total <= 0) return 'unknown'
  const usedPercentage = calculatePercentage(quota.used, quota.total)
  if (!Number.isFinite(usedPercentage)) return 'unknown'
  return usedPercentage <= DEPLETED_QUOTA_THRESHOLD ? 'depleted' : 'available'
}

export function isConnectionQuotaUnknown(
  connection: ProviderConnectionLike,
  quotaData: Record<string, QuotaEntry | undefined>,
): boolean {
  const quotas = quotaData[connection.id]?.quotas || []
  return quotas.length > 0 && quotas.every((quota) => getQuotaStatus(quota) === 'unknown')
}

export function isConnectionEligibleForBulkEnable(
  connection: ProviderConnectionLike,
  quotaData: Record<string, QuotaEntry | undefined>,
): boolean {
  const quotas = quotaData[connection.id]?.quotas || []
  if (quotas.length === 0) return true
  if (quotas.some((quota) => getQuotaStatus(quota) === 'depleted')) return false
  return !isConnectionQuotaUnknown(connection, quotaData)
}

export function sortVisibleConnections<T extends ProviderConnectionLike>(
  connections: T[],
  quotaData: Record<string, QuotaEntry | undefined>,
  expiringFirst: boolean,
  providerFilter: string,
  quotaSortMode: string,
): T[] {
  if (providerFilter === 'codex' && quotaSortMode !== 'default') {
    return [...connections].sort((a, b) => {
      const remainingA = getConnectionQuotaRemaining(a, quotaData)
      const remainingB = getConnectionQuotaRemaining(b, quotaData)
      const remainingDiff =
        quotaSortMode === 'remaining-asc' ? remainingA - remainingB : remainingB - remainingA
      if (remainingDiff !== 0) return remainingDiff
      return (getConnectionLabel(a) || '').localeCompare(getConnectionLabel(b) || '')
    })
  }

  if (!expiringFirst) return groupByProviderStable(connections)

  const getEarliestResetTime = (connection: ProviderConnectionLike): number => {
    const resetTimes = (quotaData[connection.id]?.quotas || [])
      .map((quota) =>
        quota.resetAt ? new Date(quota.resetAt).getTime() : Number.POSITIVE_INFINITY,
      )
      .filter((time) => Number.isFinite(time))
    return resetTimes.length > 0 ? Math.min(...resetTimes) : Number.POSITIVE_INFINITY
  }

  return [...connections].sort((a, b) => {
    const statusRank = (conn: T) => (isConnectionQuotaUnknown(conn, quotaData) ? 1 : 0)
    const statusDiff = statusRank(a) - statusRank(b)
    if (statusDiff !== 0) return statusDiff
    const expiryDiff = getEarliestResetTime(a) - getEarliestResetTime(b)
    if (expiryDiff !== 0) return expiryDiff
    return (
      (a.provider || '').localeCompare(b.provider || '') ||
      (getConnectionLabel(a) || '').localeCompare(getConnectionLabel(b) || '')
    )
  })
}

export function buildLoadingState(connections: ProviderConnectionLike[]): Record<string, boolean> {
  const next: Record<string, boolean> = {}
  connections.forEach((c) => {
    next[c.id] = true
  })
  return next
}

export function filterQuotaStateByConnections<V>(
  state: Record<string, V>,
  connections: ProviderConnectionLike[],
): Record<string, V> {
  const visibleIds = new Set(connections.map((c) => c.id))
  return Object.fromEntries(Object.entries(state).filter(([id]) => visibleIds.has(id)))
}

export function getConnectionsPageRange(pagination: Pagination): { start: number; end: number } {
  if (!pagination.total) return { start: 0, end: 0 }
  const start = (pagination.page - 1) * pagination.pageSize + 1
  const end = Math.min(pagination.page * pagination.pageSize, pagination.total)
  return { start, end }
}

export function getConnectionsEmptyMessage(
  totals: Totals,
  providerFilter: string,
  accountFilter: string,
): { icon: string; title: string; description: string } {
  if (!totals.eligibleConnections) {
    return {
      icon: 'cloud_off',
      title: 'No Providers Connected',
      description: 'Connect to providers with OAuth to track your API quota limits and usage.',
    }
  }
  if (!totals.providerFilteredConnections) {
    return {
      icon: 'filter_alt_off',
      title: 'No Accounts Match Current Filters',
      description:
        providerFilter === 'all'
          ? 'Try changing the account status filter to see more quota trackers.'
          : `No ${accountFilter === 'inactive' ? 'turned off' : accountFilter === 'active' ? 'active' : 'matching'} accounts found for ${providerFilter}.`,
    }
  }
  return {
    icon: 'filter_alt_off',
    title: 'No Accounts On This Page',
    description: 'Try moving to another page or refreshing the current filters.',
  }
}

export function getPageSizeLabel(pageSize: number, isCustomPageSize: boolean): string {
  return isCustomPageSize ? `Custom: ${pageSize} / page` : `${pageSize} / page`
}

export function getConnectionsPaginationSummary(pagination: Pagination): string {
  const { start, end } = getConnectionsPageRange(pagination)
  return `Showing ${start}-${end} of ${pagination.total}`
}

export function shouldResetPage(previousValue: string, nextValue: string): boolean {
  return previousValue !== nextValue
}

export function getProviderOptions(dataProviderOptions?: string[]): string[] {
  return dataProviderOptions || []
}

export function getSafePagination(pagination: Pagination | undefined, fallbackPageSize: number): Pagination {
  return (
    pagination || {
      page: 1,
      pageSize: fallbackPageSize,
      total: 0,
      totalPages: 1,
    }
  )
}

export function getSafeTotals(
  totals: Totals | undefined,
  fallbackTotal = 0,
  paginationTotal?: number,
): Totals {
  return (
    totals || {
      eligibleConnections: fallbackTotal,
      providerFilteredConnections: paginationTotal ?? fallbackTotal,
    }
  )
}

// ─── Quota cache (localStorage) ─────────────────────────────────────────────
export function getQuotaCache(): Record<string, QuotaEntry> {
  if (typeof window === 'undefined') return {}
  try {
    const cached = window.localStorage.getItem(QUOTA_CACHE_KEY)
    return cached ? JSON.parse(cached) : {}
  } catch (error) {
    console.error('Error reading quota cache:', error)
    return {}
  }
}

export function setQuotaCache(connectionId: string, quotaEntry: QuotaEntry): void {
  if (typeof window === 'undefined') return
  try {
    const cache = getQuotaCache()
    cache[connectionId] = {
      ...quotaEntry,
      cachedAt: new Date().toISOString(),
    }
    window.localStorage.setItem(QUOTA_CACHE_KEY, JSON.stringify(cache))
  } catch (error) {
    console.error('Error writing quota cache:', error)
  }
}

// ─── Formatting ──────────────────────────────────────────────────────────────

// ─── Offline quota snapshot ──────────────────────────────────────────────────
// The quota tracker fetches every visible connection on load and on every
// auto-refresh tick. After PR #2538 the server answers a turned-off
// connection with 400 "Connection is turned off." instead of spending a
// refresh or an upstream call on it, so the tracker must not send those
// requests at all: a 400 would also be indistinguishable from a real outage
// on a row the operator can still see, and it would overwrite the last good
// reading with an error.
export interface OfflineQuotaSnapshot {
  /** The quota reading the page last showed for this connection. */
  quotaEntry: QuotaEntry | null
  /** When that reading was captured, when the cache said so. */
  capturedAt: string | null
}

export interface OfflineQuotaView {
  connection: ProviderConnectionLike
  /** The retained reading, or null when the page never saw a good one. */
  quotaEntry: QuotaEntry | null
  /** When that reading was captured, or null when the cache did not say. */
  capturedAt: string | null
  /** Age of the retained reading in seconds, or null without a timestamp. */
  ageSeconds: number | null
  /** False when the reading has no usable timestamp and cannot be aged. */
  isStale: boolean
  /** True when the gateway read the connection as turned off. */
  isDisabled: boolean
}

// readQuotaCache is getQuotaCache with a shape guard: a malformed or wrong-
// typed entry must not make the whole page throw, and one poisoned id must
// not be shown as quota.
function isQuotaEntry(value: unknown): value is QuotaEntry {
  if (!value || typeof value !== 'object') return false
  const entry = value as Record<string, unknown>
  return Array.isArray(entry.quotas)
}

function parseTimestamp(value: unknown): string | null {
  if (typeof value !== 'string' || value.trim() === '') return null
  const time = Date.parse(value)
  return Number.isFinite(time) ? value : null
}

/**
 * Resolve what the tracker should show for one connection that the server
 * refuses to read because it is turned off.
 *
 * It never invents a reading: without a cache entry (or one whose quota list
 * is malformed) the caller renders a truthful "no quota recorded" empty state
 * rather than an error, because an error from a disabled connection is not
 * quota at all.
 */
export function getOfflineQuotaSnapshot(
  connection: ProviderConnectionLike,
  cache: Record<string, QuotaEntry>,
): OfflineQuotaSnapshot {
  const entry = cache[connection.id]
  if (!isQuotaEntry(entry)) return { quotaEntry: null, capturedAt: null }
  // The cache is the last known reading: its capture time is kept as written,
  // and an unusable one stays null so the caller can say "unknown" rather
  // than guess.
  return {
    quotaEntry: entry,
    capturedAt: parseTimestamp(entry.cachedAt),
  }
}

export function getOfflineQuotaView(
  connection: ProviderConnectionLike,
  cache: Record<string, QuotaEntry>,
  now: number = Date.now(),
): OfflineQuotaView {
  const snapshot = getOfflineQuotaSnapshot(connection, cache)
  if (!snapshot.quotaEntry) {
    return {
      connection,
      quotaEntry: null,
      capturedAt: null,
      ageSeconds: null,
      isStale: false,
      isDisabled: !isActiveConnection(connection),
    }
  }
  // A capturedAt that parses but sits in the future is not "just checked":
  // it is a broken clock or a hand-edited cache, and the honest reading is
  // that the page cannot prove this entry is fresh.
  const capturedTime = snapshot.capturedAt === null ? null : Date.parse(snapshot.capturedAt)
  const rawAgeSeconds =
    capturedTime === null ? null : Math.floor((now - capturedTime) / 1000)
  return {
    connection,
    quotaEntry: snapshot.quotaEntry,
    capturedAt: snapshot.capturedAt,
    ageSeconds: rawAgeSeconds === null ? null : Math.max(0, rawAgeSeconds),
    // A reading with no usable timestamp cannot be proven fresh, so it is
    // stale. A future timestamp (broken clock / hand-edited cache) is also
    // stale: age 0 does not mean freshly checked. A usable past timestamp is
    // not itself stale; the UI applies its own staleness thresholds.
    isStale: rawAgeSeconds === null || rawAgeSeconds < 0,
    isDisabled: !isActiveConnection(connection),
  }
}

/**
 * The connections a quota fetch may read: the visible ones that are turned on.
 *
 * Turning a connection off must stop every read that mentions it — initial
 * load, the auto-refresh interval, a manual refresh, and the off half of a
 * toggle. The caller passes the full visible list and this does the filter,
 * so a future fetch path cannot quietly re-add the off rows.
 */
/**
 * The exact active flag, tolerating the boolean shape the API client exposes
 * alongside the server's 0/1. Anything that is not literally on is off: the
 * server's rule is "isActive == 1", and a provider that answers `false` must
 * not be fetched either.
 */
export function isActiveConnection(connection: ProviderConnectionLike): boolean {
  return connection.isActive === 1 || connection.isActive === true
}

export function getActiveFetchTargets(
  connections: ProviderConnectionLike[],
): ProviderConnectionLike[] {
  return connections.filter((connection) => isActiveConnection(connection))
}

export function isQuotaReadAllowed(connection: ProviderConnectionLike): boolean {
  return isActiveConnection(connection)
}

/** Format the "last checked" age for the off-row status line. */
export function formatQuotaCheckedAgo(
  capturedAt: string | null,
  now: number = Date.now(),
): string | null {
  if (capturedAt === null) return null
  const capturedTime = Date.parse(capturedAt)
  if (!Number.isFinite(capturedTime)) return null
  const ageSeconds = Math.max(0, Math.floor((now - capturedTime) / 1000))

  if (ageSeconds < 60) return 'just now'
  const minutes = Math.floor(ageSeconds / 60)
  if (minutes < 60) return `${minutes}m ago`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}h ago`
  const days = Math.floor(hours / 24)
  return `${days}d ago`
}

/**
 * Render a turn-off's status. "Off" is the operator's own state, not a
 * failure: the reading is the last one captured, and the reset time belongs
 * to that reading, so it must be labelled as stale rather than presented as
 * current.
 */
export function describeOffQuota(
  view: OfflineQuotaView,
  now: number = Date.now(),
): { status: string; detail: string; staleReset: boolean } {
  if (!view.quotaEntry) {
    return {
      status: 'Off · no quota recorded',
      detail:
        'This account is turned off, so its quota was not read and no previous reading is cached. Turn it on to fetch its quota.',
      staleReset: false,
    }
  }
  const checked = formatQuotaCheckedAgo(view.capturedAt, now)
  if (!checked) {
    return {
      status: 'Off · last checked at an unknown time',
      detail:
        'This account is turned off. The cached quota has no usable capture time, so it cannot be said how old it is.',
      staleReset: true,
    }
  }
  return {
    status: `Off · last checked ${checked}`,
    detail:
      view.ageSeconds === null || view.ageSeconds > 5 * 60
        ? `This account is turned off. The quota shown is the last one read ${checked}; it is not being refreshed while the account is off.`
        : `This account is turned off. The quota shown was read ${checked}; it is not being refreshed while the account is off.`,
    // A reset time from an hour-old reading is not the reset the account is
    // about to see, so it is annotated as stale instead of left looking live.
    staleReset: view.ageSeconds === null || view.ageSeconds > 60 * 60,
  }
}
