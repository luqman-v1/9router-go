/**
 * Issue #2849: the Hermes manual-config dialog was the only dialog in the
 * dashboard that skipped `lib/ui/Modal.svelte` — a hand-rolled overlay with no
 * Escape handling, so a keyboard user could open it and not close it. Every
 * other dialog registers on the escape stack via Modal.
 *
 * This boots the real gateway in Chromium, opens the dialog from the Hermes
 * card on the CLI Tools page and proves Escape closes it. The structural
 * gates cannot see this: a component that registers no keydown at all still
 * compiles, lints and type-checks.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20519
const SLOW = 60_000

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page

  // Open the Hermes tool detail: the card grid entry, then the Manual Config
  // button that opens the dialog under test (present in both the installed
  // and not-detected states of the card).
  await page.goto(`${app.baseURL}/dashboard/cli-tools`)
  await page
    .locator('[role="button"]')
    .filter({ has: page.getByRole('heading', { name: 'Hermes Agent', exact: true }) })
    .first()
    .click()
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('Hermes manual-config dialog is a real dialog (#2849)', () => {
  test(
    'Escape closes it',
    async () => {
      await page.getByRole('button', { name: 'Manual Config' }).first().click()
      // The heading exists only while the dialog is open, so it doubles as the
      // dialog anchor (several other fixed overlays live on this page).
      const heading = page.getByRole('heading', { name: 'Hermes Agent — Manual Configuration' })
      await heading.waitFor({ timeout: SLOW })

      await page.keyboard.press('Escape')
      await heading.waitFor({ state: 'hidden', timeout: SLOW })

      // The card underneath survives the dismiss — the dialog closed itself
      // rather than the whole view unmounting.
      expect(
        await page.getByRole('heading', { name: 'Hermes Agent', exact: true }).first().isVisible(),
      ).toBe(true)
    },
    SLOW,
  )
})
