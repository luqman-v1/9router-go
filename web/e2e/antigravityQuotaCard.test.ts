/**
 * The Antigravity card in the quota tracker: the reported plan badge, and a
 * window with no reset timestamp reading "Reset time unknown".
 *
 * A fixture database cannot answer `/api/usage/<id>` for Antigravity — the tier
 * comes from a Google RPC — so the payload is stubbed. That keeps the test about
 * what the card renders rather than about how a live Google seat happens to be
 * seated, which is the layer the unit tests on `planLabel` and `parseQuotaData`
 * cannot reach: they assert helpers and never render the card.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20505
const SLOW = 30_000

let app: Dashboard
let page: Page
/** The tier the stubbed Antigravity payload reports; a test may change it. */
let antigravityPlan: string | null = 'Ultra'

/** Optional element-scoped evidence: set E2E_SHOTS to keep the card image. */
async function shot(name: string): Promise<void> {
  const dir = process.env.E2E_SHOTS
  if (!dir) return
  await page
    .locator('[data-plan-badge]')
    .first()
    .locator('xpath=ancestor::div[contains(@class,"rounded-[14px]")][1]')
    .screenshot({ path: `${dir}/${name}.png` })
}

/** Seeds one connection through the logged-in session. */
async function seed(page: Page, baseURL: string, provider: string, name: string): Promise<string> {
  const res = await page.request.post(`${baseURL}/api/connections`, {
    data: { provider, authType: 'oauth', name, providerSpecificData: { authMethod: 'oauth' } },
  })
  if (!res.ok()) throw new Error(`seed ${provider}: ${res.status()} ${await res.text()}`)
  const body = (await res.json()) as { id?: string; connection?: { id?: string } }
  return body.id ?? body.connection?.id ?? ''
}
/**
 * The card whose account name is `name`.
 *
 * `filter({ hasText })` also matches every ancestor containing the name, so the
 * deepest match is the card itself — the account name is a paragraph, not the
 * card's heading, which holds the provider label.
 */
function cardFor(name: string) {
  return page.locator('div.rounded-\\[14px\\]').filter({ hasText: name }).last()
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  const antigravityId = await seed(page, app.baseURL, 'antigravity', 'e2e-antigravity')

  await page.route('**/api/usage/*', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        plan: antigravityPlan,
        quotas: {
          // The 5h window carries a reset time; the weekly one does not, which
          // is the case that used to render as "N/A".
          gemini_session: {
            displayName: 'Gemini (5h)',
            used: 1,
            total: 10,
            remainingPercentage: 90,
            resetAt: '2026-11-26T12:00:00Z',
          },
          gemini_weekly: {
            displayName: 'Gemini (Weekly)',
            used: 4,
            total: 100,
            remainingPercentage: 96,
            resetAt: null,
          },
        },
      }),
    }),
  )
  void antigravityId
  await page.goto(`${app.baseURL}/dashboard/quota`)
}, SLOW)

afterAll(async () => {
  await app.stop()
})

/**
 * Expands every collapsed provider section. Only the first group starts open,
 * and which group that is depends on the sort, so a test that assumed the
 * Antigravity card was on screen would pass or fail on row order instead.
 */
async function expandGroups(): Promise<void> {
  await page.locator('section > button[aria-expanded]').first().waitFor({ timeout: SLOW })
  const collapsed = page.locator('section > button[aria-expanded="false"]')
  for (let i = 0, n = await collapsed.count(); i < n; i++) await collapsed.first().click()
}

describe('antigravity quota card', () => {
  test('draws the reported plan as a badge', async () => {
    await expandGroups()
    const badge = cardFor('e2e-antigravity').locator('[data-plan-badge]')
    await badge.waitFor({ timeout: SLOW })
    expect(await badge.innerText()).toContain('Ultra')
    await shot('antigravity-plan-badge')
  }, SLOW)

  // A missing timestamp must read as missing. "N/A" claimed the window had no
  // reset at all, and the row beside it still reported 96% remaining.
  test('says the reset time is unknown when the provider sends none', async () => {
    await expandGroups()
    const card = cardFor('e2e-antigravity')
    await card.getByText('Reset time unknown').first().waitFor({ timeout: SLOW })
    expect(await card.innerText()).toContain('96%')
    expect(await card.innerText()).not.toContain('N/A')
  }, SLOW)

  // No tier reported, no badge drawn — never a placeholder tier.
  test('draws no badge when the provider reports no plan', async () => {
    antigravityPlan = null
    await page.reload()
    await expandGroups()
    await cardFor('e2e-antigravity').getByText('Reset time unknown').first().waitFor({ timeout: SLOW })
    expect(await cardFor('e2e-antigravity').locator('[data-plan-badge]').count()).toBe(0)
  }, SLOW)
})