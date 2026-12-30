/**
 * CombosView writes comboStrategies (and capacityAdapter) optimistically and
 * used to leave a refused value on screen: seven handlers only console.error'd
 * and two sites used a blocking alert(). There is no component-test harness
 * under bun:test to mount the view, so the wiring is pinned by a source scan;
 * the rollback-and-toast discipline itself is unit-tested in types.test.ts
 * (optimisticPatch).
 */

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, test } from 'bun:test'

const source = readFileSync(join(import.meta.dirname, 'CombosView.svelte'), 'utf8')

describe('CombosView policy-save wiring', () => {
  test('every policy write routes through the optimistic patch helper', () => {
    expect(source).toContain('function patchComboStrategies(')
    // Twelve call sites: strategy, stored-order, response timeout, budget
    // calls, budget window, context-window mode, context window, judge set,
    // judge clear, router model, smart policy and the bulk strategy apply.
    const callSites = source.split('patchComboStrategies(').length - 1
    expect(callSites).toBeGreaterThanOrEqual(13) // 12 call sites + 1 definition
  })

  test('a refused save surfaces through notifications, not console or alert', () => {
    expect(source).not.toContain('alert(')
    expect(source).toContain('notifications.error(')
    // The console.error strings the formerly silent handlers carried are gone;
    // only flows with their own inline error UI (or a partial delete summary)
    // still log to the console.
    for (const silent of [
      'Failed to update combo strategy',
      'Failed to update stored-order flag',
      'Failed to update model response timeout',
      'Failed to update combo budget',
      'Failed to update combo context window',
      'Failed to update judge model',
      'Failed to clear judge',
      'Failed to set smart router model',
      'Failed to save smart policy',
      'Failed to update capacity adapter',
    ]) {
      expect(source).not.toContain(silent)
    }
    for (const kept of [
      'Failed to load settings:',
      'Failed to save combo:',
      'Failed to reconcile combos:',
    ]) {
      expect(source).toContain(kept)
    }
  })
})
