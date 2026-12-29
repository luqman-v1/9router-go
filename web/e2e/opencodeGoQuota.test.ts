import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20589
const SLOW = 30_000
const CONNECTION = 'e2e-opencode-go-quota'
let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  const created = await page.request.post(`${app.baseURL}/api/connections`, {
    data: { provider: 'opencode-go', authType: 'apikey', name: CONNECTION, apiKey: 'sk-e2e-opencode-go' },
  })
  if (!created.ok()) throw new Error(`seed OpenCode Go: ${created.status()} ${await created.text()}`)
  await page.route('**/api/usage/*', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        plan: 'OpenCode Go',
        quotas: {
          Rolling: { used: 12.5, total: 100, remaining: 87.5, remainingPercentage: 87.5, resetAt: '2026-12-25T05:00:00Z' },
          Weekly: { used: 40, total: 100, remaining: 60, remainingPercentage: 60, resetAt: '2026-12-28T00:00:00Z' },
          Monthly: { used: 7, total: 100, remaining: 93, remainingPercentage: 93, resetAt: '2027-01-01T00:00:00Z' },
        },
      }),
    }),
  )
  await page.goto(`${app.baseURL}/dashboard/quota`)
  await page.locator('section button[aria-expanded]').first().waitFor({ timeout: SLOW })
}, SLOW)

afterAll(async () => { if (app) await app.stop() })

async function expandGroups(): Promise<void> {
  const collapsed = page.locator('section button[aria-expanded="false"]')
  for (let i = 0, count = await collapsed.count(); i < count; i++) await collapsed.first().click()
}

function cardForConnection() {
  return page.locator('div.rounded-\\[14px\\]').filter({ hasText: CONNECTION }).last()
}

describe('OpenCode Go quota', () => {
  test('renders rolling, weekly and monthly windows for an API-key connection', async () => {
    await expandGroups()
    const card = cardForConnection()
    await card.getByText('Rolling', { exact: true }).waitFor({ timeout: SLOW })
    expect(await card.innerText()).toContain('88%')
    expect(await card.innerText()).toContain('Weekly')
    expect(await card.innerText()).toContain('Monthly')
  }, SLOW)
})
