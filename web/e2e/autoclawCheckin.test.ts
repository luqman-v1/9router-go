/**
 * AutoClaw daily check-in toggle, driven through the real dashboard.
 *
 * The gateway claims AutoClaw's daily sign-in credits in the background
 * (internal/autoclawcheckin, ported from the desktop client's on-login
 * claim), gated by the `autoclawCheckin` settings key. A green type-check
 * cannot prove the toggle is wired to that key: the switch must render on
 * the Profile page, and flipping it must round-trip through the settings
 * row so the background loop reads it on its next tick (AGENTS.md §6.H).
 *
 * On `main` neither the toggle nor the settings key exists, so the switch
 * locator fails there and passes with the change.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20571

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await page.goto(`${app.baseURL}/dashboard/profile`)
}, 120_000)

afterAll(async () => {
  await app.stop()
})

/** The AutoClaw check-in switch: Toggle.svelte renders role="switch". */
function checkinSwitch(target: Page) {
  return target.getByRole('switch', { name: 'AutoClaw daily check-in', exact: true })
}

describe('autoclaw daily check-in setting', () => {
  test('the toggle is off by default', async () => {
    // Default off is the safety property shared with the Qoder/MiniMax
    // check-ins: an upgrade must not start claiming on anybody's accounts
    // until the operator opts in.
    await checkinSwitch(page).waitFor({ state: 'visible' })
    expect(await checkinSwitch(page).getAttribute('aria-checked')).toBe('false')
  })

  test('the toggle persists across a reload', async () => {
    await checkinSwitch(page).click()
    expect(await checkinSwitch(page).getAttribute('aria-checked')).toBe('true')
    await page.getByRole('button', { name: 'Save Changes' }).first().click()
    await page.waitForFunction(
      () => !document.body.innerText.includes('Saving'),
      undefined,
      { timeout: 15_000 },
    )

    // A fresh load is the only proof the write reached the settings row
    // rather than dying in component state.
    await page.reload()
    await checkinSwitch(page).waitFor({ state: 'visible' })
    expect(await checkinSwitch(page).getAttribute('aria-checked')).toBe('true')

    // And the settings API the background loop reads agrees.
    const res = await page.request.get(`${app.baseURL}/api/settings`)
    expect(res.ok()).toBe(true)
    const settings = await res.json()
    expect(settings.autoclawCheckin).toBe(true)
  })
})
