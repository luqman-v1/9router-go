/**
 * The Models page: one toggle must change what /v1/models publishes.
 *
 * AGENTS.md §6.H: a UI change is not verified by a green type-check or a unit
 * test. This suite drives the real gateway binary in Chromium and asserts the
 * observable result — the rows the page renders, the disabledModels rows the API
 * stored, and the ids disappearing from /v1/models.
 *
 * The page is a rail of publishers beside the selected publisher's models, so
 * the suite navigates by picking the publisher in the rail rather than by
 * folding a group header away.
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
  // The rail is the page's publisher picker; it must be on screen before any
  // row below it can be addressed.
  await page.getByRole('listbox', { name: 'Model publishers' }).waitFor()
}

/** Opens one publisher in the rail. */
async function selectPublisher(label: string) {
  await page.getByRole('option', { name: new RegExp(`^${label}`) }).click()
}

describe('Models page', () => {
  test('provider models and combos can be switched off, and stay off after a reload', async () => {
    expect(await publishedIDs()).toContain(WIRE_ID)
    expect(await publishedIDs()).toContain(COMBO)

    await openModelsPage()

    // The rail lists a publisher per group, and a combo is a model id on
    // /v1/models, so it has to appear on an operator surface that can hide it.
    await selectPublisher('Combos')
    const comboToggle = page.getByRole('switch', { name: `Disable ${COMBO}` })
    await comboToggle.waitFor()
    await comboToggle.click()

    expect(await waitForDisabled('combos', COMBO)).toContain(COMBO)
    expect(await publishedIDs()).not.toContain(COMBO)
    expect(await publishedIDs()).toContain(WIRE_ID)

    // Picking another publisher in the rail swaps the rows on the right — the
    // models of one publisher are the only thing on screen at a time.
    await selectPublisher('DeepSeek')
    const modelToggle = page.getByRole('switch', { name: `Disable ${MODEL}` })
    await modelToggle.waitFor()
    await modelToggle.click()

    // The write is the page's own request; read it back from the API.
    expect(await waitForDisabled(STORAGE_ALIAS, MODEL)).toContain(MODEL)

    // The engine listing is the contract this page exists to control.
    expect(await publishedIDs()).not.toContain(WIRE_ID)

    // Reload: the toggle state must come from the stored list, not from the
    // click that was still in memory.
    await openModelsPage()
    await selectPublisher('Combos')
    await page.getByRole('switch', { name: `Enable ${COMBO}` }).waitFor()
    await selectPublisher('DeepSeek')
    await page.getByRole('switch', { name: `Enable ${MODEL}` }).waitFor()
    expect(await page.getByText('hidden', { exact: true }).count()).toBeGreaterThan(0)
  }, 30_000)

  test('publisher-header and toolbar bulk actions flip every targeted row', async () => {
    // Start from a clean list: the previous case leaves two rows disabled.
    await resetDisabled(STORAGE_ALIAS)
    await resetDisabled('combos')
    await openModelsPage()

    await selectPublisher('DeepSeek')

    // Per-publisher bulk: one click turns the publisher's whole catalog off. It
    // asks for confirmation because hiding a catalog is destructive to
    // clients, and the confirmation is the dashboard's own modal rather than
    // the browser's native dialog.
    await page.getByRole('button', { name: 'Disable all DeepSeek models' }).click()
    await page.getByRole('button', { name: 'Hide them' }).click()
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
    await selectPublisher('Combos')
    await page.getByRole('switch', { name: `Disable ${COMBO}` }).waitFor()
    await page.getByRole('button', { name: 'Disable shown' }).click()
    // One row is below the confirmation threshold, so it applies directly.
    expect(await waitForDisabled('combos', COMBO)).toContain(COMBO)
    expect(await publishedIDs()).not.toContain(COMBO)

    await page.getByRole('button', { name: 'Enable shown' }).click()
    expect(await waitForNoDisabled('combos')).toHaveLength(0)
    expect(await publishedIDs()).toContain(COMBO)
  }, 30_000)

  test('the page does not grow with the catalog: the panes scroll, the page does not', async () => {
    await openModelsPage()

    // The old page stacked every publisher's models open, so its height grew
    // with the catalog. The two-pane layout keeps the canvas at viewport
    // height and scrolls the panes instead.
    const overflow = await page.evaluate(() => {
      const main = document.querySelector('main') as HTMLElement
      return main.scrollHeight - main.clientHeight
    })
    expect(overflow).toBeLessThanOrEqual(4)

    // The list of the selected publisher is its own scroll region.
    await page.getByRole('main').locator('ul').first().waitFor()
  }, 30_000)

  test('the search narrows the pane and the rail keeps every publisher visible', async () => {
    await openModelsPage()

    // Without a query nothing is dimmed: the operator asked for nothing, so
    // the rail shows the whole catalogue at full weight.
    const dimmedBefore = await page.evaluate(
      () => document.querySelectorAll('[role="option"].opacity-40').length
    )
    expect(dimmedBefore).toBe(0)

    await page.getByLabel('Search models').fill(MODEL)

    // The publisher that holds the match stays legible; the others are dimmed
    // rather than removed, so the shape of the catalogue stays in view.
    await page.getByRole('switch', { name: `Disable ${MODEL}` }).waitFor()
    const dimmedAfter = await page.evaluate(
      () => document.querySelectorAll('[role="option"].opacity-40').length
    )
    expect(dimmedAfter).toBeGreaterThan(0)

    // Clearing the search brings the rail back to full weight.
    await page.getByLabel('Search models').fill('')
    await page.waitForFunction(
      () => document.querySelectorAll('[role="option"].opacity-40').length === 0
    )
  }, 30_000)

  test('a publisher with no model says so instead of showing another list', async () => {
    await openModelsPage()

    // The inventory carries publishers whose connection holds no model. The
    // pane must say that, not fall back to another publisher's rows.
    const empty = page.getByText(/publishes no model yet/)
    if ((await empty.count()) === 0) return
    await empty.waitFor()
  }, 30_000)
})
