import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createConnectionUpdates, createQuotaQueue } from './connectionUpdates'

function defer<T>() {
  let resolve!: (value: T) => void
  let reject!: (err: Error) => void
  const promise = new Promise<T>((ok, fail) => { resolve = ok; reject = fail })
  return { promise, resolve, reject }
}

describe('connection activity', () => {
  it('shows the change before confirmation, ignores double clicks and rejects stale polls', async () => {
    const rows = [{ id: 'a', isActive: 0 }, { id: 'b', isActive: 1 }]
    const request = defer<void>()
    const calls: unknown[] = []
    const updates = createConnectionUpdates(() => rows, (id, active) => {
      calls.push([id, active]); return request.promise
    })
    const before = updates.beginRead()
    const saved = updates.toggle('a')
    assert.equal(rows[0].isActive, 1)
    await updates.toggle('a')
    assert.deepEqual(calls, [['a', 1]])
    const during = updates.beginRead()
    request.resolve()
    await saved
    for (const merge of [before, during]) {
      const incoming = merge([{ id: 'a', isActive: 0 }, { id: 'b', isActive: 0 }])
      assert.deepEqual(incoming.map(c => c.isActive), [1, 0])
    }
    assert.equal(updates.beginRead()([{ id: 'a', isActive: 0 }])[0].isActive, 0)
  })

  it('rolls back the right row even if polling replaces it mid-save', async () => {
    let rows = [{ id: 'a', isActive: 1 }, { id: 'b', isActive: 1 }]
    const request = defer<void>()
    const updates = createConnectionUpdates(() => rows, id => id === 'a' ? request.promise : Promise.resolve())
    const saving = updates.toggle('a')
    await updates.toggle('b')
    rows = updates.beginRead()([{ id: 'a', isActive: 1 }, { id: 'b', isActive: 0 }])
    assert.deepEqual(rows.map(row => row.isActive), [0, 0])
    request.reject(new Error('not saved'))
    await assert.rejects(saving, /not saved/)
    assert.deepEqual(rows.map(row => row.isActive), [1, 0])
  })
})

describe('group switches', () => {
  it('writes only rows that differ, caps open writes, and rolls back just the failures', async () => {
    const providers = ['tokenharbor', 'openai', 'anthropic']
    const rows = Array.from({ length: 30 }, (_, i) => ({ id: `c${i}`, provider: providers[i % 3], isActive: i % 2 }))
    let open = 0
    let widest = 0
    const calls: string[] = []
    const updates = createConnectionUpdates(() => rows, async (id) => {
      calls.push(id)
      widest = Math.max(widest, ++open)
      await new Promise(r => setTimeout(r, 1))
      open--
      if (id === 'c6') throw new Error('rejected')
    })
    const ids = rows.filter(c => c.provider !== 'openai').map(c => c.id)
    const stale = ids.filter(id => rows.find(c => c.id === id)!.isActive === 0).length
    const failed = await updates.setMany(ids, true)
    assert.equal(failed, 1)
    assert.equal(calls.length, stale)
    assert.ok(widest <= 4)
    for (const row of rows) {
      const expected = row.provider === 'openai' ? Number(row.id.slice(1)) % 2 : row.id === 'c6' ? 0 : 1
      assert.equal(row.isActive, expected, row.id)
    }
    calls.length = 0
    assert.equal(await updates.setMany(ids, true), 1)
    assert.deepEqual(calls, ['c6'])
  })

  it('counts a row with a single toggle still saving as failed', async () => {
    const rows = [{ id: 'a', isActive: 1 }]
    const request = defer<void>()
    const calls: unknown[] = []
    const updates = createConnectionUpdates(() => rows, (id, active) => {
      calls.push([id, active]); return request.promise
    })
    const saving = updates.toggle('a')
    assert.equal(rows[0].isActive, 0)
    assert.equal(await updates.setMany(['a'], true), 1)
    assert.deepEqual(calls, [['a', 0]])
    request.resolve()
    await saving
    assert.equal(rows[0].isActive, 0)
  })
})

it('loads only visible, active quotas with a two-request cap, expiry and cancellation', async () => {
  const rows = Array.from({length: 535}, (_, i) => ({ id: String(i), isActive: i % 2, usageEligible: true }))
  rows.push({ id: 'unsupported', isActive: 1, usageEligible: false })
  const visible = new Set(['unsupported', ...rows.slice(0, 8).map(c => c.id)])
  const pending: { id: string; signal: AbortSignal; done: ReturnType<typeof defer<void>> }[] = []
  let now = 1000
  const queue = createQuotaQueue((id, signal) => {
    const done = defer<void>(); pending.push({id, signal, done}); return done.promise
  }, () => now)
  queue.sync(rows, visible)
  queue.sync(rows, visible)
  assert.deepEqual(pending.map(p => p.id), ['1', '3'])
  for (const i of [0, 1, 2, 3]) { pending[i].done.resolve(); await new Promise(r => setTimeout(r, 0)) }
  now += 10000
  queue.sync(rows, visible)
  assert.equal(pending.length, 4)
  now += 60000
  queue.sync(rows, visible)
  assert.equal(pending.length, 6)
  queue.sync([], new Set())
  assert.ok(pending.slice(-2).every(p => p.signal.aborted))
})

it('cools down after a failed quota read instead of retrying at once', async () => {
  const rows = [{ id: 'a', isActive: 1, usageEligible: true }]
  const visible = new Set(['a'])
  let calls = 0
  let now = 1000
  const queue = createQuotaQueue(() => { calls++; return Promise.reject(new Error('quota down')) }, () => now)
  queue.sync(rows, visible)
  await new Promise(r => setTimeout(r, 0))
  assert.equal(calls, 1)
  queue.sync(rows, visible)
  now += 59_999
  queue.sync(rows, visible)
  assert.equal(calls, 1)
  now += 1
  queue.sync(rows, visible)
  assert.equal(calls, 2)
})
