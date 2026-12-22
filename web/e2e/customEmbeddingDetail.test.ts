/**
 * Custom embedding providers must open their detail panel like builtin ones (#3017).
 *
 * Reproduction from the issue: add a custom embedding under
 * /dashboard/media-providers/embedding, click its card — nothing happens. The
 * custom cards wire the same onSelect the builtin cards use, so the break is
 * somewhere between the click and the detail render; this spec pins whichever
 * seam it is, against the real dashboard.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20466
const NODE_NAME = 'sumopod-e2e'

let app: Dashboard
let page: Page
const consoleErrors: string[] = []

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  page.on('console', (msg) => {
    if (msg.type() === 'error') consoleErrors.push(msg.text())
  })
  page.on('pageerror', (err) => consoleErrors.push(String(err)))
  const res = await page.request.post(`${app.baseURL}/api/provider-nodes`, {
    data: { name: NODE_NAME, prefix: NODE_NAME, baseUrl: 'http://127.0.0.1:9', type: 'custom-embedding' },
  })
  expect(res.ok()).toBe(true)
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('custom embedding provider detail', () => {
  test('clicking the custom card opens the detail panel', async () => {
    await page.goto(`${app.baseURL}/dashboard/media-providers/embedding`)

    const card = page.locator('a').filter({ hasText: NODE_NAME }).first()
    await card.waitFor({ state: 'visible', timeout: 15_000 })
    await card.click()

    // The detail header carries the back affordance; the list view never does.
    try {
      await page.getByText('arrow_back').first().waitFor({ state: 'visible', timeout: 10_000 })
    } catch (err) {
      console.log('PAGE ERRORS:', JSON.stringify(consoleErrors, null, 1).slice(0, 3000))
      console.log('URL:', page.url())
      const addBtn = await page.getByText('Add Custom Embedding').count()
      console.log('ADD-BTN-STILL-VISIBLE:', addBtn)
      throw err
    }
    expect(consoleErrors).toEqual([])
  }, 30_000)
})
