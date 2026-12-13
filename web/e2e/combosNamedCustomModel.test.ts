/**
 * A custom model registered with a display name different from its id must be
 * selectable in the Combo model picker beside its provider's built-in catalog
 * models. The catalog-provider branch of resolveModelPickerGroups filtered
 * customs with `(name || id) === id` whenever the provider had built-ins, so
 * Kenari's `qwen-free` -> `Qwen Free` vanished from the picker — the operator
 * could not select it into a combo even though it routed fine as
 * `ki/qwen-free` (#2104). The unit test pins the pure function; this pins the
 * rendered output through the real dashboard, so a refactor of the picker, the
 * modal or the seed wiring cannot silently re-break the row.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20513
const SLOW = 60_000

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  // A connection is what puts the provider's group in the picker at all: the
  // catalog branch lists connected providers (and noAuth ones).
  const conn = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: 'ki',
      authType: 'apikey',
      name: 'e2e-kenari',
      data: { apiKey: 'e2e-not-a-real-key' },
    },
  })
  if (!conn.ok()) throw new Error(`seed ki connection: ${conn.status()} ${await conn.text()}`)
  // The #2104 repro: a registered custom whose name differs from its id, on a
  // provider that has built-in catalog models.
  const custom = await page.request.post(`${app.baseURL}/api/models/custom`, {
    data: {
      key: 'ki|qwen-free|llm',
      value: { providerAlias: 'ki', id: 'qwen-free', type: 'llm', name: 'Qwen Free' },
    },
  })
  if (!custom.ok()) throw new Error(`seed custom model: ${custom.status()} ${await custom.text()}`)
  await page.goto(`${app.baseURL}/dashboard/combos`)
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('combo picker with a named custom model on a catalog provider', () => {
  test(
    'offers the named custom model beside the built-in catalog',
    async () => {
      // The view boots async, and the header renders one Create Combo per
      // layout breakpoint (desktop + phone) — take the first and wait for the
      // view itself as the readiness signal rather than clicking blind.
      const create = page.getByRole('button', { name: 'Create Combo' }).first()
      await create.waitFor({ timeout: SLOW })
      await create.click()
      await page.getByRole('button', { name: 'Add Models Manually' }).click()
      await page.getByPlaceholder(/Search models/).fill('qwen-free')

      // ModelPill puts the routable value in the button's value attribute and shows
      // only the display name as text — assert on the attribute so the row is
      // pinned to the value the picker would actually select.
      const pill = page.locator('button[value="ki/qwen-free"]').first()
      await pill.waitFor({ timeout: SLOW })
      expect((await pill.textContent()) ?? '').toContain('Qwen Free')

      const dir = process.env.E2E_SHOTS
      if (dir) await pill.screenshot({ path: `${dir}/combos-named-custom-pill.png` })
    },
    SLOW,
  )
})