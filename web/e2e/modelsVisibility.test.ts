/**
 * The Models page: one toggle must change what /v1/models publishes.
 *
 * AGENTS.md §6.H: a UI change is not verified by a green type-check or a unit
 * test. This suite drives the real gateway binary in Chromium and asserts the
 * observable result — the row the page renders, the disabledModels row the API
 * stored, and the id disappearing from /v1/models.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20512
const PROVIDER = 'deepseek'
const STORAGE_ALIAS = 'ds'
const MODEL = 'deepseek-chat'
const WIRE_ID = `${STORAGE_ALIAS}/${MODEL}`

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

/** Waits for the optimistic write to reach the stored list. */
async function waitForDisabled(): Promise<string[]> {
  const deadline = Date.now() + 5_000
  let ids: string[] = []
  while (Date.now() < deadline) {
    const res = await page.request.get(`${app.baseURL}/api/models/disabled`)
    const map = (await res.json()) as Record<string, string[]>
    ids = map[STORAGE_ALIAS] ?? []
    if (ids.includes(MODEL)) return ids
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
  return ids
}

describe('Models page', () => {
  test('a switched-off model leaves /v1/models and stays off after a reload', async () => {
    expect(await publishedIDs()).toContain(WIRE_ID)

    await page.goto(`${app.baseURL}/dashboard/models`)
    await page.getByRole('main').getByRole('heading', { name: 'Models', exact: true }).waitFor()

    // The provider rail lists the connected provider, and the model list is
    // scoped to it. deepseek is the only active connection, so it is selected.
    await page.getByRole('button', { name: /DeepSeek/ }).click()
    const toggle = page.getByRole('switch', { name: `Disable ${MODEL}` })
    await toggle.waitFor()
    await toggle.click()

    // The write is the page's own request; read it back from the API.
    expect(await waitForDisabled()).toContain(MODEL)

    // The engine listing is the contract this page exists to control.
    expect(await publishedIDs()).not.toContain(WIRE_ID)

    // Reload: the toggle state must come from the stored list, not from the
    // click that was still in memory.
    await page.reload()
    await page.getByRole('main').getByRole('heading', { name: 'Models', exact: true }).waitFor()
    await page.getByRole('button', { name: /DeepSeek/ }).click()
    await page.getByRole('switch', { name: `Enable ${MODEL}` }).waitFor()
    expect(await page.getByText('off', { exact: true }).count()).toBeGreaterThan(0)
  })
})
