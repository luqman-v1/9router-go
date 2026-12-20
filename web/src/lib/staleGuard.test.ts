import { describe, expect, test } from 'bun:test'

import { createStaleGuard } from './staleGuard'

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((r) => (resolve = r))
  return { promise, resolve }
}

describe('createStaleGuard', () => {
  test('a ticket is current until the next one is taken', () => {
    const guard = createStaleGuard()
    const first = guard.next()
    expect(guard.isCurrent(first)).toBe(true)
    const second = guard.next()
    expect(guard.isCurrent(second)).toBe(true)
    expect(guard.isCurrent(first)).toBe(false)
  })

  test('a superseded stats read is discarded when it resolves last', async () => {
    // Mirrors loadStats: a ticket at entry, writes only while still current.
    const guard = createStaleGuard()
    const stale = deferred<{ totalRequests: number }>()
    const fresh = deferred<{ totalRequests: number }>()
    const pending = [stale.promise, fresh.promise]
    let call = 0
    const api = { getUsageStats: () => pending[call++] }
    let stats: { totalRequests: number } | null = null
    let statsError = 'unset'

    async function loadStats() {
      const seq = guard.next()
      try {
        const res = await api.getUsageStats()
        if (!guard.isCurrent(seq)) return
        stats = res
        statsError = ''
      } catch {
        if (!guard.isCurrent(seq)) return
        statsError = 'failed'
      }
    }

    const staleRead = loadStats() // 24h
    const freshRead = loadStats() // the operator switched to 7d
    fresh.resolve({ totalRequests: 7 })
    await freshRead
    expect(stats?.totalRequests).toBe(7)
    stale.resolve({ totalRequests: 24 }) // the 24h read resolves last
    await staleRead
    expect(stats?.totalRequests).toBe(7) // stale totals discarded
    expect(statsError).toBe('')
  })

  test('a stale failure does not report an error for the newer read', async () => {
    const guard = createStaleGuard()
    const stale = deferred<never>()
    const fresh = deferred<{ totalRequests: number }>()
    let statsError = ''

    async function loadStats(pending: Promise<{ totalRequests: number }>) {
      const seq = guard.next()
      try {
        const res = await pending
        if (!guard.isCurrent(seq)) return
        void res
        statsError = ''
      } catch {
        if (!guard.isCurrent(seq)) return
        statsError = 'Usage could not be loaded.'
      }
    }

    const staleRead = loadStats(stale.promise as Promise<{ totalRequests: number }>)
    const freshRead = loadStats(fresh.promise)
    fresh.resolve({ totalRequests: 7 })
    await freshRead
    stale.resolve(new Error('old period request failed') as never) // rejects last
    await staleRead
    expect(statsError).toBe('') // the stale error was discarded
  })

  test('a superseded page read does not flip the pager back', async () => {
    // Mirrors loadDetails: page 2 clicked while page 1 is in flight.
    const guard = createStaleGuard()
    const page1 = deferred<{ details: string[]; total: number }>()
    const page2 = deferred<{ details: string[]; total: number }>()
    const pending = [page1.promise, page2.promise]
    let call = 0
    const api = { getRequestDetails: () => pending[call++] }
    let details: string[] = []
    let detailsPage = 1

    async function loadDetails(page: number) {
      const seq = guard.next()
      const res = await api.getRequestDetails()
      if (!guard.isCurrent(seq)) return
      details = res.details
      detailsPage = page
    }

    const p1 = loadDetails(1)
    const p2 = loadDetails(2)
    page2.resolve({ details: ['b'], total: 2 })
    await p2
    expect(detailsPage).toBe(2)
    page1.resolve({ details: ['a'], total: 1 }) // page 1 resolves last
    await p1
    expect(detailsPage).toBe(2) // the pager stays on page 2
    expect(details).toEqual(['b'])
  })

  test('loading clears only when the current read resolves', async () => {
    // Mirrors loadData: the shared flag belongs to the initiating read.
    const guard = createStaleGuard()
    const stale = deferred<{ totalRequests: number }>()
    const fresh = deferred<{ totalRequests: number }>()
    const pending = [stale.promise, fresh.promise]
    let call = 0
    const api = { getCompressionAnalytics: () => pending[call++] }
    let stats: { totalRequests: number } | null = null
    let loading = true

    async function loadData() {
      const seq = guard.next()
      loading = true
      try {
        const res = await api.getCompressionAnalytics()
        if (!guard.isCurrent(seq)) return
        stats = res
      } finally {
        if (guard.isCurrent(seq)) loading = false
      }
    }

    const staleRead = loadData() // auto-refresh for 24h
    const freshRead = loadData() // since switched to 7d
    expect(loading).toBe(true)
    fresh.resolve({ totalRequests: 7 })
    await freshRead
    expect(loading).toBe(false)
    stale.resolve({ totalRequests: 24 }) // the stale read resolves last
    await staleRead
    expect(stats?.totalRequests).toBe(7)
    expect(loading).toBe(false)
  })
})
