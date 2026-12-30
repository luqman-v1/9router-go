/**
 * The Edit model dialog lets the operator rename a custom model's ID.
 * Read back through the served API: the new id is stored, the old one is gone.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { parseCustomModelsResponse } from '../src/lib/customModels'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20472
const OLD_ID = 'vendor/e2e-rename-old:free'
const NEW_ID = 'vendor/e2e-rename-new:free'

let app: Dashboard
let page: Page

async function storedIds(): Promise<string[]> {
  const res = await page.request.get(`${app.baseURL}/api/models/custom`)
  const rows = parseCustomModelsResponse(await res.json()) as Record<string, unknown>[]
  return rows.filter((m) => m.providerAlias === 'openrouter').map((m) => m.id as string)
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  const seeded = await page.request.post(`${app.baseURL}/api/models/custom`, {
    data: {
      key: `openrouter|${OLD_ID}|llm`,
      value: { providerAlias: 'openrouter', id: OLD_ID, type: 'llm', name: 'Rename Me' },
    },
  })
  expect(seeded.ok()).toBe(true)
  await page.goto(`${app.baseURL}/dashboard/providers/openrouter`)
}, 90_000)

afterAll(async () => {
  await app.stop()
})

describe('custom model rename', () => {
  test('renaming the Model ID persists the new id and drops the old one', async () => {
    await page.getByTitle('Edit model').first().click()
    await page.locator('#add-custom-model-id').fill(NEW_ID)
    await page.getByRole('button', { name: /^Save$/ }).click()
    await page.getByText('Edit Model').waitFor({ state: 'hidden' })
    const ids = await storedIds()
    expect(ids).toContain(NEW_ID)
    expect(ids).not.toContain(OLD_ID)
    await page.getByText(NEW_ID).first().waitFor({ timeout: 15_000 })
    expect(await page.getByText(OLD_ID).count()).toBe(0)
  }, 60_000)
})
