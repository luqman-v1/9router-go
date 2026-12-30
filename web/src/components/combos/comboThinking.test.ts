import { describe, expect, test } from 'bun:test'
import { applyComboModelThinking, canEditComboThinking, comboThinkingLevels, parseComboModelThinking } from './comboThinking'

describe('comboThinking', () => {
  test('parses plain model and suffixed model', () => {
    expect(parseComboModelThinking('cx/gpt-6.2-sol')).toEqual({
      base: 'cx/gpt-6.2-sol',
      level: '',
    })
    expect(parseComboModelThinking('cx/gpt-6.2-sol(high)')).toEqual({
      base: 'cx/gpt-6.2-sol',
      level: 'high',
    })
    expect(parseComboModelThinking('cc/claude-opus-5-5(none)')).toEqual({
      base: 'cc/claude-opus-5-5',
      level: 'off',
    })
  })

  test('preserves tier while changing a thinking level', () => {
    expect(applyComboModelThinking('cx/model(fast,high)', 'low')).toBe('cx/model(fast,low)')
    expect(applyComboModelThinking('cx/model(fast,high)', '')).toBe('cx/model(fast)')
    expect(applyComboModelThinking('cx/model(fast)', 'high')).toBe('cx/model(fast,high)')
  })

  test('offers only recognized reported levels and blocks opaque suffixes', () => {
    expect(comboThinkingLevels(undefined)).toEqual([])
    expect(comboThinkingLevels(['none', 'off', 'low', 'high', 'future', 'low'])).toEqual(['off', 'low', 'high'])
    expect(canEditComboThinking('cx/model(8192)')).toBe(false)
    expect(canEditComboThinking('cx/model(fast,mystery)')).toBe(false)
    expect(canEditComboThinking('cx/model(fast,high)')).toBe(true)
  })

  test('does not overwrite budgets or unknown suffixes', () => {
    expect(applyComboModelThinking('cx/model(8192)', 'high')).toBe('cx/model(8192)')
    expect(applyComboModelThinking('cx/model(fast,mystery)', 'high')).toBe('cx/model(fast,mystery)')
  })

  test('applies and clears thinking suffix cleanly', () => {
    expect(applyComboModelThinking('cx/gpt-6.2-sol', 'xhigh')).toBe('cx/gpt-6.2-sol(xhigh)')
    expect(applyComboModelThinking('cx/gpt-6.2-sol(high)', 'low')).toBe('cx/gpt-6.2-sol(low)')
    expect(applyComboModelThinking('cx/gpt-6.2-sol(high)', '')).toBe('cx/gpt-6.2-sol')
    expect(parseComboModelThinking('cx/model(fast,auto)').level).toBe('auto')
    expect(applyComboModelThinking('cx/gpt-6.2-sol(high)', 'auto')).toBe('cx/gpt-6.2-sol(auto)')
    expect(applyComboModelThinking('cx/model(fast,auto)', '')).toBe('cx/model(fast)')
  })
})
