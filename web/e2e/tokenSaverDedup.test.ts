/**
 * Tool Output Dedup: the dashboard toggle for cross-turn tool-output
 * deduplication.
 *
 * The fold's arithmetic is unit-tested in internal/tokensaver and the stage is
 * driven end to end in internal/integration. What this e2e adds is the half
 * those gates cannot see: the operator flips the switch, saves, reloads, and
 * the API hands the same boolean back. A control wired to nothing passes every
 * other gate in this repo.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20483
const SLOW = 60_000

let app: Dashboard
let page: Page

function dedupSwitch(page: Page) {
  return page.getByRole('switch', { name: 'Deduplicate repeated tool output' })
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('tool output dedup toggle', () => {
  test(
    'starts off, saves on, and shows on again after a reload',
    async () => {
      await page.goto(`${app.baseURL}/dashboard/token-saver`)
      await dedupSwitch(page).waitFor()
      expect(await dedupSwitch(page).getAttribute('aria-checked')).toBe('false')

      await dedupSwitch(page).click()
      expect(await dedupSwitch(page).getAttribute('aria-checked')).toBe('true')

      await page.reload()
      await page.goto(`${app.baseURL}/dashboard/token-saver`)
      await dedupSwitch(page).waitFor()
      expect(await dedupSwitch(page).getAttribute('aria-checked')).toBe('true')
    },
    SLOW,
  )
})
