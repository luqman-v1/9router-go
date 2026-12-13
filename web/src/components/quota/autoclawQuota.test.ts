import { describe, expect, it } from 'bun:test'
import { parseQuotaData } from './types'

describe('autoclaw quota parsing', () => {
  it('renders wallet buckets as credit balances via the default parser', () => {
    const rows = parseQuotaData('autoclaw', {
      plan: 'AutoClaw (Day 4/7)',
      quotas: {
        'Daily Points': {
          used: 0,
          total: 0,
          resetAt: null,
          unlimited: false,
          isCreditBalance: true,
          currency: 'credits',
          remaining: 0,
        },
        'Reward Points': {
          used: 0,
          total: 1464,
          resetAt: '2026-12-07T15:17:03+08:00',
          unlimited: false,
          isCreditBalance: true,
          currency: 'credits',
          remaining: 1464,
        },
      },
    })
    expect(rows.map((r) => r.name)).toEqual(['Daily Points', 'Reward Points'])
    const reward = rows.find((r) => r.name === 'Reward Points')
    expect(reward?.isCreditBalance).toBe(true)
    expect(reward?.currency).toBe('credits')
    expect(reward?.total).toBe(1464)
    expect(reward?.resetAt).toBe('2026-12-07T15:17:03+08:00')
  })

  it('keeps the bare re-authorize message as an error row', () => {
    const rows = parseQuotaData('autoclaw', {
      message: 'AutoClaw authentication expired. Please re-authorize this connection.',
    })
    expect(rows).toHaveLength(1)
    expect(rows[0].message).toContain('re-authorize')
  })
})
