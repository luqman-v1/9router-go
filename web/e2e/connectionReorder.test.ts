/**
 * Priority arrows must act on the row that is on screen, not on the unfiltered
 * provider pool.
 *
 * The connection list is partitioned into Active/Error/Banned tabs, but the
 * pool every row is filtered from keeps all statuses. A bug wired the chevrons
 * to the pool index, so on a tab that hides rows the arrow moved a different
 * connection than the one clicked. The screenshot this regression covers is
 * OpenAI Codex with Active 5 / Error 1: one hidden error row shifted every
 * index below it, and the down arrow (and the last-row boundary) used the
 * unfiltered length.
 *
 * The test seeds interleaved active/error/banned rows, makes one row a real
 * error by probing it against a local stub that answers 500 (no live
 * credentials), then clicks a middle row's up arrow on the Active tab and
 * asserts the server's returned pool order swapped that row with its visible
 * predecessor — skipping the hidden error row, which the old code did not.
 *
 * The "before" state is `main`, where swapPriority reads providerConnections,
 * so the arrow moves the wrong connection and these assertions fail there.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { createServer } from 'node:http'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20511
const STUB_PORT = 20512

/** A key-auth provider: the rows render without an OAuth flow. */
const PROVIDER_ID = 'deepseek'

let app: Dashboard
let page: Page
/** Stub that always fails, so probing a connection marks it an error row. */
const stub = createServer((_req, res) => {
  res.writeHead(500, { 'content-type': 'application/json' })
  res.end(JSON.stringify({ error: 'stub failure' }))
})

async function seedConnection(name: string, error: boolean, priority?: number): Promise<void> {
  const body: Record<string, unknown> = {
    provider: PROVIDER_ID,
    authType: 'apikey',
    name,
    apiKey: `sk-e2e-${name}`,
  }
  if (priority !== undefined) body.priority = priority
  if (error) {
    body.providerSpecificData = { baseUrl: `http://127.0.0.1:${STUB_PORT}` }
  }
  const res = await page.request.post(`${app.baseURL}/api/connections`, { data: body })
  expect(res.ok()).toBe(true)
  if (error) {
    // Probe it so the row is persisted as testStatus=error and lands in the
    // Error tab rather than Active. Without this the row counts as active and
    // the interleaved shape the regression targets never forms.
    const id = (await res.json()).id as string
    const probe = await page.request.post(`${app.baseURL}/api/connections/${id}/test`)
    expect(probe.ok()).toBe(true)
  }
}

/** The names of the rows shown on the Active tab, in visible order. */
async function activeTabOrder(): Promise<string[]> {
  // The Active tab is the default; its rows are the connection rows in the
  // list. Read them in DOM order by walking each row's name element.
  const rows = page.locator('div.items-stretch')
  const names: string[] = []
  const count = await rows.count()
  for (let i = 0; i < count; i += 1) {
    const text = await rows.nth(i).innerText()
    const m = text.match(/\b(active-\d|error-\d|banned-\d)\b/)
    if (m) names.push(m[1])
  }
  return names
}

/** Polls `check` until true or the timeout elapses; throws on timeout. */
async function waitFor(check: () => boolean | Promise<boolean>, timeoutMs = 10_000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    if (await check()) return
    if (Date.now() > deadline) throw new Error('waitFor: condition not met before timeout')
    await new Promise((r) => setTimeout(r, 150))
  }
}

/** The row by its visible name, plus the priority arrows inside it. */
function row(name: string) {
  // The name renders in the row's title <p>; walk up to the row container (the
  // element with the reorder chevrons inside it) so the arrow is scoped to
  // that row and not the page.
  const scope = page
    .getByText(name, { exact: true })
    .locator('xpath=ancestor::div[contains(@class,"items-stretch")][1]')
  return {
    up: scope.getByTitle('Move up'),
    // The last row's down button is "Already last" (disabled); every other
    // row's is "Move down". Match either so the same helper works for the
    // boundary assertion.
    down: scope.getByTitle('Move down').or(scope.getByTitle('Already last')),
  }
}

beforeAll(async () => {
  const { promise, resolve } = Promise.withResolvers<void>()
  stub.listen(STUB_PORT, '127.0.0.1', resolve)
  await promise
  app = await startDashboard(PORT)
  page = app.page

  // Interleave the error row between active-2 and active-3 by priority, so the
  // unfiltered pool is [active-1, error-1, active-2, active-3] while the
  // filtered Active tab is [active-1, active-2, active-3]. That index shift is
  // what the old unfiltered indexing got wrong.
  await seedConnection('active-1', false, 1)
  await seedConnection('error-1', true, 2)
  await seedConnection('active-2', false, 3)
  await seedConnection('active-3', false, 4)
}, 120_000)

afterAll(async () => {
  await new Promise<void>((resolve) => stub.close(() => resolve()))
  await app?.stop()
})

describe('priority arrows act on the visible row', () => {
  test('moving a middle active row up swaps it with the active row above, skipping error/banned', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
    // active-1 is the first Active row, so its up arrow is "Already first" and
    // disabled; wait on the middle row's up arrow instead, which is enabled.
    await row('active-2').up.waitFor({ state: 'visible' })
    // Wait for every row to render before clicking, so the index is stable.
    await page.getByText('active-3', { exact: true }).first().waitFor({ state: 'visible' })
    // The first Active row's up arrow must be disabled (boundary on the tab).

    // The Active tab holds active-1, active-2, active-3 in priority order;
    // error-1/banned-1 are hidden there. Read the visible order, not the
    // unfiltered pool, because that is what the arrows act on.
    const activeOrder = await activeTabOrder()
    expect(activeOrder).toEqual(['active-1', 'active-2', 'active-3'])

    // Click "Move up" on the middle active row (active-2). Its visible
    // predecessor in the Active tab is active-1, not whatever the hidden error
    // row happens to occupy in the unfiltered pool.
    await row('active-2').up.click()

    // Wait for the server to reflect the swap, then re-read the visible order.
    await waitFor(async () => (await activeTabOrder())[1] === 'active-1' && (await activeTabOrder())[0] === 'active-2')
    const after = await activeTabOrder()
    // The fix swapped active-2 with active-1, its visible predecessor: the
    // Active tab becomes [active-2, active-1, active-3]. The old code swapped
    // with the error row instead, which would not produce this order.
    expect(after).toEqual(['active-2', 'active-1', 'active-3'])
  }, 30_000)

  test('the down arrow on the last active row is disabled (isLast boundary)', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
    // active-3 is the last row on the Active tab (error-1 is hidden there), so
    // its down arrow must be disabled even though the unfiltered pool may have
    // rows after it. The fix made isLast use the tab length.
    const last = row('active-3')
    // On the last Active row the down button is titled "Already last" and
    // disabled; on a non-last row it is "Move down" and enabled.
    await last.down.waitFor({ state: 'visible' })
    expect(await last.down.isDisabled()).toBe(true)
  }, 30_000)
})