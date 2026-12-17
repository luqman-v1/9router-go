// Draft helpers for a provider node's capacity limits.
//
// The form holds text (the shared Input component binds strings, and a date input
// speaks `YYYY-MM-DD`) while the API stores numbers and RFC3339. Both modals and
// the read-only summary on the provider page use these conversions, so the add
// path, the edit path and the summary cannot disagree about what a draft means.
import type { ProviderNodeLimits, ProviderNodeLimitsPatch } from '../api/client'

/**
 * A limits form state: the count fields, plus the contract date as `YYYY-MM-DD`.
 *
 * The counts are `string | number` on purpose. Svelte binds `<input type="number">`
 * as a number, so a field the operator types into holds 700 while the same field
 * the seed filled holds '700'. Declaring only one shape would be a lie the compiler
 * cannot catch at the boundary and the runtime catches as `e.trim is not a function`
 * — which is exactly how this feature first failed: every save with a typed limit
 * threw, the request never left, and the dialog closed showing nothing.
 */
export interface NodeLimitsDraft {
  rpm: string | number
  tpm: string | number
  concurrency: string | number
  tokenQuota: string | number
  queueTimeoutMs: string | number
  upstreamTimeoutMs: string | number
  contractExpiresAt: string
  /** The spend budget as USD the operator types; stored as micros (#2689). */
  costLimitUsd: string | number
  costPeriod: string
  costAlertPct: string | number
  costHardCutoff: boolean
}

/** Every field empty: a node that has never been limited. */
export const EMPTY_NODE_LIMITS: NodeLimitsDraft = {
  rpm: '',
  tpm: '',
  concurrency: '',
  tokenQuota: '',
  queueTimeoutMs: '',
  upstreamTimeoutMs: '',
  contractExpiresAt: '',
  costLimitUsd: '',
  costPeriod: 'monthly',
  costAlertPct: '',
  costHardCutoff: false,
}

/** The stored policy as a draft, or the empty draft when nothing was read. */
export function nodeLimitsDraftOf(limits?: ProviderNodeLimits | null): NodeLimitsDraft {
  if (!limits) return { ...EMPTY_NODE_LIMITS }
  let expires = ''
  if (limits.contractExpiresAt) {
    const at = new Date(limits.contractExpiresAt)
    expires = Number.isNaN(at.getTime()) ? limits.contractExpiresAt.slice(0, 10) : at.toISOString().slice(0, 10)
  }
  const count = (value: number) => (value > 0 ? String(value) : '')
  return {
    rpm: count(limits.rpm),
    tpm: count(limits.tpm),
    concurrency: count(limits.concurrency),
    tokenQuota: count(limits.tokenQuota),
    queueTimeoutMs: count(limits.queueTimeoutMs),
    upstreamTimeoutMs: count(limits.upstreamTimeoutMs),
    contractExpiresAt: expires,
    costLimitUsd: microsToUsd(limits.costLimitMicros),
    costPeriod: limits.costPeriod || 'monthly',
    costAlertPct: count(limits.costAlertPct),
    costHardCutoff: limits.costHardCutoff,
  }
}

/**
 * The write payload for a draft.
 *
 * The chosen day is inclusive, so the stored timestamp is that day's end in UTC:
 * midnight is the start of the day the operator picked, which in a positive-offset
 * timezone is the previous evening — a paying node offline a day early.
 *
 * Anything that is not a positive integer becomes 0 (unlimited), which is the same
 * meaning the server gives an absent field and the same meaning the form's hint
 * promises.
 */
export function nodeLimitsPatchOf(draft: NodeLimitsDraft): ProviderNodeLimitsPatch {
  return {
    rpm: countOf(draft.rpm),
    tpm: countOf(draft.tpm),
    concurrency: countOf(draft.concurrency),
    tokenQuota: countOf(draft.tokenQuota),
    queueTimeoutMs: countOf(draft.queueTimeoutMs),
    upstreamTimeoutMs: countOf(draft.upstreamTimeoutMs),
    contractExpiresAt: draft.contractExpiresAt ? `${draft.contractExpiresAt}T23:59:59Z` : '',
    costLimitMicros: usdToMicros(draft.costLimitUsd),
    costPeriod: draft.costPeriod,
    costAlertPct: countOf(draft.costAlertPct),
    costHardCutoff: draft.costHardCutoff,
  }
}

/**
 * Whether a draft asks for anything at all. Three things must agree on this: the
 * limits section opening by itself, the add path following its create with a
 * second request, and the summary having something to say.
 */
export function hasAnyNodeLimit(draft: NodeLimitsDraft): boolean {
  return (
    countOf(draft.rpm) > 0 ||
    countOf(draft.tpm) > 0 ||
    countOf(draft.concurrency) > 0 ||
    countOf(draft.tokenQuota) > 0 ||
    countOf(draft.queueTimeoutMs) > 0 ||
    countOf(draft.upstreamTimeoutMs) > 0 ||
    draft.contractExpiresAt !== '' ||
    usdToMicros(draft.costLimitUsd) > 0 ||
    usdToMicros(draft.costLimitUsd) > 0 ||
    countOf(draft.costAlertPct) > 0
  )
}

/**
 * `hasAnyNodeLimit` for a finished patch. The dialogs hand their parent a plain
 * patch rather than the live draft, so "is anything set" travels with the values
 * instead of depending on which component still holds the object.
 */
