// Port of 9router Next.js ProviderLimits/utils.js for the native Go dashboard.
// Pure helpers + localStorage quota cache + quota visibility filtering.
import { getModelsByProviderId } from '../../lib/models'

// ─── Constants ───────────────────────────────────────────────────────────────
export const QUOTA_CACHE_KEY = 'quotaCacheData'
export const REFRESH_INTERVAL_MS = 60000
// Claude usage/quota endpoint rate-limits; poll it less often than others
export const CLAUDE_REFRESH_INTERVAL_MS = 600000
export const DEPLETED_QUOTA_THRESHOLD = 5
export const AUTO_REFRESH_STORAGE_KEY = 'quotaAutoRefresh'
export const ACCOUNT_PAGE_SIZE_OPTIONS = [10, 20, 50, 100]
export const ACCOUNT_PAGE_SIZE_MAX = 500

export const ACCOUNT_FILTER_OPTIONS = [
  { value: 'all', label: 'All accounts' },
  { value: 'active', label: 'Active' },
  { value: 'inactive', label: 'Turned off' },
]

export const QUOTA_SORT_OPTIONS = [
  { value: 'default', label: 'Default quota order' },
  { value: 'remaining-asc', label: '% quota: low to high' },
  { value: 'remaining-desc', label: '% quota: high to low' },
]

// ─── Types ───────────────────────────────────────────────────────────────────
export interface NormalizedQuota {
  name: string
  modelKey?: string
  quotaType?: string
  used: number
  total: number
  remaining?: number
  remainingPercentage?: number
  percentage?: number
  colorPercentage?: number
  percentageIsUsed?: boolean
  emptyMessage?: string | null
  resetAt?: string | null
  unlimited?: boolean
  recurring?: boolean
  isCreditBalance?: boolean
  currency?: string
  unit?: string
  message?: string
  [key: string]: unknown
}

export interface QuotaEntry {
  quotas: NormalizedQuota[]
  plan?: string | null
  message?: string | null
  raw?: unknown
  cachedAt?: string
}

export interface Pagination {
  page: number
  pageSize: number
  total: number
  totalPages: number
}

export interface Totals {
  eligibleConnections: number
  providerFilteredConnections: number
}

export interface ProviderConnectionLike {
  id: string
  provider: string
  authType?: string
  name?: string | null
  email?: string | null
  displayName?: string | null
  isActive?: number | boolean
  testStatus?: string | null
  providerSpecificData?: { authMethod?: string; region?: string; profileArn?: string; [key: string]: unknown }
}

// ─── Pure helpers ────────────────────────────────────────────────────────────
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

// Upstream emits Codex quota rows in this order. Unknown keys sort last but
// keep a stable relative position, so a new window never displaces the known
// ones.
const CODEX_QUOTA_ORDER = [
  'session',
  'weekly',
  'review_session',
  'review_weekly',
  'spark_session',
  'spark_weekly',
]

function codexQuotaOrder(quotaType: string): number {
  const idx = CODEX_QUOTA_ORDER.indexOf(quotaType)
  return idx === -1 ? CODEX_QUOTA_ORDER.length : idx
}

