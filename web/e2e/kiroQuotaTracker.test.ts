import { afterAll, beforeAll, expect, test } from 'bun:test'

import { startDashboard, type Dashboard } from './harness'

const TIMEOUT = 30_000
let app: Dashboard

beforeAll(async () => {
  app = await startDashboard(20553)
  const { page, baseURL } = app
  for (const [provider, name, priority] of [
    ['deepseek', 'e2e-deepseek', 1],
    ['kiro', 'e2e-kiro-first', 2],
    ['kiro', 'e2e-kiro-second', 3],
  ] as const) {
    const response = await page.request.post(`${baseURL}/api/connections`, {
      data: {
        provider,
        name,
        priority,
        authType: 'oauth',
        ...(provider === 'kiro' && { providerSpecificData: { authMethod: 'builder-id', region: 'us-east-1' } }),
      },
    })
    expect(response.ok()).toBe(true)
    if (provider === 'kiro') {
      const { id } = (await response.json()) as { id: string }
      expect(id).toBeTruthy()
      await page.route(`**/api/usage/${id}`, (route) =>
        route.fulfill({
          json: {
            plan: 'KIRO FREE',
            quotas: { credit: { used: priority === 2 ? 0 : 12.5, total: 50, resetAt: '2027-01-01T00:00:00Z' } },
          },
        }),
      )
    }
  }
  await page.addInitScript(() => localStorage.setItem('quotaAutoRefresh', 'false'))
}, TIMEOUT)

afterAll(async () => {
  await app?.stop()
})

test('loads Kiro credits when filtering providers and when opening the next account page', async () => {
  const { page, baseURL } = app
  await page.goto(`${baseURL}/dashboard/quota?provider=deepseek`)
  await page.getByText('e2e-deepseek', { exact: true }).waitFor()
  const pageSize = page.getByRole('spinbutton', { name: 'Custom accounts per page' })
  await pageSize.fill('1')
  await pageSize.press('Enter')

  await page.getByTitle('Filter quota providers').click()
  await page.getByRole('menu', { name: 'Filter quota providers' }).getByRole('button', { name: /Kiro AI/ }).click()

  for (const [name, usage] of [['e2e-kiro-first', '0 / 50'], ['e2e-kiro-second', '12.5 / 50']]) {
    const card = page.locator('div.rounded-\\[14px\\]').filter({ hasText: name }).last()
    await card.waitFor()
    const screenshotDir = process.env.E2E_SHOTS
    try {
      await card.getByText(usage, { exact: true }).waitFor({ timeout: 5000 })
      expect(await card.innerText()).toContain('credit')
    } finally {
      if (screenshotDir) await card.screenshot({ path: `${screenshotDir}/${name}.png` })
    }
    if (name === 'e2e-kiro-first') {
      await page.getByRole('button', { name: 'Next accounts page' }).click()
    }
  }
}, TIMEOUT)
