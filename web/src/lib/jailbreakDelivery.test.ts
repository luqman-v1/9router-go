import { describe, expect, test } from 'bun:test'

import { coerceJailbreakMode, coerceJailbreakPosition, selectJailbreakMode } from './jailbreakDelivery'

describe('jailbreak delivery placement', () => {
  test('keeps valid system, default and append placements', () => {
    expect(coerceJailbreakPosition('', '')).toBe('')
    expect(coerceJailbreakPosition('system', '')).toBe('system')
    expect(coerceJailbreakPosition('append', '')).toBe('append')
    expect(coerceJailbreakPosition('append', 'chat')).toBe('')
    expect(coerceJailbreakPosition('system', 'chat')).toBe('system')
  })

  test('switching to chat clears an incompatible append placement', () => {
    expect(selectJailbreakMode('chat', 'append')).toEqual({ mode: 'chat', position: '' })
    expect(selectJailbreakMode('chat', 'system')).toEqual({ mode: 'chat', position: 'system' })
    expect(selectJailbreakMode('', 'append')).toEqual({ mode: '', position: 'append' })
    expect(coerceJailbreakMode('unexpected')).toBe('')
  })
})