export function getConnectionQuotaRemaining(
  connection: ProviderConnectionLike,
  quotaData: Record<string, QuotaEntry | undefined>,
): number {
  const quota = quotaData[connection.id]?.quotas?.[0]
  if (!quota) return Number.POSITIVE_INFINITY
  if (typeof quota.remaining === 'number') return quota.remaining
  return Number.POSITIVE_INFINITY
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
export function formatResetTime(date?: string | Date | null): string {
  if (!date) return '-'
  try {
    const resetDate = typeof date === 'string' ? new Date(date) : date
    const now = new Date()
    const diffMs = resetDate.getTime() - now.getTime()
    if (diffMs <= 0) return '-'

    const totalMinutes = Math.ceil(diffMs / (1000 * 60))
    if (totalMinutes < 60) return `${totalMinutes}m`

    const totalHours = Math.floor(totalMinutes / 60)
    const remainingMinutes = totalMinutes % 60
    if (totalHours < 24) return `${totalHours}h ${remainingMinutes}m`

    const days = Math.floor(totalHours / 24)
    const remainingHours = totalHours % 24
    return `${days}d ${remainingHours}h ${remainingMinutes}m`
  } catch {
    return '-'
  }
}

// Today, 12:00 PM style absolute display for a reset timestamp
export function formatResetTimeDisplay(resetTime?: string | Date | null): string | null {
  if (!resetTime) return null
  try {
    const date = new Date(resetTime)
    const now = new Date()
    const today = new Date(now.getFullYear(), now.getMonth(), now.getDate())
    const tomorrow = new Date(today)
    tomorrow.setDate(tomorrow.getDate() + 1)

    let dayStr: string
    if (date >= today && date < tomorrow) {
      dayStr = 'Today'
    } else if (date >= tomorrow && date < new Date(tomorrow.getTime() + 24 * 60 * 60 * 1000)) {
      dayStr = 'Tomorrow'
    } else {
      dayStr = date.toLocaleDateString('en-US', { month: 'short', day: 'numeric' })
    }

    const timeStr = date.toLocaleTimeString('en-US', {
      hour: 'numeric',
      minute: '2-digit',
      hour12: true,
    })
    return `${dayStr}, ${timeStr}`
  } catch {
    return null
  }
}

export function getStatusColor(percentage: number): 'green' | 'yellow' | 'red' {
  if (percentage > 70) return 'green'
  if (percentage >= 30) return 'yellow'
  return 'red'
}

export function getStatusEmoji(percentage: number): string {
  if (percentage > 70) return '🟢'
  if (percentage >= 30) return '🟡'
  return '🔴'
}

export function calculatePercentage(used?: number, total?: number): number {
  if (!total || total === 0) return 0
  if (!used || used < 0) return 100
  if (used >= total) return 0
  return Math.round(((total - used) / total) * 100)
}

/**
 * Remaining share of a quota row, or null when the row does not say.
 *
 * A quota that reports none of `remaining`, `remainingPercentage` or a finite
 * `used`/`total` pair is *unknown*, not exhausted. Folding it into `0` painted
 * it red — the same picture as a drained account — so the caller gets null and
 * renders "—" instead of inventing a number.
 */
export function getRemainingPercentage(quota: Partial<NormalizedQuota>): number | null {
  if (Number.isFinite(quota?.percentage)) {
    // Providers may report the used share; the UI renders the remaining one.
    const value = quota.percentageIsUsed === true ? 100 - (quota.percentage as number) : (quota.percentage as number)
    return Math.max(0, Math.round(value))
  }
  if (Number.isFinite(quota?.remaining)) return Math.max(0, Math.round(quota.remaining as number))
  if (Number.isFinite(quota?.remainingPercentage)) {
    return Math.round(quota.remainingPercentage as number)
  }
  if (Number.isFinite(quota?.used) && Number.isFinite(quota?.total)) {
    return calculatePercentage(quota.used, quota.total)
  }
  return null
}

// ─── Quota visibility (hide/show rows, persisted via /api/settings) ─────────
export function getQuotaVisibilityKey(quota: Partial<NormalizedQuota> | null | undefined): string {
  if (!quota || typeof quota !== 'object') return ''
  return String(quota.modelKey || quota.name || '').trim()
}

export interface QuotaVisibility {
  [provider: string]: { hidden?: string[] } | undefined
}

function trimHiddenQuotaKeys(hidden: string[], quotas: NormalizedQuota[]): string[] {
  const validKeys = new Set(quotas.map(getQuotaVisibilityKey).filter(Boolean))
  return [...new Set(hidden.map((k) => String(k).trim()).filter((k) => validKeys.has(k)))]
}

function getProviderHiddenQuotaSet(
  provider: string,
  quotaVisibility: QuotaVisibility,
  quotas: NormalizedQuota[],
): Set<string> {
  const hidden = quotaVisibility?.[provider]?.hidden
  if (!Array.isArray(hidden) || hidden.length === 0) return new Set()
  const trimmed = quotas.length > 0 ? trimHiddenQuotaKeys(hidden, quotas) : hidden
  return new Set(trimmed.map(String))
}

export function filterQuotasByVisibility(
  provider: string,
  quotas: NormalizedQuota[],
  quotaVisibility: QuotaVisibility,
): NormalizedQuota[] {
  if (!Array.isArray(quotas) || quotas.length === 0) return []
  const hidden = getProviderHiddenQuotaSet(provider, quotaVisibility, quotas)
  if (hidden.size === 0) return quotas
  return quotas.filter((quota) => !hidden.has(getQuotaVisibilityKey(quota)))
}

export function getHiddenQuotaRows(
  provider: string,
  quotas: NormalizedQuota[],
  quotaVisibility: QuotaVisibility,
): NormalizedQuota[] {
  if (!Array.isArray(quotas) || quotas.length === 0) return []
  const hidden = getProviderHiddenQuotaSet(provider, quotaVisibility, quotas)
  if (hidden.size === 0) return []
  return quotas.filter((quota) => hidden.has(getQuotaVisibilityKey(quota)))
}

// ─── Provider-specific quota parsing (parity with upstream Next.js utils.js) ───
export function parseQuotaData(provider: string, data: unknown): NormalizedQuota[] {
  if (!data || typeof data !== 'object') return []
  const d = data as { quotas?: Record<string, Record<string, unknown>>; message?: string }
  const normalizedQuotas: NormalizedQuota[] = []

  try {
    const prov = (provider || '').toLowerCase()
    switch (prov) {
      case 'github':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      // agy-acp reads the same Google quota RPCs as antigravity (usage.go),
      // so its rows get the same family grouping.
      case 'agy-acp':
      case 'antigravity':
        if (d.quotas) {
          const entries = Object.entries(d.quotas)
          const weeklyKeys = new Set(['gemini_weekly', 'claude_gpt_weekly', 'gemini_argon_weekly', 'argon_weekly'])
          const sessionKeys = new Set(['gemini_session', 'claude_gpt_session', 'gemini_argon_session', 'argon_session'])
          const summaryKeys = new Set([...weeklyKeys, ...sessionKeys])
          const geminiModels = entries.filter(([k]) => k.startsWith('gemini-') && !k.includes('image') && !k.includes('argon'))
          const argonModels = entries.filter(([k]) => k.includes('argon'))
          const claudeModels = entries.filter(([k]) => k.startsWith('claude-'))
          const imageModels = entries.filter(([k]) => k.includes('image'))
          const summaryModels = entries.filter(([k]) => summaryKeys.has(k))
          const otherModels = entries.filter(
            ([k]) =>
              !k.startsWith('gemini-') &&
              !k.startsWith('claude-') &&
              !k.includes('image') &&
              !k.includes('argon') &&
              !summaryKeys.has(k),
          )

          const hasGeminiWeekly = Boolean(d.quotas.gemini_weekly)
          const hasGeminiSession = Boolean(d.quotas.gemini_session)
          const hasArgonWeekly = Boolean(d.quotas.gemini_argon_weekly || d.quotas.argon_weekly)
          const hasArgonSession = Boolean(d.quotas.gemini_argon_session || d.quotas.argon_session)
          const hasClaudeWeekly = Boolean(d.quotas.claude_gpt_weekly)
          const hasClaudeSession = Boolean(d.quotas.claude_gpt_session)

          // 1. Gemini Family
          if (hasGeminiSession) {
            summaryModels
              .filter(([k]) => k === 'gemini_session')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          } else if (geminiModels.length > 0) {
            const rep = geminiModels.reduce((min, cur) =>
              (cur[1].remainingPercentage as number ?? 100) < (min[1].remainingPercentage as number ?? 100) ? cur : min,
            )[1]
            const weeklyResetAt = d.quotas.gemini_weekly?.resetAt
            const isDuplicateOfWeekly =
              hasGeminiWeekly && rep.resetAt === weeklyResetAt && (rep.remainingPercentage ?? 0) === 0
            if (!isDuplicateOfWeekly) {
              normalizedQuotas.push({
                name: 'Gemini (Flash / Pro)',
                modelKey: 'gemini',
                used: Number(rep.used) || 0,
                total: Number(rep.total) || 0,
                resetAt: (rep.resetAt as string) || null,
                remainingPercentage: rep.remainingPercentage !== undefined ? Number(rep.remainingPercentage) : undefined,
              })
            }
          }

          // Gemini weekly row
          if (hasGeminiWeekly) {
            summaryModels
              .filter(([k]) => k === 'gemini_weekly')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          }

          // 2. Gemini 4 Argon Family
          if (hasArgonSession) {
            summaryModels
              .filter(([k]) => k === 'gemini_argon_session' || (k === 'argon_session' && !d.quotas?.gemini_argon_session))
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          } else if (!hasArgonWeekly && argonModels.length > 0) {
            const rep = argonModels.reduce((min, cur) =>
              (cur[1].remainingPercentage as number ?? 100) < (min[1].remainingPercentage as number ?? 100) ? cur : min,
            )[1]
            const geminiSession = d.quotas.gemini_session as Record<string, any> | undefined
            const geminiWeekly = d.quotas.gemini_weekly as Record<string, any> | undefined
            const geminiSessionResetAt = geminiSession?.resetAt
            const geminiWeeklyResetAt = geminiWeekly?.resetAt
            const sharesMainGeminiPool =
              (hasGeminiSession && rep.resetAt === geminiSessionResetAt && rep.remainingPercentage === geminiSession?.remainingPercentage) ||
              (hasGeminiWeekly && rep.resetAt === geminiWeeklyResetAt && rep.remainingPercentage === geminiWeekly?.remainingPercentage)

            if (!sharesMainGeminiPool) {
              normalizedQuotas.push({
                name: 'Gemini 4 Argon',
                modelKey: 'gemini-4-argon',
                used: Number(rep.used) || 0,
                total: Number(rep.total) || 0,
                resetAt: (rep.resetAt as string) || null,
                remainingPercentage: rep.remainingPercentage !== undefined ? Number(rep.remainingPercentage) : undefined,
              })
            }
          }

          // Show Argon weekly row if present
          if (hasArgonWeekly) {
            summaryModels
              .filter(([k]) => k === 'gemini_argon_weekly' || (k === 'argon_weekly' && !d.quotas?.gemini_argon_weekly))
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          }

          // 3. Claude & GPT Family
          if (hasClaudeSession) {
            summaryModels
              .filter(([k]) => k === 'claude_gpt_session')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          } else if (claudeModels.length > 0) {
            const rep = claudeModels.reduce((min, cur) =>
              (cur[1].remainingPercentage as number ?? 100) < (min[1].remainingPercentage as number ?? 100) ? cur : min,
            )[1]
            const weeklyResetAt = d.quotas.claude_gpt_weekly?.resetAt
            const isDuplicateOfWeekly =
              hasClaudeWeekly && rep.resetAt === weeklyResetAt && (rep.remainingPercentage ?? 0) === 0
            if (!isDuplicateOfWeekly) {
              normalizedQuotas.push({
                name: 'Claude (Sonnet / Opus)',
                modelKey: 'claude',
                used: Number(rep.used) || 0,
                total: Number(rep.total) || 0,
                resetAt: (rep.resetAt as string) || null,
                remainingPercentage: rep.remainingPercentage !== undefined ? Number(rep.remainingPercentage) : undefined,
              })
            }
          }

          // Claude weekly row
          if (hasClaudeWeekly) {
            summaryModels
              .filter(([k]) => k === 'claude_gpt_weekly')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          }

          // 3. Standalone Image Generation Models
          imageModels.forEach(([modelKey, quota]) => {
            normalizedQuotas.push({
              name: (quota.displayName as string) || modelKey,
              modelKey,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })

          // 4. Other models (only if no summary exists for that pool)
          if (!hasClaudeWeekly && !hasClaudeSession) {
            otherModels.forEach(([modelKey, quota]) => {
              normalizedQuotas.push({
                name: (quota.displayName as string) || modelKey,
                modelKey,
                used: Number(quota.used) || 0,
                total: Number(quota.total) || 0,
                resetAt: (quota.resetAt as string) || null,
                remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              })
            })
          }
        }
        break

      case 'codex':
        if (d.quotas) {
          // The Go backend serializes quotas from a map, whose key order is
          // not stable, so sort into the fixed upstream order rather than
          // letting the rows reshuffle on every refresh.
          Object.entries(d.quotas)
            .sort(
              (a, b) => codexQuotaOrder(a[0]) - codexQuotaOrder(b[0]),
            )
            .forEach(([quotaType, quota]) => {
              let displayName = quotaType
              if (quotaType === 'spark_session') displayName = 'Spark (5h)'
              else if (quotaType === 'spark_weekly') displayName = 'Spark (Weekly)'
              else if (quotaType === 'session') displayName = '5h'
              else if (quotaType === 'weekly') displayName = 'Weekly'
              else if (quotaType === 'review_session') displayName = 'Review (5h)'
              else if (quotaType === 'review_weekly') displayName = 'Review (Weekly)'

              normalizedQuotas.push({
                name: displayName,
                quotaType,
                used: Number(quota.used) || 0,
                total: Number(quota.total) || 0,
                remaining: quota.remaining !== undefined ? Number(quota.remaining) : undefined,
                resetAt: (quota.resetAt as string) || null,
              })
            })
        }
        break

      case 'kiro':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([quotaType, quota]) => {
            normalizedQuotas.push({
              name: quotaType,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'qoder':
      case 'qoder-cn':
      case 'qoder-team':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([quotaType, quota]) => {
            if (quotaType === 'organization' && (!quota || (Number(quota.total) || 0) === 0)) {
              return
            }
            normalizedQuotas.push({
              name:
                quotaType === 'user'
                  ? 'Personal'
                  : quotaType === 'organization'
                    ? 'Organization'
                    : quotaType === 'addOn'
                      ? 'Add-On Promo'
                      : quotaType,
              detailUrl: quota.detailUrl as string | undefined,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'claude':
        if (d.message) {
          normalizedQuotas.push({
            name: 'error',
            used: 0,
            total: 0,
            resetAt: null,
            message: d.message,
          })
        } else if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            const used = Number(quota.used) || 0
            const total = Number(quota.total) || 0
            normalizedQuotas.push({
              name,
              used,
              total,
              remaining: quota.remaining !== undefined ? Number(quota.remaining) : Math.max(0, (total || 100) - used),
              remainingPercentage:
                quota.remainingPercentage !== undefined
                  ? Number(quota.remainingPercentage)
                  : calculatePercentage(used, total),
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'vercel-ai-gateway':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })
        }
        break

      case 'codebuddy-cn':
      case 'codebuddy-intl':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              recurring: quota.recurring !== false,
            })
          })
        }
        break

      case 'grok-cli':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })
        }
        break

      case 'kimi':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })
        }
        break

      case 'deepseek':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              isCreditBalance: quota.isCreditBalance !== undefined ? Boolean(quota.isCreditBalance) : true,
              currency:
                (quota.currency as string) ||
                (name.includes('(') ? name.slice(name.indexOf('(') + 1, name.indexOf(')')) : 'USD'),
            })
          })
        }
        break

      case 'groq':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'ollama':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              isCreditBalance: Boolean(quota.isCreditBalance),
              currency: quota.currency as string | undefined,
              unit: quota.unit as string | undefined,
              unlimited: Boolean(quota.unlimited),
            })
          })
        }
        break

      case 'zed':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              unlimited: Boolean(quota.unlimited),
            })
          })
        }
        break

      case 'minimax-code':
      case 'minimax-code-global':
        // The service already answers in dashboard shape: a credits balance
        // (isCreditBalance → an amount, not a percentage) plus M Plan rate
        // windows as 0-100 percent rows. Every field is passed through rather
        // than rebuilt, so a window the backend labelled is not relabelled
        // here — and a per-window failure message survives next to the
        // credits row it sits beside.
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            const row: NormalizedQuota = {
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            }
            if (quota.remaining !== undefined) row.remaining = Number(quota.remaining)
            if (quota.remainingPercentage !== undefined) {
              row.remainingPercentage = Number(quota.remainingPercentage)
            }
            if (quota.isCreditBalance !== undefined) row.isCreditBalance = Boolean(quota.isCreditBalance)
            if (quota.currency !== undefined) row.currency = String(quota.currency)
            if (quota.message !== undefined) row.message = String(quota.message)
            normalizedQuotas.push(row)
          })
        }
        break

      case 'gemini-web':
        // The site publishes two windows: a rolling five-hour one and a
        // weekly pool. The order is fixed here because the gateway's map has
        // no order of its own, and a table whose rows move between refreshes
        // reads as a bug.
        if (d.quotas) {
          const GEMINI_WEB_QUOTA_ORDER = ['5h', 'weekly']
          const entries = Object.entries(d.quotas).sort(([a], [b]) => {
            const ia = GEMINI_WEB_QUOTA_ORDER.indexOf(a)
            const ib = GEMINI_WEB_QUOTA_ORDER.indexOf(b)
            return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib)
          })
          entries.forEach(([name, quota]) => {
            const row: NormalizedQuota = {
              name: (quota.displayName as string) || name,
              modelKey: name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            }
            if (quota.remaining !== undefined) row.remaining = Number(quota.remaining)
            if (quota.remainingPercentage !== undefined) {
              row.remainingPercentage = Number(quota.remainingPercentage)
            }
            if (quota.unlimited !== undefined) row.unlimited = Boolean(quota.unlimited)
            normalizedQuotas.push(row)
          })
        }
        break

      default:
        if (d.message && !d.quotas) {
          normalizedQuotas.push({
            name: 'error',
            used: 0,
            total: 0,
            resetAt: null,
            message: d.message,
          })
        } else if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            const used = Number(quota.used) || 0
            const total = Number(quota.total) || 0
            const row: NormalizedQuota = {
              name: (quota.name as string) || name,
              used,
              total,
              resetAt: (quota.resetAt as string) || null,
            }
            if (quota.remaining !== undefined) row.remaining = Number(quota.remaining)
            if (quota.remainingPercentage !== undefined) {
              row.remainingPercentage = Number(quota.remainingPercentage)
            }
            if (quota.percentage !== undefined) row.percentage = Number(quota.percentage)
            if (quota.colorPercentage !== undefined) row.colorPercentage = Number(quota.colorPercentage)
            if (quota.percentageIsUsed !== undefined) row.percentageIsUsed = quota.percentageIsUsed === true
            if (quota.emptyMessage !== undefined) row.emptyMessage = (quota.emptyMessage as string) || null
            if (quota.unlimited !== undefined) row.unlimited = Boolean(quota.unlimited)
            if (quota.recurring !== undefined) row.recurring = quota.recurring !== false
            if (quota.isCreditBalance !== undefined) row.isCreditBalance = Boolean(quota.isCreditBalance)
            if (quota.currency !== undefined) row.currency = String(quota.currency)
            if (quota.displayName !== undefined) row.displayName = String(quota.displayName)
            if (quota.quotaType !== undefined) row.quotaType = String(quota.quotaType)
            normalizedQuotas.push(row)
          })
        }
    }
  } catch (error) {
    console.error(`Error parsing quota data for ${provider}:`, error)
    return []
  }

  if (provider?.toLowerCase() === 'claude') {
    const CLAUDE_QUOTA_ORDER: Record<string, number> = {
      'session (5h)': 0,
      'weekly (7d)': 1,
      'weekly fable (7d)': 2,
      'weekly opus (7d)': 3,
      'weekly sonnet (7d)': 4,
    }
    normalizedQuotas.sort(
      (a, b) => (CLAUDE_QUOTA_ORDER[a.name] ?? 99) - (CLAUDE_QUOTA_ORDER[b.name] ?? 99),
    )
    return normalizedQuotas
  }

  const pLower = provider?.toLowerCase()
  if (pLower === 'commandcode' || pLower === 'commandcode-goat' || pLower === 'cmc' || pLower === 'cmc-goat') {
    const COMMANDCODE_QUOTA_ORDER: Record<string, number> = {
      '5-hour limit': 0,
      'Weekly limit': 1,
      'Monthly': 2,
    }
    normalizedQuotas.sort(
      (a, b) => (COMMANDCODE_QUOTA_ORDER[a.name] ?? 99) - (COMMANDCODE_QUOTA_ORDER[b.name] ?? 99),
    )
    return normalizedQuotas
  }

  // Sort quotas according to PROVIDER_MODELS order
  const modelOrder = getModelsByProviderId(provider)
  if (modelOrder.length > 0) {
    const orderMap = new Map(modelOrder.map((m, i) => [m.id, i]))
    normalizedQuotas.sort((a, b) => {
      let keyA = a.modelKey || a.name
      let keyB = b.modelKey || b.name
      if (keyA === 'gemini' || keyA === 'gemini_session') keyA = 'gemini-3.8-flash-high'
      if (keyA === 'claude' || keyA === 'claude_gpt_session') keyA = 'claude-sonnet-4-6'
      if (keyB === 'gemini' || keyB === 'gemini_session') keyB = 'gemini-3.8-flash-high'
      if (keyB === 'claude' || keyB === 'claude_gpt_session') keyB = 'claude-sonnet-4-6'
      const orderA = orderMap.get(keyA) ?? 999
      const orderB = orderMap.get(keyB) ?? 999
      return orderA - orderB
    })
  }

  return normalizedQuotas
}
