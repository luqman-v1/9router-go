// Display labels for connections and usage responses: Kiro auth method and
// region, secondary account label, auto-ping eligibility, Codex reset credits.
import type { ProviderConnectionLike, QuotaEntry } from './types'

export const KIRO_METHOD_LABELS: Record<string, string> = {
  'builder-id': 'AWS Builder ID',
  idc: 'IAM Identity Center',
  google: 'Google',
  github: 'GitHub',
  imported: 'Imported Token',
  api_key: 'API Key',
}

// Antigravity names every account "Antigravity" in currentTier, so the label
// comes from paidTier. Free and Plus share baseline quotas: when the provider
// reports no paid tier the response cannot separate them, and the badge says
// so instead of picking one.
export const ANTIGRAVITY_AMBIGUOUS_PLAN_TIP =
  'Antigravity reports Free or Plus; this response does not distinguish them.'

// isAmbiguousPlan reads the server's own flag; the badge never re-derives the
// uncertainty from the display text.
export function isAmbiguousPlan(raw: unknown): boolean {
  return (raw as { planAmbiguous?: unknown } | undefined)?.planAmbiguous === true
}

// Auto-ping was oauth-only because claude and codex are. Command Code
// authenticates with a bearer key, so its row is eligible without oauth.
export function supportsAutoPing(conn: ProviderConnectionLike): boolean {
  if (conn.provider === 'commandcode-goat') return true
  return (conn.provider === 'claude' || conn.provider === 'codex') && conn.authType === 'oauth'
}

export function kiroMethodLabel(conn: ProviderConnectionLike): string {
  const m = (conn.providerSpecificData as Record<string, unknown> | undefined)?.authMethod as string | undefined
  if (m && KIRO_METHOD_LABELS[m]) return KIRO_METHOD_LABELS[m]
  return conn.authType === 'api_key' ? 'API Key' : 'OAuth'
}

export function kiroRegion(conn: ProviderConnectionLike): string {
  const r = (conn.providerSpecificData as Record<string, unknown> | undefined)?.region as string | undefined
  if (r) return r
  const arn = (conn.providerSpecificData as Record<string, unknown> | undefined)?.profileArn
  const seg = typeof arn === 'string' ? arn.split(':')[3] : ''
  return seg || ''
}

export function getConnectionSecondaryLabel(conn: ProviderConnectionLike): string | null {
  if (conn.name?.trim() && conn.email?.trim() && conn.name.trim() !== conn.email.trim()) {
    return conn.email.trim()
  }
  if (conn.name?.trim() && conn.displayName?.trim() && conn.name.trim() !== conn.displayName.trim()) {
    return conn.displayName.trim()
  }
  return null
}

export function getCodexResetCreditCount(quota?: QuotaEntry): number {
  const value = (quota?.raw as { resetCredits?: { availableCount?: unknown } } | undefined)?.resetCredits?.availableCount
  const count = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(count) ? Math.max(0, count) : 0
}
