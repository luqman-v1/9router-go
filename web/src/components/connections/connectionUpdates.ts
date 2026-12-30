type Row = { id: string; isActive: number; usageEligible?: boolean }

// A poll started before a PUT completed can still contain the previous flag.
// Merge all its other data, but wait for a newer poll to accept that flag.
export function createConnectionUpdates<T extends Row>(
  rows: () => T[],
  save: (id: string, active: number) => Promise<unknown>,
) {
  const pending = new Set<string>()
  const completed = new Map<string, number>()
  let revision = 0

  function beginRead() {
    const start = revision
    return (incoming: T[]) => {
      if (!pending.size && start === revision) return incoming
      const current = new Map(rows().map(row => [row.id, row.isActive]))
      for (const row of incoming) {
        if (!pending.has(row.id) && (completed.get(row.id) ?? 0) <= start) continue
        row.isActive = current.get(row.id) ?? row.isActive
      }
      return incoming
    }
  }

  async function write(id: string, next: number) {
    const row = rows().find(c => c.id === id)
    if (!row || pending.has(id) || row.isActive === next) return
    const previous = row.isActive
    pending.add(id)
    row.isActive = next
    try {
      await save(id, next)
    } catch (err) {
      const current = rows().find(c => c.id === id)
      if (current) current.isActive = previous
      throw err
    } finally {
      pending.delete(id)
      completed.set(id, ++revision)
    }
  }
  function toggle(id: string) {
    const row = rows().find(c => c.id === id)
    return row ? write(id, row.isActive === 1 ? 0 : 1) : Promise.resolve()
  }

  // Group switches touch only rows that differ, show the result at once and
  // keep at most `limit` writes open so the dashboard stays usable. Returns
  // the number of rows that could not be saved (each is rolled back).
  async function setMany(ids: string[], active: boolean, limit = 4) {
    const wanted = new Set(ids)
    const next = active ? 1 : 0
    const queue = rows().filter(c => wanted.has(c.id) && c.isActive !== next).map(c => c.id)
    let failed = 0
    const worker = async () => {
      for (let id = queue.shift(); id !== undefined; id = queue.shift()) {
        // A row whose single toggle is still saving cannot take the group
        // write; count it failed instead of reporting a save that never ran.
        if (pending.has(id)) { failed++; continue }
        await write(id, next).catch(() => { failed++ })
      }
    }
    await Promise.all(Array.from({ length: Math.min(limit, queue.length) }, worker))
    return failed
  }
  return { beginRead, toggle, setMany }
}

// Quota badges are secondary to dashboard writes: leave connection slots free.
export function createQuotaQueue(
  read: (id: string, signal: AbortSignal) => Promise<void>,
  now = Date.now,
) {
  const expires = new Map<string, number>()
  const inFlight = new Map<string, AbortController>()
  let wanted = new Set<string>()
  function pump() {
    for (const id of wanted) {
      if (inFlight.size >= 2) break
      if (inFlight.has(id) || (expires.get(id) ?? 0) > now()) continue
      const controller = new AbortController()
      inFlight.set(id, controller)
      void read(id, controller.signal).catch(() => {
        // Failed quota reads also cool down for a minute; never retry in a hot loop.
      }).finally(() => {
        if (!controller.signal.aborted) expires.set(id, now() + 60_000)
        inFlight.delete(id)
        pump()
      })
    }
  }
  function sync(rows: Row[], visible: ReadonlySet<string>) {
    const active = new Set(rows.filter(c => c.usageEligible !== false && c.isActive === 1).map(c => c.id))
    wanted = new Set([...visible].filter(id => active.has(id)))
    for (const id of expires.keys()) if (!active.has(id)) expires.delete(id)
    for (const [id, controller] of inFlight) if (!wanted.has(id)) controller.abort()
    pump()
  }
  return { sync }
}
