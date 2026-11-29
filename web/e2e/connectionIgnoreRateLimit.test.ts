/**
 * The per-connection "Ignore rate limit" toggle must round-trip through the
 * real dashboard.
 *
 * The flag (`data.ignoreRateLimit`) keeps a connection serving while its
 * account-scoped rate-limit cooldown is active. The unit tests cover the
 * backend merge semantics, and `bun test src` covers the modal's submit
 * payload shape — but neither renders the component, so a wiring typo in
 * either modal (a state variable never sent, a seeded value never read back)
 * ships silently (§6.H.1: a new form control whose value is submitted to the
 * API needs a live test).
 *
 * The contract pinned here: the Edit modal's checkbox reflects the stored
 * value, checking it and saving writes `ignoreRateLimit: true` to the row the
 * server returns, unchecking it removes the flag, and the value survives a
 * reload (so it comes from the server, not from client state).
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20453

/** A key-auth provider: the Edit modal opens without an OAuth dance. */
const PROVIDER_ID = 'deepseek'
/** A second key-auth provider with no rows, so the Add modal's empty state renders. */
const PROVIDER_ID_EMPTY = 'cohere'
const CONNECTION_NAME = 'rl-e2e'
/** A second row, so the add-modal test does not collide with the edit test. */
const CONNECTION_NAME_ADDED = 'rl-e2e-added'

let app: Dashboard
let page: Page

/**
 * Polls the server's connection list for one row. The modal closes as soon as
 * the create/update POST resolves, which is not the same instant the list
 * endpoint reflects it, so the assertions wait for the row rather than reading
 * a snapshot that can be one millisecond stale.
 */
async function waitForRow(
  provider: string,
  name: string,
  timeoutMs = 10_000,
): Promise<{ ignoreRateLimit?: unknown }> {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const res = await page.request.get(`${app.baseURL}/api/connections`)
    if (!res.ok()) throw new Error(`GET /api/connections = ${res.status()}`)
    const rows = (await res.json()) as { provider: string; name: string | null; ignoreRateLimit?: unknown }[]
    const row = rows.find((r) => r.provider === provider && r.name === name)
    if (row) return row
    if (Date.now() > deadline) throw new Error(`row ${provider}/${name} not returned by the server`)
    await page.waitForTimeout(150)
  }
}

/** Opens the provider page and the Edit modal for the seeded connection. */
async function openEditModal(): Promise<void> {
  await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
  await page.getByRole('button', { name: 'Actions for this connection' }).first().waitFor({ state: 'visible' })
  await page.getByRole('button', { name: 'Actions for this connection' }).first().click()
  await page.getByRole('menuitem', { name: 'Edit' }).click()
  // The modal carries no dialog role; its Save button is the stable anchor.
  await page.getByRole('button', { name: 'Save' }).waitFor({ state: 'visible' })
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page

  // Seeded through the same API the dashboard saves with, so the row exists
  // in the state an operator sees after adding a connection.
  const created = await page.request.post(`${app.baseURL}/api/connections`, {
    data: { provider: PROVIDER_ID, authType: 'apikey', name: CONNECTION_NAME, apiKey: 'sk-e2e-not-a-real-key' },
  })
  expect(created.ok()).toBe(true)
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('per-connection ignore-rate-limit toggle', () => {
  /**
   * The Add modal probes the key before saving (`/api/providers/validate`);
   * the "not supported" answer is the honest one for a fake key and keeps the
   * suite off the real provider host.
   */
  function interceptProviderProbe(): void {
    page.route('**/api/providers/validate', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ supported: false }),
      }),
    )
  }

  test('a connection added with the toggle on carries the flag', async () => {
    interceptProviderProbe()

    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID_EMPTY}`)
    await page.getByRole('button', { name: 'Add Connection' }).first().click()

    await page.locator('#connName').fill(CONNECTION_NAME_ADDED)
    await page.locator('#connApiKey').fill('sk-e2e-not-a-real-key')
    // The add modal's copy of the same control: the wiring here is a separate
    // state variable in a separate submit path.
    await page.getByRole('checkbox', { name: 'Ignore rate limit' }).click()
    await page.getByRole('button', { name: 'Save' }).click()
    await page.getByRole('button', { name: 'Save' }).waitFor({ state: 'hidden' })

    const row = await waitForRow(PROVIDER_ID_EMPTY, CONNECTION_NAME_ADDED)
    expect(row.ignoreRateLimit).toBe(true)
  }, 120_000)

  test('the checkbox round-trips through the server and survives a reload', async () => {
    const toggle = () => page.getByRole('checkbox', { name: 'Ignore rate limit' })

    await openEditModal()
    // The row was seeded without the flag, so the control starts unchecked —
    // this half fails if the modal reads the flag from anywhere but the row.
    await expect(toggle().isChecked()).resolves.toBe(false)

    await toggle().click()
    await expect(toggle().isChecked()).resolves.toBe(true)
    await page.getByRole('button', { name: 'Save' }).click()
    await page.getByRole('button', { name: 'Save' }).waitFor({ state: 'hidden' })

    // The value reached the server, not just the client state.
    expect((await waitForRow(PROVIDER_ID, CONNECTION_NAME)).ignoreRateLimit).toBe(true)

    // And it comes back from the server: a reload drops every piece of
    // client state before the modal is opened again.
    await page.reload()
    await page.getByRole('button', { name: 'Actions for this connection' }).first().waitFor({ state: 'visible' })
    await openEditModal()
    await expect(toggle().isChecked()).resolves.toBe(true)

    await toggle().click()
    await expect(toggle().isChecked()).resolves.toBe(false)
    await page.getByRole('button', { name: 'Save' }).click()
    await page.getByRole('button', { name: 'Save' }).waitFor({ state: 'hidden' })

    // Turning it off removes the flag: an omitted field means "no flag".
    expect((await waitForRow(PROVIDER_ID, CONNECTION_NAME)).ignoreRateLimit).toBeFalsy()
  }, 120_000)
})