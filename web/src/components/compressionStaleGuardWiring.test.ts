/**
 * loadData is triggered by the since-tracking effect and by the 15-second
 * auto-refresh interval with no sequencing, so changing the period while an
 * auto-refresh read is in flight let the older response resolve last and
 * overwrite `stats` with the previous window's numbers. There is no
 * component-test harness under bun:test to mount CompressionAnalyticsView,
 * so the wiring is pinned by a source scan; the guard's own contract is
 * unit-tested in web/src/lib/staleGuard.test.ts.
 */

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, test } from 'bun:test'

const source = readFileSync(join(import.meta.dirname, 'CompressionAnalyticsView.svelte'), 'utf8')

describe('CompressionAnalyticsView stale-response guard', () => {
  test('loadData discards writes from superseded reads', () => {
    expect(source).toContain('const loadGuard = createStaleGuard()')
    expect(source).toContain('if (!loadGuard.isCurrent(seq)) return')
    expect(source).toContain('if (loadGuard.isCurrent(seq)) loading = false')
  })
})
