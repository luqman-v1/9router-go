import { describe, expect, test } from 'bun:test'

import { tabNeighbor } from './reorder'

// The chevrons act on the filtered tab; the neighbour has to come from the
// same tab or the swap walks past a hidden error/banned row (#2905).
describe('tabNeighbor', () => {
  const tab = [{ id: 'a' }, { id: 'b' }, { id: 'c' }]

  test('returns the visible neighbour in both directions', () => {
    expect(tabNeighbor(tab, 1, -1)?.id).toBe('a')
    expect(tabNeighbor(tab, 1, 1)?.id).toBe('c')
  })

  test('returns null at both tab boundaries', () => {
    expect(tabNeighbor(tab, 0, -1)).toBeNull()
    expect(tabNeighbor(tab, tab.length - 1, 1)).toBeNull()
  })

  test('bounds use the tab length, not the unfiltered pool', () => {
    const shortTab = [{ id: 'a' }]
    expect(tabNeighbor(shortTab, 0, 1)).toBeNull()
    expect(tabNeighbor(shortTab, 0, -1)).toBeNull()
  })
})