export function hasAnyNodeLimitPatch(patch: ProviderNodeLimitsPatch): boolean {
  return (
    (patch.rpm ?? 0) > 0 ||
    (patch.tpm ?? 0) > 0 ||
    (patch.concurrency ?? 0) > 0 ||
    (patch.tokenQuota ?? 0) > 0 ||
    (patch.queueTimeoutMs ?? 0) > 0 ||
    (patch.upstreamTimeoutMs ?? 0) > 0 ||
    (patch.contractExpiresAt ?? '') !== ''
    (patch.contractExpiresAt ?? '') !== '' ||
    (patch.costLimitMicros ?? 0) > 0 ||
    (patch.costAlertPct ?? 0) > 0
  )
}

/** `60 rpm · 4 conc · 5M tok · $5 /day · alert 80% · ends 31 Jan 2027`, or `Unlimited`. */
export function nodeLimitsSummary(draft: NodeLimitsDraft): string {
  if (!hasAnyNodeLimit(draft)) return 'Unlimited'
  const parts: string[] = []
  const rpm = countOf(draft.rpm)
  const tpm = countOf(draft.tpm)
  const concurrency = countOf(draft.concurrency)
  const queueTimeoutMs = countOf(draft.queueTimeoutMs)
  const upstreamTimeoutMs = countOf(draft.upstreamTimeoutMs)
  const tokenQuota = countOf(draft.tokenQuota)
  const costLimitMicros = usdToMicros(draft.costLimitUsd)
  const costAlertPct = countOf(draft.costAlertPct)
  if (rpm > 0) parts.push(`${rpm} rpm`)
  if (tpm > 0) parts.push(`${compactCount(tpm)} tpm`)
  if (concurrency > 0) parts.push(`${concurrency} conc`)
  if (queueTimeoutMs > 0) parts.push(`${queueTimeoutMs} ms queue`)
  if (upstreamTimeoutMs > 0) parts.push(`${upstreamTimeoutMs} ms upstream`)
  if (tokenQuota > 0) parts.push(`${compactCount(tokenQuota)} tok`)
  if (costLimitMicros > 0) parts.push(`$${compactCount(costLimitMicros / 1_000_000)} ${periodWord(draft.costPeriod)}`)
  if (costAlertPct > 0) parts.push(`alert ${costAlertPct}%`)
  if (draft.contractExpiresAt) parts.push(`ends ${shortDate(draft.contractExpiresAt)}`)
  return parts.join(' · ')
}

/** `/day`, `/wk`, `/mo` or `total` — how the budget window reads in a summary. */
function periodWord(period: string): string {
  switch (period) {
    case 'daily':
      return '/day'
    case 'weekly':
      return '/wk'
    case 'total':
      return 'total'
    default:
      return '/mo'
  }
}

/** `620k / 5M tok · 3/60 this minute · 1/4 in flight`. */
export function nodeLimitsUsageSummary(limits: ProviderNodeLimits): string {
  const tokens =
    limits.tokenQuota > 0
      ? `${compactCount(limits.usedTokens)} / ${compactCount(limits.tokenQuota)} tok`
      : `${compactCount(limits.usedTokens)} tok`
  const minute = limits.rpm > 0 ? `${limits.rpmUsedWindow}/${limits.rpm} this minute` : `${limits.rpmUsedWindow} this minute`
  const flight =
    limits.concurrency > 0
      ? `${limits.activeConcurrency}/${limits.concurrency} in flight`
      : `${limits.activeConcurrency} in flight`
  let out = `${tokens} · ${minute} · ${flight}`
  if (limits.costLimitMicros > 0) {
    out += ` · $${compactCount(limits.budgetSpendMicros / 1_000_000)} / $${compactCount(limits.costLimitMicros / 1_000_000)} spent`
    if (limits.budgetStatus) out += ` (${limits.budgetStatus})`
  }
  return out
}
// A count field as a number: anything that is not a whole positive number means
// unlimited. Number() rather than parseInt(), because parseInt('1.5.2') reads 1 —
// a typo would quietly throttle the node to one request a minute instead of
// leaving it unlimited.
//
// Both shapes are accepted because both reach here: a number from an
// `<input type="number">` binding and a string from the seed or a cleared field.
function countOf(field: string | number): number {
  const value = typeof field === 'number' ? field : Number(field.trim())
  return Number.isInteger(value) && value > 0 ? value : 0
}

// The spend budget in reverse: USD the operator types, USD micros the API
// stores, rounded so `$0.0000005` cannot truncate to a free budget. Anything
// that is not a positive number clears the budget (0 = unlimited), the same
// meaning the counts above give an unusable field.
function usdToMicros(field: string | number): number {
  const value = typeof field === 'number' ? field : Number(field.trim())
  return Number.isFinite(value) && value > 0 ? Math.round(value * 1_000_000) : 0
}

// The stored ceiling back as the shortest decimal the input shows. String()
// round-trips: parsing `$5` back yields the same 5_000_000 micros the operator
// saved, so re-saving an untouched policy does not move the ceiling.
function microsToUsd(micros: number): string {
  return micros > 0 ? String(micros / 1_000_000) : ''
}

function compactCount(value: number): string {
  if (value >= 1_000_000) return `${Math.round(value / 100_000) / 10}M`.replace('.0M', 'M')
  if (value >= 1_000) return `${Math.round(value / 100) / 10}k`.replace('.0k', 'k')
  return String(value)
}

/** `31 Jan 2027` from `2027-01-31`. */
function shortDate(date: string): string {
  const at = new Date(`${date}T00:00:00Z`)
  if (Number.isNaN(at.getTime())) return date
  return at.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' })
}
