/**
 * Token Saver wiring: the dashboard switches for the two savers that shipped
 * unreachable — context compaction by model budget, and the exact-match
 * response cache that only the semantic cache's switch could arm.
 *
 * The fold itself is unit-tested in internal/tokensaver and driven through the
 * real router in internal/integration. What this e2e adds is the half those
 * gates cannot see: the operator flips each switch, saves, reloads, and the
 * API hands the same boolean back. A control wired to nothing passes every
 * other gate in this repo — which is exactly how the compaction stage shipped.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20484
const SLOW = 60_000

let app: Dashboard
let page: Page

const compactSwitch = (page: Page) =>
  page.getByRole('switch', { name: 'Compact aged tool output' })

const exactCacheSwitch = (page: Page) =>
  page.getByRole('switch', { name: 'Prompt / Response Cache' })

const semanticCacheSwitch = (page: Page) =>
  page.getByRole('switch', { name: 'Semantic cache' })

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('token saver wiring toggles', () => {
  test(
    'context compaction starts off, saves on, and shows on again after a reload',
    async () => {
      await page.goto(`${app.baseURL}/dashboard/token-saver`)
      await compactSwitch(page).waitFor()
      expect(await compactSwitch(page).getAttribute('aria-checked')).toBe('false')

      await compactSwitch(page).click()
      expect(await compactSwitch(page).getAttribute('aria-checked')).toBe('true')

      await page.reload()
      await page.goto(`${app.baseURL}/dashboard/token-saver`)
      await compactSwitch(page).waitFor()
      expect(await compactSwitch(page).getAttribute('aria-checked')).toBe('true')

      await compactSwitch(page).click()
      expect(await compactSwitch(page).getAttribute('aria-checked')).toBe('false')
    },
    SLOW,
  )

  test(
    'the exact-match cache has its own switch and does not arm the semantic one',
    async () => {
      await page.goto(`${app.baseURL}/dashboard/token-saver`)
      await exactCacheSwitch(page).waitFor()
      expect(await exactCacheSwitch(page).getAttribute('aria-checked')).toBe('false')
      expect(await semanticCacheSwitch(page).getAttribute('aria-checked')).toBe('false')

      await exactCacheSwitch(page).click()
      expect(await exactCacheSwitch(page).getAttribute('aria-checked')).toBe('true')
      // The semantic switch must stay where it was: the two caches are
      // independent settings, and this is the reachability fix on the surface
      // an operator actually sees.
      expect(await semanticCacheSwitch(page).getAttribute('aria-checked')).toBe('false')

      await page.reload()
      await page.goto(`${app.baseURL}/dashboard/token-saver`)
      await exactCacheSwitch(page).waitFor()
      expect(await exactCacheSwitch(page).getAttribute('aria-checked')).toBe('true')
      expect(await semanticCacheSwitch(page).getAttribute('aria-checked')).toBe('false')
    },
    SLOW,
  )
})