// Percentage and reset-time formatting.
import type { NormalizedQuota } from './types'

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
