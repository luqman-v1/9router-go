/**
 * Priority reorder across hidden rows (#2905).
 *
 * The connections card renders one status tab at a time, but the provider pool
 * keeps every row. A row hidden on the Error tab between two Active rows used
 * to make the down chevron walk the pool by one position instead of swapping
 * with the row the operator actually sees, and the last visible row kept an
 * enabled down arrow because `isLast` read the unfiltered length.
 *
 * Pinned here against the real dashboard: seeding A(active), B(error), C(active)
 * on one provider, clicking A's down chevron on the Active tab swaps A with C
 * (the visible neighbour) — the server renumbers C,B,A — and C's down chevron
 * is disabled because C is last on the tab.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20465
/** bun:test's default per-test timeout is 5s; the click + poll needs more. */
const SLOW = 30_000

/** A key-auth provider: rows seed through the plain API without an OAuth dance. */
const PROVIDER_ID = 'deepseek'
const NAME_A = 'reorder-a'
const NAME_B = 'reorder-b'
const NAME_C = 'reorder-c'

let app: Dashboard
let page: Page
const ids: Record<string, string> = {}

async function seedConnection(name: string, testStatus: 'active' | 'error'): Promise<string> {
  const res = await page.request.post(`${app.baseURL}/api/connections`, {
    data: { provider: PROVIDER_ID, authType: 'apikey', name, apiKey: 'sk-e2e-reorder-key', testStatus },
  })
  expect(res.ok()).toBe(true)
  const body = (await res.json()) as { id?: string; connection?: { id?: string } }
  const id = body.id ?? body.connection?.id ?? ''
  expect(id).not.toBe('')
  return id
}

/** The pool order (ids by priority) as the server holds it. */
async function poolOrder(): Promise<string[]> {
  const res = await page.request.get(`${app.baseURL}/api/connections`)
  expect(res.ok()).toBe(true)
  const rows = (await res.json()) as { id: string; provider: string; priority: number | null }[]
  return rows
    .filter((r) => r.provider === PROVIDER_ID)
    .sort((x, y) => (x.priority ?? 999) - (y.priority ?? 999))
    .map((r) => r.id)
}

/**
 * One row's chevron, addressed by the name the row renders. Rows live in
 * `div.items-stretch` blocks; the title attribute is the chevron's only label.
 */
function rowChevron(name: string, title: 'Move up' | 'Move down') {
  return page
    .locator('div.items-stretch')
    .filter({ has: page.locator('p.font-medium', { hasText: name }) })
    .getByTitle(title)
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  ids.a = await seedConnection(NAME_A, 'active')
  ids.b = await seedConnection(NAME_B, 'error')
  ids.c = await seedConnection(NAME_C, 'active')
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('priority reorder across hidden rows', () => {
  test('the down chevron swaps with the visible neighbour, not the hidden row', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
    await rowChevron(NAME_A, 'Move down').click()

    const deadline = Date.now() + 15_000
    let order = await poolOrder()
    while (JSON.stringify(order) !== JSON.stringify([ids.c, ids.b, ids.a]) && Date.now() < deadline) {
      await page.waitForTimeout(250)
      order = await poolOrder()
    }
    // A swapped with C (the visible neighbour); B stayed between them. The old
    // direction-based move produced A,B,C → B,A,C with A next to the hidden row.
    expect(order).toEqual([ids.c, ids.b, ids.a])
  }, SLOW)

  // After the first test's swap the Active tab reads [C, A] with priorities
  // c=1, b=2(error), a=3 — so the last visible row is now A, and its down
  // chevron must be disabled (the old `isLast` read the unfiltered length and
  // left it enabled whenever hidden rows followed).
  test('the last visible row keeps its down chevron disabled', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
    // The last row's chevron is disabled AND retitled: the old `isLast` read
    // the unfiltered length, so a last-visible row with hidden rows after it
    // kept an enabled "Move down" chevron.
    const chevron = page
      .locator('div.items-stretch')
      .filter({ has: page.locator('p.font-medium', { hasText: NAME_A }) })
      .getByTitle('Already last')
    await chevron.waitFor({ state: 'visible', timeout: 15_000 })
    expect((await chevron.getAttribute('disabled')) !== null).toBe(true)
  }, SLOW)
})
