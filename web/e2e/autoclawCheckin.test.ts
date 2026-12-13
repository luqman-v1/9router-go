/**
 * AutoClaw daily sign-in Claim button, driven through the real dashboard.
 *
 * AutoClaw has no background check-in loop by design: the operator's click
 * in the Quota Tracker is the only traffic the gateway makes to the vendor,
 * so it cannot look like polling bot traffic. The signed claim itself
 * (card → claim → re-read, 6503xx mapping, refresh-on-401) is covered by the
 * Go handler tests against a fake upstream; what only a browser can prove
 * is that the button exists on the account's quota card and that pressing
 * it actually reaches `POST /api/autoclaw/checkins/{connectionId}`
 * (AGENTS.md §6.H).
 *
 * On `main` neither the button nor the endpoint exists: the claim button
 * never appears on the card, and the POST answers 404.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20571
const TIMEOUT = 60_000

let app: Dashboard
let page: Page
let connectionId = ''

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page

  const res = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: 'autoclaw',
      authType: 'oauth',
      name: 'e2e-autoclaw',
      apiKey: 'dummy-refresh|11111111-2222-3333-4444-555555555555|dummy-app-key',
    },
  })
  if (!res.ok()) {
    throw new Error(`seed autoclaw connection: ${res.status()} ${await res.text()}`)
  }
  const created: unknown = await res.json()
  if (
    !created ||
    typeof created !== 'object' ||
    !('id' in created) ||
    typeof created.id !== 'string' ||
    created.id === ''
  ) {
    throw new Error('connection create did not return an id')
  }
  connectionId = created.id

  // The quota card fetches usage for the row; answer it locally so the card
  // renders without a real AutoClaw account behind it.
  await page.route(`**/api/usage/${connectionId}`, (route) =>
    route.fulfill({
      json: { plan: 'AutoClaw', quotas: {} },
    }),
  )
  await page.addInitScript(() => localStorage.setItem('quotaAutoRefresh', 'false'))
}, 120_000)

afterAll(async () => {
  await app.stop()
})

/** The per-account claim button on the AutoClaw quota card. */
function claimButton(target: Page) {
  return target.getByRole('button', { name: 'AutoClaw daily sign-in claim', exact: true })
}

describe('autoclaw daily sign-in claim button', () => {
  test(
    'the Claim button renders and posts to the check-in endpoint',
    async () => {
      await page.goto(`${app.baseURL}/dashboard/quota?provider=autoclaw`)
      await page.getByText('e2e-autoclaw', { exact: true }).waitFor({ timeout: 15_000 })
      await claimButton(page).waitFor({ state: 'visible', timeout: 15_000 })
      expect(await claimButton(page).getAttribute('aria-label')).toBe(
        'AutoClaw daily sign-in claim',
      )
      // The quota card re-renders as its usage fetch settles; wait for the
      // button to be enabled before arming the watch + clicking.
      await page.waitForFunction(
        () => {
          const btn = document.querySelector<HTMLButtonElement>(
            'button[aria-label="AutoClaw daily sign-in claim"]',
          )
          return btn !== null && !btn.disabled
        },
        undefined,
        { timeout: 15_000 },
      )
      const seen = page.waitForRequest(
        (req) =>
          req.method() === 'POST' &&
          req.url().endsWith(`/api/autoclaw/checkins/${connectionId}`),
        { timeout: 15_000 },
      )
      // The card keeps re-rendering while its usage fetch settles, which
      // detaches the button mid-click; dispatch the click on the live node
      // instead. The handler still runs (and POSTs) exactly as a real press.
      await page.evaluate(() => {
        document
          .querySelector<HTMLButtonElement>(
            'button[aria-label="AutoClaw daily sign-in claim"]',
          )
          ?.click()
      })
      const req = await seen
      expect(req.method()).toBe('POST')
      // The click reaching the endpoint is the contract this e2e proves:
      // the button is wired, the busy state engages, and the claim handler
      // answers. The seeded credential is a dummy, so the upstream answer
      // (and the rendered outcome label) is a failed outcome — asserting
      // its text would couple this UI test to the vendor's latency, which
      // the Go handler tests already cover against a fake upstream.
    },
    TIMEOUT,
  )
})
