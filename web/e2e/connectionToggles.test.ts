/**
 * Optimistic connection toggles (#3162): one switch writes once, and the
 * provider group switch writes only the rows whose state differs. Asserted
 * on the requests the browser sends, because a prop-forwarding break across
 * App → ConnectionsView → ProviderDetailView → ProviderConnectionsCard is
 * invisible to the helper unit tests.
 */
import { afterAll, beforeAll, expect, test } from 'bun:test'
import type { Page, Request } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const SLOW = 60_000
const PROVIDER = 'deepseek'

let app: Dashboard
let page: Page

function puts(): { urls: string[]; stop: () => void } {
  const urls: string[] = []
  const onRequest = (r: Request) => {
    if (r.method() === 'PUT' && r.url().includes('/api/connections/')) urls.push(new URL(r.url()).pathname)
  }
  page.on('request', onRequest)
  return { urls, stop: () => page.off('request', onRequest) }
}

async function waitForPuts(seen: { urls: string[] }, count: number): Promise<void> {
  const deadline = Date.now() + 15_000
  while (seen.urls.length < count && Date.now() < deadline) await page.waitForTimeout(100)
  // A short settle window so an unexpected extra write is counted too.
  await page.waitForTimeout(300)
}

beforeAll(async () => {
  app = await startDashboard(20591)
  page = app.page
  for (let i = 1; i <= 3; i++) {
    const res = await page.request.post(`${app.baseURL}/api/connections`, {
      data: { provider: PROVIDER, authType: 'apikey', name: `toggle-${i}`, apiKey: `sk-toggle-${i}`, testStatus: 'active' },
    })
    expect(res.ok()).toBe(true)
  }
}, SLOW)

afterAll(async () => {
  await app?.stop()
})

test('one switch writes once and the group off switch writes only rows that are on', async () => {
  await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER}`)
  const toggles = page.getByRole('switch', { name: 'Toggle connection active' })
  await toggles.first().waitFor()
  expect(await page.locator('[aria-label="Toggle connection active"][aria-checked="true"]').count()).toBe(3)

  const single = puts()
  await toggles.first().click()
  await page.waitForFunction(
    () => document.querySelector('[aria-label="Toggle connection active"]')?.getAttribute('aria-checked') === 'false',
  )
  await waitForPuts(single, 1)
  single.stop()
  expect(single.urls).toHaveLength(1)

  const group = puts()
  await page.locator('button[role="switch"][title$="all connections for this provider"]').click()
  await page.waitForFunction(
    () => document.querySelectorAll('[aria-label="Toggle connection active"][aria-checked="true"]').length === 0,
  )
  await waitForPuts(group, 2)
  group.stop()
  expect(group.urls).toHaveLength(2)
}, SLOW)
