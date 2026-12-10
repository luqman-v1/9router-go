import { describe, expect, it } from 'bun:test'
import {
  ANTIGRAVITY_AMBIGUOUS_PLAN_TIP,
  getCodexResetCreditCount,
  getConnectionSecondaryLabel,
  isAmbiguousPlan,
  kiroMethodLabel,
  kiroRegion,
  supportsAutoPing,
} from './labels'
import type { ProviderConnectionLike } from './types'

function conn(overrides: Partial<ProviderConnectionLike> = {}): ProviderConnectionLike {
  return { id: 'c1', provider: 'claude', ...overrides }
}

describe('isAmbiguousPlan', () => {
  it('reads only the server flag', () => {
    expect(isAmbiguousPlan({ planAmbiguous: true })).toBe(true)
    expect(isAmbiguousPlan({ planAmbiguous: false })).toBe(false)
    expect(isAmbiguousPlan({ plan: 'Free or Plus' })).toBe(false)
    expect(isAmbiguousPlan(undefined)).toBe(false)
  })
})

describe('supportsAutoPing', () => {
  it('admits oauth claude and codex', () => {
    expect(supportsAutoPing(conn({ provider: 'claude', authType: 'oauth' }))).toBe(true)
    expect(supportsAutoPing(conn({ provider: 'codex', authType: 'oauth' }))).toBe(true)
  })
  it('rejects api-key claude and codex', () => {
    expect(supportsAutoPing(conn({ provider: 'claude', authType: 'api_key' }))).toBe(false)
    expect(supportsAutoPing(conn({ provider: 'codex' }))).toBe(false)
  })
  it('admits command code regardless of auth type', () => {
    expect(supportsAutoPing(conn({ provider: 'commandcode-goat' }))).toBe(true)
    expect(supportsAutoPing(conn({ provider: 'commandcode-goat', authType: 'api_key' }))).toBe(true)
  })
  it('rejects other providers', () => {
    expect(supportsAutoPing(conn({ provider: 'kiro', authType: 'oauth' }))).toBe(false)
  })
})

describe('kiroMethodLabel', () => {
  it('uses the known method label', () => {
    expect(kiroMethodLabel(conn({ providerSpecificData: { authMethod: 'idc' } }))).toBe('IAM Identity Center')
    expect(kiroMethodLabel(conn({ providerSpecificData: { authMethod: 'builder-id' } }))).toBe('AWS Builder ID')
  })
  it('falls back to auth type', () => {
    expect(kiroMethodLabel(conn({ authType: 'api_key' }))).toBe('API Key')
    expect(kiroMethodLabel(conn({ authType: 'oauth' }))).toBe('OAuth')
    expect(kiroMethodLabel(conn({ providerSpecificData: { authMethod: 'unknown-method' }, authType: 'oauth' }))).toBe('OAuth')
  })
})

describe('kiroRegion', () => {
  it('prefers the explicit region', () => {
    expect(kiroRegion(conn({ providerSpecificData: { region: 'eu-west-1', profileArn: 'a:b:us-east-1:c' } }))).toBe('eu-west-1')
  })
  it('reads the region segment out of a profile ARN', () => {
    expect(kiroRegion(conn({ providerSpecificData: { profileArn: 'arn:aws:codewhisperer:us-west-2:123' } }))).toBe('us-west-2')
  })
  it('is empty when neither is present', () => {
    expect(kiroRegion(conn())).toBe('')
    expect(kiroRegion(conn({ providerSpecificData: { profileArn: 42 as unknown as string } }))).toBe('')
  })
})

describe('getConnectionSecondaryLabel', () => {
  it('shows the email when it differs from the name', () => {
    expect(getConnectionSecondaryLabel(conn({ name: 'Work', email: 'a@b.c' }))).toBe('a@b.c')
  })
  it('shows the display name when it differs from the name', () => {
    expect(getConnectionSecondaryLabel(conn({ name: 'Work', displayName: 'Acme' }))).toBe('Acme')
  })
  it('is null when nothing differs or nothing is set', () => {
    expect(getConnectionSecondaryLabel(conn({ name: 'Same', email: 'Same' }))).toBeNull()
    expect(getConnectionSecondaryLabel(conn())).toBeNull()
  })
  it('ignores blank strings', () => {
    expect(getConnectionSecondaryLabel(conn({ name: 'Work', email: '   ' }))).toBeNull()
  })
})

describe('getCodexResetCreditCount', () => {
  it('reads the available count', () => {
    expect(getCodexResetCreditCount({ raw: { resetCredits: { availableCount: 3 } } } as never)).toBe(3)
    expect(getCodexResetCreditCount({ raw: { resetCredits: { availableCount: '2' } } } as never)).toBe(2)
  })
  it('clamps negatives to zero and rejects nonsense', () => {
    expect(getCodexResetCreditCount({ raw: { resetCredits: { availableCount: -4 } } } as never)).toBe(0)
    expect(getCodexResetCreditCount({ raw: { resetCredits: { availableCount: 'many' } } } as never)).toBe(0)
    expect(getCodexResetCreditCount(undefined)).toBe(0)
    expect(getCodexResetCreditCount({ quotas: [] } as never)).toBe(0)
  })
})

describe('ANTIGRAVITY_AMBIGUOUS_PLAN_TIP', () => {
  it('names both plans', () => {
    expect(ANTIGRAVITY_AMBIGUOUS_PLAN_TIP).toContain('Free or Plus')
  })
})
