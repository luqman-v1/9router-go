import { describe, expect, test } from 'bun:test'
import { burnForecastLabel } from './burn'
import { parseQuotaData } from './parse'

// Issue #2680: the burn-rate fields the Go estimator attaches to a quota row
// survive the parse and render as a forecast label.

describe('burnForecastLabel', () => {
  test('renders rate and projected empty time from observedAt', () => {
    const label = burnForecastLabel({
      name: 'daily',
      used: 400,
      total: 1000,
      remainingPercentage: 60,
      burnFractionPerHour: 0.05,
      burnObservedAt: '2026-12-17T12:00:00Z',
    })
    expect(label).toContain('burns ~5%/h')
    // 60% left at 5%/h = 12h after observedAt = 2026-12-18T00:00 local.
    expect(label).toMatch(/empty ~/)
  })

  test('omits the projection when remaining is unknown', () => {
    const label = burnForecastLabel({ name: 'daily', used: 0, total: 0, burnFractionPerHour: 0.05 })
    expect(label).toBe('burns ~5%/h')
  })

  test('returns null without a rate or for a non-positive rate', () => {
    expect(burnForecastLabel({ name: 'x', used: 0, total: 0 })).toBeNull()
    expect(burnForecastLabel({ name: 'x', used: 0, total: 0, burnFractionPerHour: 0 })).toBeNull()
    expect(burnForecastLabel({ name: 'x', used: 0, total: 0, burnFractionPerHour: -1 })).toBeNull()
  })
})

describe('parseQuotaData burn pass-through', () => {
  test('copies burn fields onto the normalized row by window key', () => {
    const rows = parseQuotaData('codex', {
      quotas: {
        session: {
          used: 10,
          total: 100,
          remaining: 90,
          burnFractionPerHour: 0.12,
          burnResetAt: '2026-12-17T23:00:00Z',
          burnObservedAt: '2026-12-17T12:00:00Z',
        },
      },
    })
    expect(rows).toHaveLength(1)
    expect(rows[0].quotaType).toBe('session')
    expect(rows[0].burnFractionPerHour).toBe(0.12)
    expect(rows[0].burnResetAt).toBe('2026-12-17T23:00:00Z')
    expect(rows[0].burnObservedAt).toBe('2026-12-17T12:00:00Z')
  })

  test('rows without burn fields stay untouched', () => {
    const rows = parseQuotaData('codex', { quotas: { session: { used: 10, total: 100, remaining: 90 } } })
    expect(rows[0].burnFractionPerHour).toBeUndefined()
  })
})
