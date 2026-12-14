/**
 * "Add Model to Combo" must render over the Edit Combo dialog, not behind it.
 *
 * Edit Combo renders in the shared Modal (z-[100]); the picker rendered at
 * z-[70], so opening "Add Models Manually" from the editor put the picker
 * under the editor's backdrop — invisible and unclickable. This drives the
 * real dashboard: seed a combo, open its Edit dialog through the card's
 * actions menu, open the picker, and assert the picker surface is the
 * topmost element at its centre (elementFromPoint) and that a model pill
 * inside it accepts a real click and mutates the editor's model list.
 *
 * Proven failing-on-base: with the picker at z-[70] under the z-[100]
 * editor, elementFromPoint at the picker centre returns the editor
 * backdrop instead of the picker, and the pill click is intercepted.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20573
const SLOW = 90_000
const COMBO_NAME = 'e2e-picker-over-edit'
const SEEDED_MODEL = 'ds/deepseek-reasoner'
const MODEL = 'ds/deepseek-chat'

let app: Dashboard
let page: Page

const pickerDialog = (page: Page) =>
  page.getByRole('dialog').filter({ hasText: 'Add Model to Combo' })
const editDialog = (page: Page) => page.getByRole('dialog').filter({ hasText: 'Edit Combo' })

/** Opens Edit Combo for a seeded combo via its card actions menu. */
async function openEditCombo(): Promise<void> {
  const card = page.locator('div.rounded-\\[14px\\]').filter({ hasText: COMBO_NAME })
  await card.getByRole('button', { name: 'Combo actions' }).first().click()
  await page.getByRole('menuitem', { name: 'Edit' }).click()
  await editDialog(page).first().waitFor({ state: 'visible', timeout: SLOW })
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  // Seed through the API the card reads, so the test is about the modal
  // stacking and not the create form. A connected DeepSeek account is what
  // puts that provider's group (and its models) into the picker.
  const conn = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: 'deepseek',
      authType: 'apikey',
      name: 'e2e-picker-over-edit',
      data: { apiKey: 'e2e-not-a-real-key' },
    },
  })
  if (!conn.ok()) throw new Error(`seed deepseek connection: ${conn.status()} ${await conn.text()}`)
  const created = await page.request.post(`${app.baseURL}/api/combos`, {
    data: { name: COMBO_NAME, kind: 'llm', models: [SEEDED_MODEL], strategy: 'fallback' },
  })
  if (!created.ok()) throw new Error(`seed combo: ${created.status()} ${await created.text()}`)
  await page.goto(`${app.baseURL}/dashboard/combos`)
  await page.locator('div.rounded-\\[14px\\]').filter({ hasText: COMBO_NAME }).waitFor({ timeout: SLOW })
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('model picker over the combo editor', () => {
  test('Add Models Manually opens the picker on top and a pill click edits the combo', async () => {
    await openEditCombo()
    // The editor's model list holds the seeded model; the pill below adds a
    // second one, and pills toggle — picking the seeded model would remove
    // it instead of proving the editor receives the pick.
    expect(await editDialog(page).first().getByText(SEEDED_MODEL).first().isVisible()).toBe(true)
    expect(await editDialog(page).first().getByText(MODEL).first().isVisible().catch(() => false)).toBe(false)

    await editDialog(page).getByRole('button', { name: 'Add Models Manually' }).click()
    const picker = pickerDialog(page).first()
    await picker.waitFor({ state: 'visible', timeout: SLOW })

    // Topmost at its own centre: the element the browser would hit-test is
    // inside the picker dialog, not the editor behind it.
    const topmostInsidePicker = await picker.evaluate((el) => {
      const r = el.getBoundingClientRect()
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
      return hit !== null && el.contains(hit)
    })
    expect(topmostInsidePicker).toBe(true)

    // A real click on a pill in the picker toggles that model in the editor.
    const pill = picker.locator(`button[value="${MODEL}"]`).first()
    await pill.waitFor({ state: 'visible', timeout: SLOW })
    await pill.click()

    // Close the picker; Escape must take the picker alone (shared escape
    // stack) and leave the editor underneath open, now carrying the model
    // that was just picked.
    await page.keyboard.press('Escape')
    await picker.waitFor({ state: 'hidden', timeout: SLOW })
    await editDialog(page).first().waitFor({ state: 'visible', timeout: SLOW })
    expect(await editDialog(page).first().getByText(MODEL).first().isVisible()).toBe(true)
  }, SLOW)
})
