/**
 * The four order-only combo strategies, driven through the real dashboard.
 *
 * The strategies are only reachable if the operator can pick one, and a
 * `<option>` is exactly the kind of visible change a green type-check does not
 * prove (AGENTS.md §6.H). This drives the built binary in Chromium, creates a
 * throwaway combo, asserts each option is present and selectable in the
 * per-combo strategy picker, and captures the card when asked.
 *
 * The `before` state is the base binary with CAPTURE_SCREENSHOTS=1 E2E_BASE=1;
 * the base run skips the assertions (the options don't exist there) and captures
 * the picker with only the original entries.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20492
const REPO_ROOT = resolve(import.meta.dirname, '..', '..')
const SHOTS = join(REPO_ROOT, 'docs', 'screenshots')
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'
const BASE = process.env.E2E_BASE === '1'

let app: Dashboard
let page: Page

/** The combo card's strategy select (unnamed, first select inside the card). */
function strategySelect(page: Page) {
  return page.locator('select').first()
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  // Create a throwaway combo so the strategy picker renders.
  await page.goto(`${app.baseURL}/dashboard/combos`)
  await page.waitForTimeout(1000)
  await page.getByRole('button', { name: /Create Combo/ }).first().click()
  await page.waitForTimeout(500)
  await page.locator('input[placeholder="my-combo"]').fill('e2e-strategies')
  await page.waitForTimeout(300)
  await page.getByRole('button', { name: 'Create', exact: true }).click()
  await page.waitForTimeout(1500)
}, 120_000)

afterAll(async () => {
  await app.stop()
})

describe('order-only combo strategies', () => {
  test('the strategy picker offers lkgp, least-used, random, strict-random', async () => {
    if (BASE) return
    const sel = strategySelect(page)
    for (const value of ['lkgp', 'least-used', 'random', 'strict-random']) {
      await expect(sel.locator(`option[value="${value}"]`).count()).resolves.toBe(1)
    }
  })

  test('selecting lkgp binds the value', async () => {
    if (BASE) return
    const sel = strategySelect(page)
    await sel.selectOption('lkgp')
    await expect(sel.inputValue()).resolves.toBe('lkgp')
    await expect(sel.locator('option:checked').innerText()).resolves.toContain('Last Known Good')
    if (CAPTURE) {
      mkdirSync(SHOTS, { recursive: true })
      await sel.locator('xpath=ancestor::div[contains(@class,"rounded-")][1]').screenshot({
        path: join(SHOTS, '1627-combo-strategies-after.png'),
      })
    }
  })

  test('advanced routing keeps the call budget collapsed until requested', async () => {
    const summary = page.locator('summary').filter({ hasText: 'Advanced routing' })
    const budget = page.getByRole('spinbutton', { name: 'Requests per window for this combo' })
    expect(await budget.isVisible()).toBe(false)
    await summary.press('Enter')
    await budget.waitFor()
    await budget.fill('12')
    await budget.press('Tab')
    await page.getByRole('spinbutton', { name: 'Budget window in minutes' }).waitFor()
  }, 15_000)

  test('the original strategies are unchanged', async () => {
    const sel = strategySelect(page)
    for (const value of ['fallback', 'round-robin', 'sticky', 'capacity', 'cascade']) {
      await expect(sel.locator(`option[value="${value}"]`).count()).resolves.toBe(1)
    }
    if (CAPTURE && BASE) {
      mkdirSync(SHOTS, { recursive: true })
      await sel.locator('xpath=ancestor::div[contains(@class,"rounded-")][1]').screenshot({
        path: join(SHOTS, '1627-combo-strategies-before.png'),
      })
    }
  })
})