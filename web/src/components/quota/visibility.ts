// Quota visibility filtering: which rows a view hides and why.
import type { NormalizedQuota } from './types'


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
