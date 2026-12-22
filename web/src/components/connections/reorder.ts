// The dashboard's priority chevrons act on the filtered status tab, not the
// provider's full pool: the pool's own next row can be a hidden error/banned
// row the tab does not show, and a neighbour picked from the full pool moves a
// row past the hidden one instead of exchanging with the row the operator sees
// (issue #2905). Every reorder decision reads its neighbour from the tab list.
export function tabNeighbor<T>(tab: T[], idx: number, delta: -1 | 1): T | null {
  const target = idx + delta
  if (target < 0 || target >= tab.length) return null
  return tab[target]
}
