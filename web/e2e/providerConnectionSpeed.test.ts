/**
 * Provider connection lists with hundreds of rows: bulk API-key import, single
 * and group on/off switches. The assertions are on the requests the browser
 * sends and on what the operator sees, because the regression was a flood of
 * per-row requests that no unit test of a helper could show.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page, Request } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const SLOW = 60_000
const PROVIDERS = ['tokenharbor', 'groq']

let app: Dashboard
let page: Page

async function seed(provider: string, count: number, active: boolean): Promise<void> {
  const res = await page.request.post(`${app.baseURL}/api/connections/bulk`, {
    data: {
      connections: Array.from({ length: count }, (_, i) => ({
        provider,
        name: `${provider}-${i + 1}`,
        apiKey: `sk-e2e-${provider}-${i + 1}`,
        testStatus: 'unknown',
      })),
    },
  })
  expect(res.ok()).toBe(true)
  if (active) return
  const list = (await (await page.request.get(`${app.baseURL}/api/connections`)).json()) as {
    connections?: { id: string; provider: string }[]
  } | { id: string; provider: string }[]
  const rows = Array.isArray(list) ? list : (list.connections ?? [])
  for (const row of rows.filter((r) => r.provider === provider)) {
    await page.request.put(`${app.baseURL}/api/connections/${row.id}`, { data: { isActive: 0 } })
  }
}

function writes(): { urls: string[]; stop: () => void } {
  const urls: string[] = []
  const onRequest = (r: Request) => {
    if (r.url().includes('/api/connections') && r.method() !== 'GET') urls.push(`${r.method()} ${new URL(r.url()).pathname}`)
  }
  page.on('request', onRequest)
  return { urls, stop: () => page.off('request', onRequest) }
}

beforeAll(async () => {
  app = await startDashboard(20475)
  page = app.page
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe.each(PROVIDERS)('%s connections', (provider) => {
  test('bulk add sends one request per 100 keys and marks the rows unverified', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${provider}`)
    await page.getByRole('button', { name: /Add Connection|^Add$/ }).first().click()
    await page.getByRole('button', { name: 'Bulk Add' }).click()
    const seen = writes()
    await page
      .getByLabel('Keys to import')
      .fill(Array.from({ length: 120 }, (_, i) => `bulk-${i + 1}|sk-bulk-${provider}-${i + 1}`).join('\n'))
    await page.getByRole('button', { name: 'Add All Keys' }).click()
    await page.getByText('120 added. 0 failed.').waitFor()
    seen.stop()
    expect(seen.urls.filter((u) => u === 'POST /api/connections/bulk')).toHaveLength(2)
    expect(seen.urls.filter((u) => u === 'POST /api/connections')).toHaveLength(0)
    await page.getByRole('button', { name: 'Done' }).click()
    await page.getByText('unverified').first().waitFor()
  }, SLOW)

  test('one switch writes once and the group off switch writes only the rows that are on', async () => {
    await seed(provider, 5, false)
    await page.goto(`${app.baseURL}/dashboard/providers/${provider}`)
    const toggles = page.getByRole('switch', { name: 'Toggle connection active' })
    await toggles.first().waitFor()

    const single = writes()
    const before = await toggles.first().getAttribute('aria-checked')
    await toggles.first().click()
    await page.waitForFunction(
      (was) => document.querySelector('[aria-label="Toggle connection active"]')?.getAttribute('aria-checked') !== was,
      before,
    )
    await page.waitForTimeout(500)
    single.stop()
    expect(single.urls.filter((u) => u.startsWith('PUT '))).toHaveLength(1)

    const checked = await page.locator('[aria-label="Toggle connection active"][aria-checked="true"]').count()
    const group = writes()
    await page.locator('button[role="switch"][title$="all connections for this provider"]').click()
    await page.waitForFunction(
      (n) => document.querySelectorAll('[aria-label="Toggle connection active"][aria-checked="true"]').length === n,
      0,
    )
    await page.waitForTimeout(500)
    group.stop()
    expect(group.urls.filter((u) => u.startsWith('PUT '))).toHaveLength(checked)
  }, SLOW)
})
