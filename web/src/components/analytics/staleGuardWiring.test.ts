/**
 * loadStats and loadDetails write their results unconditionally, so a
 * superseded read — the 5-second poll racing a period switch, two quick
 * page clicks — resolving last would overwrite the newer read's numbers
 * (or flip the pager back). There is no component-test harness under
 * bun:test to mount AnalyticsView, so the wiring is pinned by a source
 * scan; the guard's own contract is unit-tested in
 * web/src/lib/staleGuard.test.ts.
 */

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, test } from 'bun:test'

const source = readFileSync(join(import.meta.dirname, 'AnalyticsView.svelte'), 'utf8')

describe('AnalyticsView stale-response guard', () => {
  test('loadStats and loadDetails discard writes from superseded reads', () => {
    expect(source).toContain('const statsGuard = createStaleGuard()')
    expect(source).toContain('const detailsGuard = createStaleGuard()')
    expect(source).toContain('if (!statsGuard.isCurrent(seq)) return')
    expect(source).toContain('if (!detailsGuard.isCurrent(seq)) return')
  })
})
