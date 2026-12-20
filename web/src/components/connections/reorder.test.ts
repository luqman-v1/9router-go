import { describe, expect, test } from 'bun:test'
import type { ProviderConnection } from '../../api/client'
import { neighbor, visibleConnections } from './reorder'

function conn(id: string, testStatus?: string | null, lastError?: string | null): ProviderConnection {
  return {
    id,
    provider: 'codex',
    authType: 'apikey',
    name: id,
    email: null,
    priority: 1,
    isActive: 1,
    data: '{}',
    createdAt: '',
    updatedAt: '',
    testStatus: testStatus ?? null,
    lastError: lastError ?? null,
  }
}

describe('visibleConnections', () => {
  test('keeps the unfiltered order inside the active tab', () => {
    const list = [conn('a'), conn('b', 'error'), conn('c'), conn('d', 'failed'), conn('e')]
    expect(visibleConnections(list, 'active').map((c) => c.id)).toEqual(['a', 'c', 'e'])
    expect(visibleConnections(list, 'error').map((c) => c.id)).toEqual(['b', 'd'])
  })

  test('moves banned rows to the banned tab and out of error', () => {
    const list = [
      conn('a'),
      conn('b', 'error'),
      conn('c', null, 'this service has been disabled in this account for violation'),
      conn('d'),
    ]
    expect(visibleConnections(list, 'banned').map((c) => c.id)).toEqual(['c'])
    expect(visibleConnections(list, 'error').map((c) => c.id)).toEqual(['b'])
  })

  test('returns an empty list for a tab with no matching rows', () => {
    expect(visibleConnections([conn('a')], 'banned')).toEqual([])
  })
})

describe('neighbor', () => {
  test('picks the adjacent visible row, skipping hidden rows', () => {
    const visible = visibleConnections([conn('a'), conn('b', 'error'), conn('c')], 'active')
    expect(neighbor(visible, 0, 1)?.id).toBe('c') // b is error and hidden
    expect(neighbor(visible, 1, -1)?.id).toBe('a')
    expect(neighbor(visible, 1, 1)).toBeNull() // last
  })

  test('returns null at both ends and for an out-of-range index', () => {
    const visible = [conn('a'), conn('b')]
    expect(neighbor(visible, 0, -1)).toBeNull()
    expect(neighbor(visible, 1, 1)).toBeNull()
    expect(neighbor(visible, 5, 1)).toBeNull()
  })

  test('single-row list has no neighbour in either direction', () => {
    const visible = [conn('a')]
    expect(neighbor(visible, 0, 1)).toBeNull()
    expect(neighbor(visible, 0, -1)).toBeNull()
  })
})