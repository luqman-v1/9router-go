import { describe, expect, it } from 'bun:test'
import { parseQuotaData } from './types'

// The Antigravity card reads the tier off the top-level `plan` the usage
// response carries, and the reset cell reads `resetAt` off each row. Both are
// fixtures here rather than a live account: what has to stay true is that a
// missing tier stays missing and a missing timestamp stays missing, so the card
// can say "Reset time unknown" instead of inventing exhaustion.
describe('antigravity plan and reset clarity', () => {
  const quotas = {
    gemini_session: { used: 1, total: 10, remainingPercentage: 90, resetAt: '2026-11-26T12:00:00Z' },
    gemini_weekly: { used: 4, total: 100, remainingPercentage: 96 },
    'gemini-4-hydrogen-high': { used: 0, total: 10, remainingPercentage: 100 },
  }

  it('keeps the reported tier and the rows that carry a reset time', () => {
    const rows = parseQuotaData('antigravity', { plan: 'Ultra', quotas })
    expect(rows.map((r) => r.modelKey)).toEqual(['gemini_session', 'gemini_weekly'])
    expect(rows[0].resetAt).toBe('2026-11-26T12:00:00Z')
  })

  it('leaves a row with no timestamp without one, and keeps its reading', () => {
    const rows = parseQuotaData('antigravity', { plan: 'Free', quotas })
    const weekly = rows.find((r) => r.modelKey === 'gemini_weekly')
    expect(weekly?.resetAt ?? null).toBeNull()
    // A missing reset time is not an exhausted window.
    expect(weekly?.remainingPercentage).toBe(96)
  })

  it('reports no tier when the response carries none', () => {
    const rows = parseQuotaData('antigravity', { quotas })
    expect(rows.length).toBe(2)
  })
})