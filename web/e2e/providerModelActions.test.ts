/**
 * The provider page's model-action menu must offer the fetch verbs for every
 * provider the backend can enumerate.
 *
 * The menu items were gated on two hand-copied provider lists in the frontend
 * that drifted from the backend's listing chain: nous (and github, codebuddy,
 * free-pi, hcnsec, workbuddy, minimax, commandcode-goat …) had the backend
 * branch but no "Check Latest Models" / "Import from /models" entry, and
 * kimi-coding / deeprelay rendered an empty grid — no rows, so no
 * "Check All Models" — while the gateway routed their registry models.
 *
 * The gate is now the catalog's server-computed `canListModels` set, and the
 * two providers without a live feed have their registry rows in models.ts.
 * Both regressions are pinned here through the real binary: on the pre-fix
 * tree the nous menu items never appear and the kimi-coding grid stays empty.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20531
/** The gateway boot + Chromium login, then per-assertion waits. */
const SLOW = 60_000

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  // A nous connection is what makes the menu's fetch verbs eligible: they
  // render only with an active connection. The endpoint itself is never
  // dialled by this suite — the assertions are about the menu entries.
  const res = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: 'nous',
      authType: 'apikey',
      name: 'e2e-nous',
      apiKey: 'e2e-nous-key',
      isActive: 1,
    },
  })
  if (!res.ok()) throw new Error(`seed nous: ${res.status()} ${await res.text()}`)
}, SLOW)

afterAll(async () => {
  await app?.stop()
})

/** Opens the provider page's overflow menu (aria-label "Model actions"). */
async function openModelActionsMenu() {
  const trigger = page.getByRole('button', { name: 'Model actions' })
  await trigger.waitFor({ state: 'visible', timeout: 15_000 })
  if ((await trigger.getAttribute('aria-expanded')) !== 'true') {
    await trigger.click()
  }
}

describe('provider model actions', () => {
  test('nous offers Check Latest Models and Import from /models', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/nous`)
    await page.waitForLoadState('networkidle')
    await openModelActionsMenu()
    // The backend lists nous through its modelsListURL branch; the drifted
    // frontend list never contained it, so these entries were missing.
    await page.getByRole('menuitem', { name: /Check Latest Models/ }).waitFor({ timeout: 10_000 })
    await page.getByRole('menuitem', { name: /Import from \/models/ }).waitFor({ timeout: 10_000 })
  }, SLOW)

  test('kimi-coding renders its registry models with Check All', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/kimi-coding`)
    await page.waitForLoadState('networkidle')
    // No connection and no live feed: the rows come from the models.ts block
    // that mirrors the gateway's registry. Before the fix the grid was empty
    // and this wait timed out.
    await page.locator('code', { hasText: 'kimi-k3' }).first().waitFor({ timeout: 15_000 })
    await openModelActionsMenu()
    await page.getByRole('menuitem', { name: /Check All Models/ }).waitFor({ timeout: 10_000 })
  }, SLOW)
})
