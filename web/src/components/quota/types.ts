// Port of 9router Next.js ProviderLimits/utils.js for the native Go dashboard.
// Pure helpers + localStorage quota cache + quota visibility filtering.

// ─── Constants ───────────────────────────────────────────────────────────────
export const QUOTA_CACHE_KEY = 'quotaCacheData'
export const REFRESH_INTERVAL_MS = 60000
// Claude usage/quota endpoint rate-limits; poll it less often than others
export const CLAUDE_REFRESH_INTERVAL_MS = 600000
export const DEPLETED_QUOTA_THRESHOLD = 5
export const AUTO_REFRESH_STORAGE_KEY = 'quotaAutoRefresh'
// Which provider section the operator put first is a reading preference for
// this screen, so it stays beside the other per-browser quota keys rather than
// becoming a gateway setting every client shares.
export const PROVIDER_ORDER_STORAGE_KEY = 'quotaProviderOrder'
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
  quotaStatus?: 'available' | 'depleted' | 'unknown'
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
  burnFractionPerHour?: number
  burnResetAt?: string | null
  burnObservedAt?: string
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

// Barrel: the helpers live in their own modules, re-exported here so the view
// imports one path. Splitting a 1054-line module without this line would touch
// every call site.
export * from './connections'
export * from './format'
export * from './visibility'
export * from './parse'
export * from './labels'
