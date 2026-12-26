import { describe, expect, test } from 'bun:test'
import { compareProviderCards } from './types'

// compareProviderCards pins the providers-page section order from upstream
// decolua/9router@bf14ea92d: connected (or noAuth) cards first, catalog
// priority next, name last. Custom nodes carry no priority and land after
// prioritized entries at equal readiness.
describe('compareProviderCards', () => {
  const stats = (connected: number) => ({ total: 1, connected, errorCount: 0, allDisabled: connected === 0, latestError: undefined, connections: [] })

  test('a connected card sorts before an unconfigured one', () => {
    const list = [
      { name: 'zeta', stats: stats(0) },
      { name: 'alpha', stats: stats(1) },
    ]
    const sorted = [...list].sort(compareProviderCards)
    expect(sorted.map((p) => p.name)).toEqual(['alpha', 'zeta'])
  })

  test('equal readiness orders by priority, then name', () => {
    const list = [
      { name: 'b', priority: 20, stats: stats(1) },
      { name: 'a', priority: 20, stats: stats(1) },
      { name: 'c', priority: 10, stats: stats(1) },
    ]
    const sorted = [...list].sort(compareProviderCards)
    expect(sorted.map((p) => p.name)).toEqual(['c', 'a', 'b'])
  })

  test('noAuth counts as ready, and custom nodes (no priority) come after prioritized ones', () => {
    const list = [
      { name: 'custom-node', stats: stats(1) },
      { name: 'freebie', noAuth: true, priority: 50, stats: stats(0) },
    ]
    const sorted = [...list].sort(compareProviderCards)
    expect(sorted.map((p) => p.name)).toEqual(['freebie', 'custom-node'])
  })

  test('the comparator never mutates its input', () => {
    const list = [
      { name: 'zeta', stats: stats(0) },
      { name: 'alpha', stats: stats(1) },
    ]
    const snapshot = [...list]
    ;[...list].sort(compareProviderCards)
    expect(list).toEqual(snapshot)
  })
})
