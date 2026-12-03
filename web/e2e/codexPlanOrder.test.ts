/**
 * Codex plan order controls, driven through the real dashboard.
 *
 * The feature is an operator opt-in with a typed settings contract
 * (internal/db/settings.go, internal/handlers/chat/codex_plan_order.go), so the
 * two things a green type-check cannot prove are pinned here: the tier list
 * survives a reload (it really round-trips through the settings row) and the
 * display-only plan badge renders for a known tier and stays absent for an
 * unknown one (AGENTS.md §6.H).
 *
 * The "before" state is `main`: neither the toggle nor the badge exists there,
 * so the locators below fail on base and pass with the change.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20486

let app: Dashboard
let page: Page

/** The settings card body, used to scope the toggle's own row. */
function planOrderCard(target: Page) {
  return target.getByRole('button', { name: 'Save Changes' }).first()
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await page.goto(`${app.baseURL}/dashboard/profile`)
}, 120_000)

afterAll(async () => {
  await app.stop()
})

/** The Codex plan order switch: Toggle.svelte renders role="switch". */
function planOrderSwitch(target: Page) {
  return target.getByRole('switch', { name: 'Codex plan order', exact: true })
}

/** Turns the toggle on, which is what reveals the tier list input. */
async function enablePlanOrder(target: Page) {
  await planOrderSwitch(target).click()
  await target.locator('#codex-plan-order-tiers').waitFor({ state: 'visible' })
}

describe('codex plan order settings', () => {
  test('the toggle is off by default and the tier list is hidden', async () => {
    // Default off is the whole safety property: an upgrade must not reorder
    // anybody's Codex traffic.
    expect(await page.locator('#codex-plan-order-tiers').count()).toBe(0)
    expect(await planOrderSwitch(page).getAttribute('aria-checked')).toBe('false')
  })

  test('the tier list persists across a reload', async () => {
    await enablePlanOrder(page)
    await page.locator('#codex-plan-order-tiers').fill('pro, plus, free')
    await page.locator('#codex-plan-order-tiers').dispatchEvent('change')
    await planOrderCard(page).click()
    // The save is only done when the button leaves its loading state and the
    // toast is gone; a fixed sleep here would race the write on a slow box.
    await page.waitForFunction(
      () => !document.body.innerText.includes('Saving'),
      undefined,
      { timeout: 15_000 },
    )

    // A fresh load is the only proof the write reached the settings row rather
    // than dying in component state.
    await page.reload()
    await page.locator('#codex-plan-order-tiers').waitFor({ state: 'visible' })
    expect(await page.locator('#codex-plan-order-tiers').inputValue()).toBe('pro, plus, free')
  })

  test('the documented tier labels are the ones the router accepts', async () => {
    // The help text is the operator's only list of what may be typed, so it has
    // to name every rankable tier — a missing one silently ranks last.
    const help = page.locator('#codex-plan-order-tiers').locator('xpath=following-sibling::p[1]')
    const text = await help.innerText()
    for (const tier of ['free', 'plus', 'pro', 'team', 'enterprise', 'edu', 'go']) {
      expect(text).toContain(tier)
    }
  })
})

describe('codex plan badge', () => {
  test('a known plan renders a badge and an unknown one renders none', async () => {
    // Seeded through the connection API the gateway already exposes, so the
    // badge is exercised against real data rather than a mock.
    const seeded = await page.request.post(`${app.baseURL}/api/connections`, {
      data: {
        provider: 'codex',
        authType: 'apikey',
        name: 'plan-badge-pro',
        apiKey: 'sk-plan-badge-pro',
        providerSpecificData: { chatgptPlanType: 'pro' },
      },
    })
    expect(seeded.ok()).toBe(true)

    const unknown = await page.request.post(`${app.baseURL}/api/connections`, {
      data: {
        provider: 'codex',
        authType: 'apikey',
        name: 'plan-badge-unknown',
        apiKey: 'sk-plan-badge-unknown',
      },
    })
    expect(unknown.ok()).toBe(true)

    await page.goto(`${app.baseURL}/dashboard/providers/codex`)
    const badge = page.locator('[data-codex-plan-badge]')
    await badge.first().waitFor({ timeout: 15_000 })
    expect((await badge.first().innerText()).trim()).toBe('Pro')
    // One badge for the known seat and none for the unknown one: the badge is
    // drawn from the resolved tier, never guessed from the row.
    expect(await badge.count()).toBe(1)
  }, 30_000)
})