import { describe, expect, test } from 'bun:test'

import { isClaudeCodeModelAlias, modelRouteWarning } from './cliModelRoute'

describe('isClaudeCodeModelAlias', () => {
  test('treats built-in Claude Code aliases and their suffixes as exempt', () => {
    expect(isClaudeCodeModelAlias('claude', 'sonnet')).toBe(true)
    expect(isClaudeCodeModelAlias('claude', ' opus[1m] ')).toBe(true)
    expect(isClaudeCodeModelAlias('claude', 'Haiku(high)')).toBe(true)
    expect(isClaudeCodeModelAlias('claude', 'sonnet[1m](low)')).toBe(true)
  })

  test('keeps prefixed ids and non-Claude tools subject to route checks', () => {
    expect(isClaudeCodeModelAlias('claude', 'oc/sonnet')).toBe(false)
    expect(isClaudeCodeModelAlias('claude', 'deepseek/deepseek-reasoner')).toBe(false)
    expect(isClaudeCodeModelAlias('codex', 'sonnet')).toBe(false)
  })
})

describe('modelRouteWarning', () => {
  test('stays silent for routable or unknown verdicts', () => {
    expect(modelRouteWarning(null)).toBe('')
    expect(modelRouteWarning({ routable: true, provider: 'deepseek' })).toBe('')
  })

  test('names the disconnected provider and the fix', () => {
    const text = modelRouteWarning({
      routable: false,
      provider: 'deepseek',
      reason: 'no_active_connection',
    })
    expect(text).toContain('Provider "deepseek" has no active connection')
    expect(text).toContain('Providers')
  })

  test('falls back to a generic no-connection sentence without a provider', () => {
    const text = modelRouteWarning({ routable: false, reason: 'no_active_connection' })
    expect(text).toContain('No active provider')
  })

  test('explains an unresolved id', () => {
    const text = modelRouteWarning({ routable: false, reason: 'unresolved' })
    expect(text).toContain('does not recognize this model ID')
  })
})
