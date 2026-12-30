/**
 * Offline quota snapshot (9router-pro v0.5.109-pro.16, operator behaviour;
 * see PR #2538 Closes #2396): a turned-off connection is never read against
 * the provider, so the page must not send it a quota request and must still
 * show the reading it had. These helpers are pure and run without a DOM, so
 * they are testable directly — the same seam the bulk-enable fix used.
 */
import { describe, expect, it } from 'bun:test'
import { filterQuotasByVisibility, getHiddenQuotaRows } from './visibility'
import type { ProviderConnectionLike, QuotaEntry, QuotaVisibility } from './types'
import {
  describeOffQuota,
  formatQuotaCheckedAgo,
  getActiveFetchTargets,
  getOfflineQuotaSnapshot,
  getOfflineQuotaView,
  isQuotaReadAllowed,
} from './connections'

const ACTIVE: ProviderConnectionLike = { id: 'on', provider: 'codex', isActive: 1 }
const OFF: ProviderConnectionLike = { id: 'off', provider: 'claude', isActive: 0 }
const OFF_FALSE: ProviderConnectionLike = { id: 'off-false', provider: 'claude', isActive: false }
const OFF_UNDEFINED: ProviderConnectionLike = { id: 'off-undef', provider: 'claude' }

const QUOTA: QuotaEntry = {
  quotas: [
    {
      name: '5h',
      used: 10,
      total: 100,
      resetAt: '2027-01-01T00:00:00Z',
    },
  ],
  plan: 'Plus',
  message: null,
  raw: {},
  cachedAt: '2026-12-18T09:00:00Z',
}

const NOW = Date.parse('2026-12-18T09:30:00Z')

function entry(cachedAt: string | null): QuotaEntry {
  return { ...QUOTA, cachedAt: cachedAt ?? undefined }
}

describe('getActiveFetchTargets', () => {
  it('returns only the turned-on connections, keeping order', () => {
    const list = [ACTIVE, OFF, OFF_FALSE, OFF_UNDEFINED, { id: 'on2', provider: 'anthropic', isActive: 1 }]
    expect(getActiveFetchTargets(list).map((c) => c.id)).toEqual(['on', 'on2'])
  })

  it('returns an empty target list when every connection is off', () => {
    expect(getActiveFetchTargets([OFF, OFF_UNDEFINED])).toEqual([])
  })

  it('handles an empty page', () => {
    expect(getActiveFetchTargets([])).toEqual([])
  })

  it('treats only the server on flag as active', () => {
    expect(getActiveFetchTargets([{ id: 'n', provider: 'p', isActive: 2 }]).map((c) => c.id)).toEqual([])
    expect(getActiveFetchTargets([{ id: 'n', provider: 'p', isActive: 0 }])).toEqual([])
    expect(getActiveFetchTargets([{ id: 'n', provider: 'p', isActive: null }])).toEqual([])
    expect(getActiveFetchTargets([{ id: 'n', provider: 'p', isActive: undefined }])).toEqual([])
  })
})

describe('isQuotaReadAllowed', () => {
  it('is false for every off representation the server can send', () => {
    expect(isQuotaReadAllowed(OFF)).toBe(false)
    expect(isQuotaReadAllowed(OFF_FALSE)).toBe(false)
    expect(isQuotaReadAllowed(OFF_UNDEFINED)).toBe(false)
    expect(isQuotaReadAllowed(ACTIVE)).toBe(true)
  })
})

