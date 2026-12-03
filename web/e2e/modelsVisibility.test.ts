/**
 * The Models page: one toggle must change what /v1/models publishes.
 *
 * AGENTS.md §6.H: a UI change is not verified by a green type-check or a unit
 * test. This suite drives the real gateway binary in Chromium and asserts the
 * observable result — the rows the page renders, the disabledModels rows the API
 * stored, and the ids disappearing from /v1/models.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20512
const PROVIDER = 'deepseek'
const STORAGE_ALIAS = 'ds'
const MODEL = 'deepseek-chat'
const WIRE_ID = `${STORAGE_ALIAS}/${MODEL}`
const COMBO = 'e2e-models-visibility-combo'

let app: Dashboard
let page: Page
let apiKey = ''

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page

  // A connection is what makes the provider publish at all, so the inventory
  // has something to toggle. The baseUrl is never dialled by this test.
  const conn = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: PROVIDER,
      name: 'e2e-models-visibility',
      apiKey: 'e2e-dummy-key',
      authType: 'apiKey',
      isActive: 1,
      data: { apiKey: 'e2e-dummy-key', baseUrl: 'http://127.0.0.1:9/chat/completions' },
    },
  })
  if (!conn.ok()) {
    throw new Error(`seed connection failed: ${conn.status()} ${await conn.text()}`)
  }

  // /v1/models publishes combo names as bare ids, and the Models page has to
  // offer them too. The leaf need not resolve for a listing test.
  const combo = await page.request.post(`${app.baseURL}/api/combos`, {
    data: { name: COMBO, kind: 'llm', models: [`${STORAGE_ALIAS}/deepseek-reasoner`], strategy: 'fallback' },
  })
  if (!combo.ok()) {
    throw new Error(`seed combo failed: ${combo.status()} ${await combo.text()}`)
  }

  const key = await page.request.post(`${app.baseURL}/api/keys`, {
    data: { name: 'e2e-models-visibility-key' },
  })
  if (!key.ok()) {
    throw new Error(`seed api key failed: ${key.status()} ${await key.text()}`)
  }
  const body = await key.json()
  apiKey = body.key ?? body.token ?? body.apiKey ?? ''
  if (!apiKey) throw new Error('seeded api key carried no token')
}, 120_000)

afterAll(async () => {
  await app?.stop()
})

async function publishedIDs(): Promise<string[]> {
  const res = await page.request.get(`${app.baseURL}/v1/models`, {
    headers: { Authorization: `Bearer ${apiKey}` },
  })
  if (!res.ok()) throw new Error(`GET /v1/models = ${res.status()}: ${await res.text()}`)
  const body = await res.json()
  return (body.data ?? []).map((m: { id: string }) => m.id)
}

/** Waits for the optimistic write to reach one disabledModels bucket. */
async function waitForBucket(
  bucket: string,
  done: (ids: string[]) => boolean
): Promise<string[]> {
  const deadline = Date.now() + 5_000
  let ids: string[] = []
  while (Date.now() < deadline) {
    const res = await page.request.get(`${app.baseURL}/api/models/disabled`)
    const map = (await res.json()) as Record<string, string[]>
    ids = map[bucket] ?? []
    if (done(ids)) return ids
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
  return ids
}

const waitForDisabled = (bucket: string, id: string) =>
  waitForBucket(bucket, (ids) => ids.includes(id))
const waitForNoDisabled = (bucket: string) => waitForBucket(bucket, (ids) => ids.length === 0)

async function resetDisabled(bucket: string) {
  const res = await page.request.put(
    `${app.baseURL}/api/models/disabled/${encodeURIComponent(bucket)}`,
    { data: [] }
  )
  if (!res.ok()) throw new Error(`reset ${bucket} failed: ${res.status()} ${await res.text()}`)
}

async function openModelsPage() {
  await page.goto(`${app.baseURL}/dashboard/models`)
  await page.getByRole('main').getByRole('heading', { name: 'Models', exact: true }).waitFor()
}

describe('Models page', () => {
  test('provider models and combos can be switched off, and stay off after a reload', async () => {
    expect(await publishedIDs()).toContain(WIRE_ID)
    expect(await publishedIDs()).toContain(COMBO)

    await openModelsPage()

    // The grouped list shows a Combos section beside the provider sections.
    // This is the regression the first version had: a combo is a model id on
    // /v1/models, but it appeared on no operator surface that could hide it.
    const combosHeader = page.getByRole('button', { name: 'Toggle Combos models', exact: true })
    await combosHeader.waitFor()
    const comboToggle = page.getByRole('switch', { name: `Disable ${COMBO}` })
    await comboToggle.waitFor()
    await comboToggle.click()

    expect(await waitForDisabled('combos', COMBO)).toContain(COMBO)
    expect(await publishedIDs()).not.toContain(COMBO)
    expect(await publishedIDs()).toContain(WIRE_ID)

    // Collapsing a provider folds its rows away, which is what keeps dozens of
    // providers usable on one page.
    const providerHeader = page.getByRole('button', { name: 'Toggle DeepSeek models' })
    const modelToggle = page.getByRole('switch', { name: `Disable ${MODEL}` })
    await modelToggle.waitFor()
    await providerHeader.click()
    await modelToggle.waitFor({ state: 'hidden' })
    await providerHeader.click()
    await modelToggle.waitFor()

    await modelToggle.click()

    // The write is the page's own request; read it back from the API.
    expect(await waitForDisabled(STORAGE_ALIAS, MODEL)).toContain(MODEL)

    // The engine listing is the contract this page exists to control.
    expect(await publishedIDs()).not.toContain(WIRE_ID)

    // Reload: the toggle state must come from the stored list, not from the
    // click that was still in memory.
    await openModelsPage()
    await page.getByRole('switch', { name: `Enable ${COMBO}` }).waitFor()
    await page.getByRole('switch', { name: `Enable ${MODEL}` }).waitFor()
    expect(await page.getByText('hidden', { exact: true }).count()).toBeGreaterThan(1)
  }, 30_000)

  test('provider-header and toolbar bulk actions flip every targeted row', async () => {
    // Start from a clean list: the previous case leaves two rows disabled.
    await resetDisabled(STORAGE_ALIAS)
    await resetDisabled('combos')
    await openModelsPage()

    // Per-provider bulk: one click turns the provider's whole catalog off. It
    // asks for confirmation because hiding a catalog is destructive to clients.
    page.once('dialog', (dialog) => dialog.accept())
    await page.getByRole('button', { name: 'Disable all DeepSeek models' }).click()
    const disabled = await waitForDisabled(STORAGE_ALIAS, MODEL)
    expect(disabled.length).toBeGreaterThan(1)
    expect(await publishedIDs()).not.toContain(WIRE_ID)

    // ...and the enable direction restores it.
    await page.getByRole('button', { name: 'Enable all DeepSeek models' }).click()
    expect(await waitForNoDisabled(STORAGE_ALIAS)).toHaveLength(0)
    expect(await publishedIDs()).toContain(WIRE_ID)

    // Toolbar bulk acts on the rows the search shows, so a named provider or
    // combo can be flipped without exposing unrelated providers.
    await page.getByLabel('Search models').fill(COMBO)
    await page.getByRole('switch', { name: `Disable ${COMBO}` }).waitFor()
    await page.getByRole('button', { name: 'Disable shown' }).click()
    expect(await waitForDisabled('combos', COMBO)).toContain(COMBO)
    expect(await publishedIDs()).not.toContain(COMBO)

    await page.getByRole('button', { name: 'Enable shown' }).click()
    expect(await waitForNoDisabled('combos')).toHaveLength(0)
    expect(await publishedIDs()).toContain(COMBO)
  }, 30_000)
})
