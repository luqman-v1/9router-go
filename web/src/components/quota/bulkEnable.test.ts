/**
 * Bulk-enable honesty (9router-pro v0.5.109-pro.16): the action must not
 * claim the rows still have quota — eligibility also covers rows whose quota
 * is unknown — and a toggle must refetch the row's quota instead of leaving
 * it empty or stale until the auto-refresh tick. bun test has no DOM, so the
 * assertions run against the component sources the way SkillsView.test.ts
 * pins its wiring.
 */
import { describe, expect, it } from 'bun:test'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

const COMPONENTS = join(import.meta.dirname, '..')
const VIEW_SRC = readFileSync(join(COMPONENTS, 'QuotaTrackerView.svelte'), 'utf8')
const CONTROLS_SRC = readFileSync(join(COMPONENTS, 'quota', 'QuotaTrackerControls.svelte'), 'utf8')

// sliceFunction returns the source between two top-level declarations, so an
// assertion about one handler cannot be satisfied by another's code.
function sliceFunction(src: string, start: string, end: string): string {
  const from = src.indexOf(start)
  if (from < 0) return ''
  const to = src.indexOf(end, from + start.length)
  return to < 0 ? src.slice(from) : src.slice(from, to)
}

describe('bulk-enable wording and refetch', () => {
  it('labels the turn-on action without claiming the rows have quota', () => {
    expect(CONTROLS_SRC).toContain('Turn on turned-off accounts')
    expect(CONTROLS_SRC).toContain('quota unknown until refreshed')
    expect(CONTROLS_SRC).not.toContain('Enable accounts with quota')
  })

  it('refetches the row quota after a single toggle', () => {
    const handler = sliceFunction(
      VIEW_SRC,
      'async function handleToggleConnectionActive',
      'async function bulkSetActive',
    )
    expect(handler).not.toBe('')
    expect(handler).toContain('fetchQuota(')
  })

  it('refetches every toggled row quota after a bulk toggle', () => {
    const handler = sliceFunction(
      VIEW_SRC,
      'async function bulkSetActive',
      'function handleDisableDepleted',
    )
    expect(handler).not.toBe('')
    expect(handler).toContain('fetchQuota(')
  })
})