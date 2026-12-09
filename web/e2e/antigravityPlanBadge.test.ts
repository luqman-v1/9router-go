/**
 * The Antigravity tier badge in the quota tracker's card header.
 *
 * `loadCodeAssist` names every account "Antigravity", paid or not, so the tier
 * comes from `paidTier` and the card must show that. Where the provider reports
 * no paid tier and a free current tier, Free and Plus share baseline quotas and
 * the response cannot separate them: the badge says `Free/Plus` and carries the
 * explanation. `/api/usage/<id>` is intercepted because the tier is a
 * third-party read a fixture database cannot answer — the same seam the Codex
 * badge test uses, and the only one that renders the real card.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20503
const SLOW = 30_000

/** The copy the spec pins for the ambiguous Free/Plus badge. */
const AMBIGUOUS_TIP = 'Antigravity reports Free or Plus; this response does not distinguish them.'

let app: Dashboard
let page: Page
/** The usage payload the stubbed endpoint answers with; a test may change it. */
let usageBody: Record<string, unknown> = {}

/**
 * Optional element-scoped evidence: set E2E_SHOTS to a directory to keep the
 * card image, which is what the PR attaches.
 */
async function shot(name: string): Promise<void> {
  const dir = process.env.E2E_SHOTS
  if (!dir) return
  await page
    .locator('[data-plan-badge]')
    .first()
    .locator('xpath=ancestor::div[contains(@class,"rounded-[14px]")][1]')
    .screenshot({ path: `${dir}/${name}.png` })
}

/** Seeds one connection through the logged-in session and returns its id. */
async function seed(page: Page, baseURL: string, provider: string, name: string): Promise<string> {
  const res = await page.request.post(`${baseURL}/api/connections`, {
    data: { provider, authType: 'oauth', name, providerSpecificData: { authMethod: 'oauth' } },
  })
  if (!res.ok()) throw new Error(`seed ${provider}: ${res.status()} ${await res.text()}`)
  const body = (await res.json()) as { id?: string; connection?: { id?: string } }
  return body.id ?? body.connection?.id ?? ''
}

/** The account name the badge is drawn under, so a case can find its own card. */
const ACCOUNT = 'e2e-antigravity'

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await seed(page, app.baseURL, 'antigravity', ACCOUNT)

  await page.route('**/api/usage/*', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ quotas: {}, ...usageBody }),
    }),
  )
  await page.goto(`${app.baseURL}/dashboard/quota`)
}, SLOW)

afterAll(async () => {
  await app.stop()
})

/**
 * Expands every collapsed provider section. Only the first group starts open,
 * and which group that is depends on the sort, so a test that assumed the
 * Antigravity card was on screen would pass or fail on row order.
 *
 * Scoped to `section >` on purpose: the sidebar's own disclosure buttons also
 * carry aria-expanded, and clicking the first of those navigates away.
 */
async function expandGroups(): Promise<void> {
  await page.locator('section > button[aria-expanded]').first().waitFor({ timeout: SLOW })
  const collapsed = page.locator('section > button[aria-expanded="false"]')
  for (let i = 0, n = await collapsed.count(); i < n; i++) await collapsed.first().click()
}

/** The plan badge inside the Antigravity card. */
function badge() {
  return page
    .locator('div.rounded-\\[14px\\]')
    .filter({ hasText: ACCOUNT })
    .locator('[data-plan-badge]')
}

/** Reloads the tracker with a new stubbed payload and waits for the badge. */
async function show(plan: string, planAmbiguous: boolean): Promise<void> {
  usageBody = { plan, planAmbiguous }
  await page.reload()
  await expandGroups()
  await badge().waitFor({ timeout: SLOW })
}

describe('antigravity plan badge', () => {
  // The generic currentTier name used to reach the screen for every account;
  // a verified paid id must name the seat instead.
  test('names a verified paid tier', async () => {
    await show('Pro', false)
    const text = await badge().innerText()
    expect(text).toContain('Pro')
    expect(text).not.toContain('Antigravity')
    await shot('antigravity-plan-pro')
  }, SLOW)

  test('keeps Ultra Lite distinct from Ultra', async () => {
    await show('Ultra Lite', false)
    const text = await badge().innerText()
    expect(text).toContain('Ultra Lite')
    // "Ultra Lite" contains "Ultra", so the collapse shows up as a badge that
    // is exactly "Ultra" with no "Lite" beside it.
    expect(text).not.toBe('Ultra')
  }, SLOW)

  // Free and Plus share baseline quotas, so the provider's answer cannot
  // separate them and the badge must say so rather than pick one.
  test('shows Free/Plus with the explanation a keyboard can reach', async () => {
    await show('Free/Plus', true)
    const badgeEl = badge()
    const text = await badgeEl.innerText()
    expect(text).toContain('Free/Plus')

    // Hover-only copy is unreachable without a pointer, so the explanation is
    // in the accessibility tree and the badge is focusable.
    const trigger = badgeEl.locator('[data-plan-ambiguous]')
    expect(await trigger.getAttribute('aria-describedby')).toBeTruthy()
    const describedBy = await trigger.getAttribute('aria-describedby')
    const tip = page.locator(`#${describedBy}`)
    expect(await tip.innerText()).toBe(AMBIGUOUS_TIP)

    // The trigger is a real button, so Tab reaches it without a pointer.
    expect(await trigger.evaluate((el) => el.tagName)).toBe('BUTTON')
    await trigger.focus()
    expect(await trigger.evaluate((el) => el === document.activeElement)).toBe(true)
    await shot('antigravity-plan-free-plus')
  }, SLOW)

  // The tier read can fail while the badge still has a label: the explanation
  // must not vanish with the quota rows.
  test('keeps the explanation when the quota read reports an error', async () => {
    usageBody = { plan: 'Free/Plus', planAmbiguous: true, message: 'Antigravity quota API access forbidden. Chat may still work.' }
    await page.reload()
    await expandGroups()
    await badge().waitFor({ timeout: SLOW })
    const trigger = badge().locator('[data-plan-ambiguous]')
    expect(await trigger.count()).toBe(1)
    const describedBy = await trigger.getAttribute('aria-describedby')
    expect(await page.locator(`#${describedBy}`).innerText()).toBe(AMBIGUOUS_TIP)
  }, SLOW)

  test('draws no explanation when the tier is unambiguous', async () => {
    await show('Pro', false)
    expect(await badge().locator('[data-plan-ambiguous]').count()).toBe(0)
  }, SLOW)
})