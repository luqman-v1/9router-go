/**
 * Expiry First combo strategy (#1599), driven through the real dashboard.
 *
 * The strategy is only reachable if the operator can pick it: the value lives
 * in `COMBO_STRATEGIES`, which is what every combo card's <select> renders. A
 * green type-check does not prove the option renders or that picking it
 * survives the round trip to the server (AGENTS.md §6.H).
 *
 * Proven failing-on-base: on `upstream/main` the option is absent from
 * `COMBO_STRATEGIES`, so the first test's locator finds nothing and
 * `resolveComboStrategy('expiry-first')` falls back to `fallback`.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20486
const SHOTS = '/tmp/antigravity/pr1599-screenshots'
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'
const SLOW = 90_000

const COMBO_NAME = 'e2e-expiry-first'
const OPTION_VALUE = 'expiry-first'
const OPTION_LABEL = 'Expiry First — burn soonest-resetting quota'

let app: Dashboard
let page: Page

/**
 * The strategy <select> of the combo card. Cards are Cards, not list items, so
 * the select is the combobox inside the card that carries the combo's name.
 */
function strategySelect(page: Page) {
  return page.locator('div.rounded-\\[14px\\]').filter({ hasText: COMBO_NAME }).getByRole('combobox').first()
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page

  // A combo to pick the strategy on. Created through the API the card reads,
  // so the test is about the strategy control and not the create form.
  const created = await page.request.post(`${app.baseURL}/api/combos`, {
    data: {
      name: COMBO_NAME,
      kind: 'llm',
      models: ['deepseek/deepseek-chat'],
      strategy: 'fallback'
    }
  })
  expect(created.ok()).toBe(true)

  await page.goto(`${app.baseURL}/dashboard/combos`)
  await strategySelect(page).waitFor({ state: 'visible', timeout: 30_000 })
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('expiry-first combo strategy', () => {
  test('the strategy picker offers expiry-first', async () => {
    const option = strategySelect(page).locator(`option[value="${OPTION_VALUE}"]`)
    await expect(option.count()).resolves.toBe(1)
    // The label names what the strategy does, not its wire value.
    await expect(option.innerText()).resolves.toBe(OPTION_LABEL)
  })

  test('selecting it saves on the combo and survives a reload', async () => {
    await strategySelect(page).selectOption(OPTION_VALUE)
    await expect(strategySelect(page).inputValue()).resolves.toBe(OPTION_VALUE)

    // The value comes back from the server, not from the control it was set
    // in: a reload drops every piece of client state.
    await page.reload()
    await strategySelect(page).waitFor({ state: 'visible', timeout: 30_000 })
    await expect(strategySelect(page).inputValue()).resolves.toBe(OPTION_VALUE)

    if (CAPTURE) {
      mkdirSync(SHOTS, { recursive: true })
      await strategySelect(page).screenshot({ path: join(SHOTS, 'after-strategy.png') })
    }
  })

  test('the neighbouring strategies are unchanged', async () => {
    // Adding a case must not drop the existing ones.
    for (const value of ['inherit', 'fallback', 'round-robin', 'sticky', 'tokenmaxxing', 'cascade']) {
      await expect(strategySelect(page).locator(`option[value="${value}"]`).count()).resolves.toBe(1)
    }
  })
})