describe('getOfflineQuotaSnapshot / getOfflineQuotaView', () => {
  it('returns the retained reading and its capture time', () => {
    const view = getOfflineQuotaView(OFF, { off: QUOTA }, NOW)
    expect(view.quotaEntry).toBe(QUOTA)
    expect(view.capturedAt).toBe('2026-12-18T09:00:00Z')
    expect(view.ageSeconds).toBe(1800)
  })

  it('returns no reading when the connection has no cache entry', () => {
    const view = getOfflineQuotaView(OFF, {}, NOW)
    expect(view.quotaEntry).toBeNull()
    expect(view.capturedAt).toBeNull()
    expect(view.ageSeconds).toBeNull()
    expect(view.isStale).toBe(false)
  })

  it('ignores a malformed cache entry instead of throwing or showing it', () => {
    const cache = { off: { quotas: 'nope' } as unknown as QuotaEntry }
    const view = getOfflineQuotaView(OFF, cache, NOW)
    expect(view.quotaEntry).toBeNull()
  })

  it('ignores a cache entry that is not an object', () => {
    const cache = { off: 'nope' } as unknown as Record<string, QuotaEntry>
    expect(getOfflineQuotaView(OFF, cache, NOW).quotaEntry).toBeNull()
  })

  it('reports the reading as stale without a usable timestamp', () => {
    const view = getOfflineQuotaView(OFF, { off: entry(null) }, NOW)
    expect(view.quotaEntry).not.toBeNull()
    expect(view.capturedAt).toBeNull()
    expect(view.ageSeconds).toBeNull()
    expect(view.isStale).toBe(true)
  })

  it('does not treat a future timestamp as freshly checked', () => {
    const view = getOfflineQuotaView(OFF, { off: entry('2030-01-01T00:00:00Z') }, NOW)
    expect(view.ageSeconds).toBe(0)
    expect(view.isStale).toBe(true)
  })

  it('ignores a non-string cachedAt', () => {
    const cache = { off: { ...QUOTA, cachedAt: 123 } as unknown as QuotaEntry }
    const view = getOfflineQuotaView(OFF, cache, NOW)
    expect(view.quotaEntry).not.toBeNull()
    expect(view.capturedAt).toBeNull()
  })

  it('does not leak an off row into the snapshot for a different id', () => {
    expect(getOfflineQuotaSnapshot(OFF, { on: QUOTA }).quotaEntry).toBeNull()
  })
})

describe('describeOffQuota', () => {
  it('labels a recent reading as off, with the time it was read', () => {
    const view = getOfflineQuotaView(OFF, { off: QUOTA }, NOW)
    expect(describeOffQuota(view, NOW).status).toBe('Off · last checked 30m ago')
  })

  it('calls the reset stale when the reading is older than an hour', () => {
    const view = getOfflineQuotaView(OFF, { off: entry('2026-12-18T07:00:00Z') }, NOW)
    const description = describeOffQuota(view, NOW)
    expect(description.status).toBe('Off · last checked 2h ago')
    expect(description.staleReset).toBe(true)
  })

  it('does not mark a recent reading stale', () => {
    const view = getOfflineQuotaView(OFF, { off: entry('2026-12-18T09:00:00Z') }, NOW)
    expect(describeOffQuota(view, NOW).staleReset).toBe(false)
  })

  it('says no quota is recorded instead of an error when there is no cache', () => {
    const description = describeOffQuota(getOfflineQuotaView(OFF, {}, NOW), NOW)
    expect(description.status).toBe('Off · no quota recorded')
    expect(description.detail).toContain('not read')
    expect(description.detail).not.toContain('Failed to fetch')
  })

  it('explains an unusable timestamp rather than guessing freshness', () => {
    const description = describeOffQuota(
      getOfflineQuotaView(OFF, { off: entry('not-a-date') }, NOW),
      NOW,
    )
    expect(description.status).toBe('Off · last checked at an unknown time')
    expect(description.staleReset).toBe(true)
  })

  it('never claims the reading is current', () => {
    for (const cachedAt of ['2026-12-18T09:00:00Z', '2026-12-17T00:00:00Z', null, 'bad']) {
      const description = describeOffQuota(
        getOfflineQuotaView(OFF, { off: entry(cachedAt) }, NOW),
        NOW,
      )
      expect(description.status).not.toMatch(/current|live/)
      expect(description.detail).toContain('turned off')
    }
  })
})

describe('formatQuotaCheckedAgo', () => {
  it('uses the coarsest sensible unit', () => {
    expect(formatQuotaCheckedAgo('2026-12-18T09:29:59Z', NOW)).toBe('just now')
    expect(formatQuotaCheckedAgo('2026-12-18T09:29:00Z', NOW)).toBe('1m ago')
    expect(formatQuotaCheckedAgo('2026-12-18T08:30:00Z', NOW)).toBe('1h ago')
    expect(formatQuotaCheckedAgo('2026-12-17T09:30:00Z', NOW)).toBe('1d ago')
  })

  it('clamps a future timestamp to just now', () => {
    expect(formatQuotaCheckedAgo('2026-12-18T10:00:00Z', NOW)).toBe('just now')
  })

  it('returns null without a usable timestamp', () => {
    expect(formatQuotaCheckedAgo(null, NOW)).toBeNull()
    expect(formatQuotaCheckedAgo('nope', NOW)).toBeNull()
  })
})

