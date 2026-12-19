import fs from 'node:fs'
import path from 'node:path'

import { afterAll, beforeAll, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const TIMEOUT = 30_000
let app: Dashboard

/** Hits against the inactive connection's usage endpoint (module-scoped for test access). */
let offUsageHits = 0

/** Connection id for the inactive provider connection seeded with cached quota. */
const OFF_CONN_ID = 'e2e-off-quota-conn'

/** Optional element-scoped screenshots: set E2E_SHOTS to a directory. */
async function shot(page: Page, name: string): Promise<void> {
  const dir = process.env.E2E_SHOTS
  if (!dir) return
  fs.mkdirSync(dir, { recursive: true })
  const card = page
    .locator('div.rounded-\\[14px\\]')
    .filter({ hasText: 'e2e-off-quota' })
    .last()
  await card.screenshot({ path: path.join(dir, `${name}.png`) })
}

beforeAll(async () => {
  app = await startDashboard(20661)
  const { page, baseURL } = app

  // Seed localStorage with a cached quota reading for the off connection, as
  // it would survive a page reload while the connection stays off.
  await page.addInitScript((connId: string) => {
    const cache: Record<string, unknown> = {
      [connId]: {
        quotas: [
          { name: '5h', used: 10, total: 100, resetAt: '2027-01-01T00:00:00Z' },
          { name: 'daily', used: 30, total: 50, resetAt: '2026-12-19T00:00:00Z' },
        ],
        cachedAt: '2026-12-18T09:00:00Z',
      },
    }
    window.localStorage.setItem('quotaCacheData', JSON.stringify(cache))
  }, OFF_CONN_ID)

  // Create the connection (oauth, usage-eligible), then turn it off so it
  // never reads against the provider.
  const createResp = await page.request.post(`${baseURL}/api/connections`, {
    data: {
      id: OFF_CONN_ID,
      provider: 'claude',
      authType: 'oauth',
      name: 'e2e-off-quota',
      providerSpecificData: { authMethod: 'builder-id', region: 'us-east-1' },
      priority: 1,
    },
  })
  expect(createResp.ok()).toBe(true)

  const toggleResp = await page.request.put(`${baseURL}/api/connections/${OFF_CONN_ID}`, {
    data: { isActive: false },
  })
  expect(toggleResp.ok()).toBe(true)

  // Track whether the inactive connection's usage endpoint is ever hit.
  offUsageHits = 0
  await page.route(`**/api/usage/${OFF_CONN_ID}`, (route) => {
    offUsageHits++
    // Never fulfill — the page must not depend on a provider read for an off row.
    route.abort()
  })

  await page.goto(`${baseURL}/dashboard/quota?provider=claude`)
  await page.getByText('e2e-off-quota', { exact: true }).waitFor()
}, TIMEOUT)

afterAll(async () => {
  await app?.stop()
})

test('inactive connection renders cached quota rows and never reads provider usage', async () => {
  const { page } = app

  const card = page
    .locator('div.rounded-\\[14px\\]')
    .filter({ hasText: 'e2e-off-quota' })
    .last()
  await card.waitFor()

  await shot(page, 'offline-quota-cache-after')

  // Explicit Off state with last-checked age, not a loading spinner or error.
  await card.getByText(/Off · last checked/, { exact: false }).waitFor()

  // Cached quota rows must render (proving off branch reads quotaCache, not quotaData).
  await card.getByText('5h', { exact: true }).waitFor()
  await card.getByText('daily', { exact: true }).waitFor()

  // No GET /api/usage/{id} may have been sent for the off connection.
  expect(offUsageHits).toBe(0)
}, TIMEOUT)
