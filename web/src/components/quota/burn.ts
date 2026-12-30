// Burn-rate forecast label for a quota row (issue #2680).
//
// The gateway's burn estimator (internal/quota) reports fractionPerHour: the
// fraction of the window burned per hour, carrying the resetAt it applies to
// and its observedAt. This renders it as "burns ~X%/h · empty ~HH:MM"; the
// projection anchors on observedAt so the label is deterministic between
// refreshes instead of drifting with the wall clock.
import type { NormalizedQuota } from './types'

export function burnForecastLabel(quota: NormalizedQuota, now = Date.now()): string | null {
  const rate = quota.burnFractionPerHour
  if (rate === undefined || !Number.isFinite(rate) || rate <= 0) return null
  let label = `burns ~${Math.round(rate * 100)}%/h`
  const remaining = quota.remainingPercentage
  if (remaining !== undefined && remaining > 0) {
    const observedAt = quota.burnObservedAt ? Date.parse(quota.burnObservedAt) : now
    if (Number.isFinite(observedAt)) {
      const hoursToEmpty = remaining / 100 / rate
      const emptyAt = new Date(observedAt + hoursToEmpty * 3_600_000)
      if (Number.isFinite(emptyAt.getTime())) {
        label += ` · empty ~${emptyAt.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`
      }
    }
  }
  return label
}
