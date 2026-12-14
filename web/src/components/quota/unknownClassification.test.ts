import { describe, expect, it } from 'bun:test'
import {
  getQuotaStatus,
  isConnectionEligibleForBulkEnable,
  isConnectionQuotaUnknown,
  parseQuotaData,
  sortVisibleConnections,
  type ProviderConnectionLike,
} from './types'

function conn(id: string): ProviderConnectionLike {
  return { id, provider: 'ollama', isActive: 0 }
}

describe('unknown quota classification', () => {
  it('classifies Ollama Cloud with no reported limits as unknown', () => {
    const quotas = parseQuotaData('ollama', {
      message: 'Ollama Cloud connected. No usage limits reported.',
    })
    expect(quotas).toHaveLength(1)
    expect(quotas[0].quotaStatus).toBe('unknown')
    expect(getQuotaStatus(quotas[0])).toBe('unknown')
  })

  it('classifies finite rows as available or depleted, never unknown', () => {
    expect(getQuotaStatus({ name: 'a', used: 96, total: 100 })).toBe('depleted')
    expect(getQuotaStatus({ name: 'b', used: 50, total: 100 })).toBe('available')
  })

  it('excludes unknown connections from bulk enable', () => {
    const unknown = conn('u')
    const available = conn('a')
    const depleted = conn('d')
    const quotaData = {
      u: { quotas: [{ name: 'Usage limits', quotaStatus: 'unknown', used: 0, total: 0 }] },
      a: { quotas: [{ name: 'x', used: 50, total: 100 }] },
      d: { quotas: [{ name: 'x', used: 99, total: 100 }] },
    } as any
    expect(isConnectionQuotaUnknown(unknown, quotaData)).toBe(true)
    expect(isConnectionQuotaUnknown(available, quotaData)).toBe(false)
    expect(isConnectionEligibleForBulkEnable(unknown, quotaData)).toBe(false)
    expect(isConnectionEligibleForBulkEnable(available, quotaData)).toBe(true)
    expect(isConnectionEligibleForBulkEnable(depleted, quotaData)).toBe(false)
  })

  it('sorts unknown-limit connections after known ones when expiring first', () => {
    const unknown = conn('u')
    const known = conn('k')
    const quotaData = {
      u: { quotas: [{ name: 'Usage limits', quotaStatus: 'unknown', used: 0, total: 0 }] },
      k: { quotas: [{ name: 'x', used: 50, total: 100, resetAt: '2026-12-13T00:00:00Z' }] },
    } as any
    const sorted = sortVisibleConnections([unknown, known], quotaData, true, '', 'default')
    expect(sorted.map((c) => c.id)).toEqual(['k', 'u'])
  })

  it('keeps a reporting connection depleted while its silent sibling reads no data', () => {
    // One connection answers with quota windows, one answers without any:
    // the aggregate must classify each on its own payload.
    const depleted = conn('d')
    const silent = conn('s')
    const quotaData = {
      d: { plan: 'Pro', quotas: parseQuotaData('ollama', { quotas: { 'Session (5h)': { used: 100, total: 100 } } }) },
      s: {
        message: 'Ollama Cloud did not report quota data for this connection.',
        quotas: parseQuotaData('ollama', { message: 'Ollama Cloud did not report quota data for this connection.' }),
      },
    } as any
    expect(getQuotaStatus(quotaData.d.quotas[0])).toBe('depleted')
    expect(getQuotaStatus(quotaData.s.quotas[0])).toBe('unknown')
    expect(quotaData.s.quotas[0].emptyMessage).toBe('Ollama Cloud did not report quota data for this connection.')
    expect(isConnectionEligibleForBulkEnable(silent, quotaData)).toBe(false)
    expect(isConnectionEligibleForBulkEnable(depleted, quotaData)).toBe(false)
  })

  it('falls back to the no-data wording when the payload carries no message', () => {
    const quotas = parseQuotaData('ollama', {})
    expect(quotas[0].emptyMessage).toBe('Ollama Cloud did not report quota data for this connection.')
  })
})