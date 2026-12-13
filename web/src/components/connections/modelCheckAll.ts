export type ModelTestStatus = 'ok' | 'error' | 'blocked' | 'testing'

export interface ModelTestVerdict {
  status: 'ok' | 'error' | 'blocked'
  error: string | null
}

export function parseModelTestVerdict(res: {
  ok: boolean
  status?: number
  error?: string
  blocked?: boolean
  resetAt?: string
}): ModelTestVerdict {
  if (res.ok) {
    return { status: 'ok', error: null }
  }
  const err = res.error || 'Model test failed'

  // The backend owns this verdict. It knows whether the account was parked
  // (temporary, resolves on its own) or whether the model was actually asked
  // and refused — a distinction no amount of string matching in the SPA can
  // make reliably, since the gateway's own wording differs from a provider's
  // and a model-scoped quota refusal never clears by waiting.
  if (res.blocked) {
    const reset = formatResetAt(res.resetAt)
    return { status: 'blocked', error: reset ? `Blocked (cooldown until ${reset})` : err }
  }

  return { status: 'error', error: err }
}

// The gateway speaks RFC3339; operators read local time. Every other reset in
// this view (quota rows at :860) is rendered the same way, and a raw
// "2026-10-09T03:00:00Z" on a dashboard row is not something a human can act on.
function formatResetAt(resetAt?: string): string {
  if (!resetAt) return ''
  const parsed = new Date(resetAt)
  return Number.isNaN(parsed.getTime()) ? resetAt : parsed.toLocaleString()
}

export interface CheckAllSummary {
  passed: number
  failed: number
  blocked: number
  total: number
  severity: 'ok' | 'error' | 'blocked' | null
  message: string | null
}

export function formatCheckAllSummary(statuses: Record<string, ModelTestStatus>): CheckAllSummary {
  const vals = Object.values(statuses).filter((s) => s !== 'testing')
  const passed = vals.filter((s) => s === 'ok').length
  const failed = vals.filter((s) => s === 'error').length
  const blocked = vals.filter((s) => s === 'blocked').length
  const total = vals.length

  if (total === 0 || (failed === 0 && blocked === 0)) {
    return { passed, failed, blocked, total, severity: total > 0 ? 'ok' : null, message: null }
  }

  let severity: 'error' | 'blocked' = 'error'
  let msg = ''

  if (failed === 0 && blocked > 0) {
    severity = 'blocked'
    msg = `${passed} passed · ${blocked} blocked — see per-row status.`
  } else if (failed > 0 && blocked === 0) {
    severity = 'error'
    msg = `${passed} passed · ${failed} failed — see per-row status.`
  } else {
    severity = 'error'
    msg = `${passed} passed · ${failed} failed · ${blocked} blocked — see per-row status.`
  }

  return { passed, failed, blocked, total, severity, message: msg }
}

export function getBlockedModelIds(statuses: Record<string, ModelTestStatus>): string[] {
  return Object.entries(statuses)
    .filter(([, s]) => s === 'blocked')
    .map(([id]) => id)
}

// --- Latest real-request outcome -------------------------------------------
//
// A probe is one short chat (`hi`, max_tokens=1024). A verified live case
// passed that probe and then had a long `/v1/chat/completions` request
// refused with 429 free_tier_quota_exhausted — the probe verdict was
// correct, then stale. Real outcomes are already on disk: every served or
// failed chat request writes a requestDetails row, and
// `/api/usage/request-details` returns them newest-first with the canonical
// provider (`resolveModel` output, e.g. `opencode`, never the `oc` alias)
// and model. Overlaying that row on the probe verdict needs no new
// telemetry and cannot paint one provider's failure on another's row.

/** One `/api/usage/request-details` list row (list shape only). */
export interface RequestDetailListRow {
  provider?: string
  model?: string
  status?: string
  timestamp?: string
}

export interface LiveRequestOutcome {
  status: 'success' | 'error'
  /** Raw row timestamp (RFC3339-ish), kept verbatim for the row title. */
  at: string
}

const LIVE_FAILURE_STATUSES: Record<string, true> = { error: true }

/**
 * Latest real-request outcome for `provider`/`model` in a newest-first page.
 *
 * Matching is exact on both fields: rows for any other provider or model
 * are ignored, so a global failure or another client's traffic can never be
 * attributed to this row. `canceled` (client abort) is not a model failure
 * and is skipped — the scan continues to the next older row. Returns null
 * when the page carries no row for the pair.
 */
export function latestLiveRequestOutcome(
  details: readonly RequestDetailListRow[],
  provider: string,
  model: string,
): LiveRequestOutcome | null {
  if (!provider || !model) return null
  for (const row of details) {
    if (row.provider !== provider || row.model !== model) continue
    if (row.status === 'success') return { status: 'success', at: row.timestamp ?? '' }
    if (LIVE_FAILURE_STATUSES[row.status ?? '']) {
      return { status: 'error', at: row.timestamp ?? '' }
    }
    // canceled / unknown: not evidence about the model; keep scanning.
  }
  return null
}

/**
 * Whether a probe pass is contradicted by a newer real failure: the latest
 * real outcome is an error AND it is newer than the probe. A failure older
 * than the probe says nothing about now (the probe already superseded it),
 * and an unparseable timestamp on either side never paints stale.
 */
export function isProbeStale(
  outcome: LiveRequestOutcome | null,
  probeAtMs: number | undefined,
): boolean {
  if (!outcome || outcome.status !== 'error' || probeAtMs === undefined) return false
  const at = Date.parse(outcome.at)
  return !Number.isNaN(at) && at > probeAtMs
}