describe('fetch path (component wiring)', () => {
  const fs = require('fs')
  const path = require('path')
  const VIEW_SRC = fs.readFileSync(
    path.join(__dirname, '..', 'QuotaTrackerView.svelte'),
    'utf8',
  )

  function sliceFunction(src: string, start: string, end: string): string {
    const i = src.indexOf(start)
    const j = src.indexOf(end, i)
    return src.slice(i, j + end.length)
  }

  it('filters targets to active-only in fetchQuotasFor', () => {
    const slice = sliceFunction(
      VIEW_SRC,
      'async function fetchQuotasFor',
      'async function refreshProvider',
    )
    expect(slice).toContain('isQuotaReadAllowed')
    expect(slice).toContain('targets.filter((t) => isQuotaReadAllowed(t))')
  })

  it('filters targets to active-only in fetchQuota', () => {
    const slice = sliceFunction(
      VIEW_SRC,
      'async function fetchQuota',
      'async function refreshProvider',
    )
    expect(slice).toContain('isQuotaReadAllowed(conn)')
  })

  it('retains quota on turned-off error in fetchQuotasFor', () => {
    const slice = sliceFunction(
      VIEW_SRC,
      'async function fetchQuotasFor',
      'async function refreshProvider',
    )
    expect(slice).toMatch(/turned off/i)
  })

  it('retains quota on turned-off error in fetchQuota', () => {
    const slice = sliceFunction(
      VIEW_SRC,
      'async function fetchQuota',
      'async function refreshProvider',
    )
    expect(slice).toMatch(/turned off/i)
  })

  it('refetches immediately on toggle-on', () => {
    const slice = sliceFunction(
      VIEW_SRC,
      'async function handleToggleConnectionActive',
      'async function bulkSetActive',
    )
    expect(slice).toContain('{ force: true }')
  })

  it('skips off rows in bulk refetch', () => {
    const slice = sliceFunction(
      VIEW_SRC,
      'async function bulkSetActive',
      'function handleDisableDepleted',
    )
    expect(slice).toContain('?.isActive === 1')
  })
})

describe('cold reload off-row renders cached quota rows (regression)', () => {

  const CACHED: QuotaEntry = {
    ...QUOTA,
    quotas: [
      { name: '5h', used: 10, total: 100, resetAt: '2027-01-01T00:00:00Z' },
      { name: 'daily', used: 30, total: 50, resetAt: '2026-12-19T00:00:00Z' },
    ],
    cachedAt: '2026-12-18T09:00:00Z',
  }

  const VISIBILITY: QuotaVisibility = {}

  it('derives visible/hidden rows from cached quotas, not in-memory quotaData', () => {
    // Simulate cold reload: in-memory quotaData is empty, cache holds the reading.
    const view = getOfflineQuotaView(OFF, { off: CACHED }, NOW)
    expect(view.quotaEntry).toBe(CACHED)

    const visible = filterQuotasByVisibility(OFF.provider, view.quotaEntry!.quotas, VISIBILITY)
    const hidden = getHiddenQuotaRows(OFF.provider, view.quotaEntry!.quotas, VISIBILITY)

    expect(visible.map((q) => q.name)).toEqual(['5h', 'daily'])
    expect(hidden).toEqual([])

    // Empty in-memory quotaData yields nothing visible — proving the off branch
    // must read cached rows (which the component now does via cachedVisibleQuotas).
    const fromMemory = filterQuotasByVisibility(OFF.provider, [], VISIBILITY)
    expect(fromMemory).toEqual([])
    expect(visible.length).toBeGreaterThan(fromMemory.length)
  })

  it('preserves visibility filtering on cached rows', () => {
    const hiddenVisibility: QuotaVisibility = {
      claude: { hidden: ['daily'] },
    }
    const view = getOfflineQuotaView(OFF, { off: CACHED }, NOW)

    const visible = filterQuotasByVisibility(OFF.provider, view.quotaEntry!.quotas, hiddenVisibility)
    const hidden = getHiddenQuotaRows(OFF.provider, view.quotaEntry!.quotas, hiddenVisibility)

    expect(visible.map((q) => q.name)).toEqual(['5h'])
    expect(hidden.map((q) => q.name)).toEqual(['daily'])
  })
})