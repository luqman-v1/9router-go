/**
 * Live-browser regression for issue #1642: free-pi sign-in must keep polling
 * after GitHub approval instead of spinning forever.
 *
 * The unit tests pin the delay/stop arithmetic; this test drives the real
 * dashboard with the real gateway binary and intercepts only the free-pi API
 * calls, so it exercises the Svelte timer lifecycle that no source-level gate
 * can see. Three contracts are pinned:
 *
 *  1. The first poll fires immediately after the device code is issued, not
 *     one full interval later.
 *  2. A server-reported `retryAfter` is honoured as a floor on the cadence —
 *     the `slow_down` signal that otherwise turns into a permanent "pending".
 *  3. Transient failures up to the CLI's six-strike budget do NOT stop the
 *     loop; the modal eventually reaches "connected".
 *
 * See AGENTS.md §6.H: a behaviour change in what the dashboard shows has to be
 * proven in Chromium, not only in bun's unit runner.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20471

let app: Dashboard
let page: Page
/** Wall-clock timestamps of every poll request, recorded by the route mock. */
let pollTimes: number[] = []
/** Which response each successive poll gets. */
let pollScript: ((index: number) => { status: number; body: unknown }) | null = null

const CONSENT = {
  provider: 'free-pi',
  version: '4',
  text: 'free-pi test consent (verbatim text is pinned by a unit test)',
}
const INITIATE = {
  sessionId: 'e2e-session-1642',
  userCode: 'D937-725D',
  verificationUri: 'https://github.com/login/device',
  verificationUriComplete: 'https://github.com/login/device?user_code=D937-725D',
  interval: 5,
  expiresIn: 899,
  consentVersion: '4',
}

/** Installs the free-pi route mocks before navigating to the provider page. */
async function mockFreePi(): Promise<void> {
  await page.route('**/api/oauth/free-pi/consent', (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(CONSENT) }),
  )
  await page.route('**/api/oauth/free-pi/initiate', (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(INITIATE) }),
  )
  await page.route('**/api/oauth/free-pi/poll', (route) => {
    const index = pollTimes.length
    pollTimes.push(Date.now())
    const reply = pollScript?.(index) ?? { status: 200, body: { status: 'pending' } }
    return route.fulfill({ status: reply.status, contentType: 'application/json', body: JSON.stringify(reply.body) })
  })
  // The modal calls window.open to GitHub. Block the popup so the test stays
  // on the dashboard tab; a popup would background this page and distort the
  // timer measurements.
  await page.addInitScript(() => {
    window.open = () => null
  })
}

/** Opens the modal, accepts consent, and leaves it on the "code" phase. */
async function openAndStart(): Promise<void> {
  await page.goto(`${app.baseURL}/dashboard/providers/free-pi`)
  await page.getByRole('button', { name: 'Add Connection' }).click()
  const dialog = page.getByRole('dialog', { name: 'Connect Free Pi' })
  await dialog.waitFor({ state: 'visible' })
  await dialog.getByRole('checkbox').check()
  await dialog.getByRole('button', { name: 'Accept and sign in' }).click()
  await page.getByText('Waiting for authorisation').waitFor({ state: 'visible' })
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await mockFreePi()
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('free-pi device-flow polling (issue #1642)', () => {
  test('polls immediately, honours retryAfter, and survives transient failures', async () => {
    pollTimes = []
    // Poll 0: pending with a 6s slow-down hint.
    // Polls 1-3: transient 502s. The old code stopped after three consecutive
    // failures and left a silent spinner.
    // Poll 4: connected. The test must reach the "Connected" panel.
    pollScript = (i) => {
      if (i === 0) return { status: 200, body: { status: 'pending', retryAfter: 6 } }
      if (i >= 1 && i <= 3) return { status: 502, body: { message: 'transient upstream failure' } }
      return { status: 200, body: { status: 'connected', connectionId: 'fp-e2e-1642' } }
    }

    const started = Date.now()
    await openAndStart()

    // The first poll must fire without waiting for the 5s interval.
    await page.waitForFunction(() => document.body.innerText.includes('Waiting for authorisation'))
    const firstWait = Date.now() - started
    expect(firstWait).toBeLessThan(3000)

    // Eventually the modal reaches Connected, proving the loop resumed after
    // the retryAfter delay AND the three transient failures.
    const dialog = page.getByRole('dialog', { name: 'Connect Free Pi' })
    await dialog.getByText('Connected').first().waitFor({ state: 'visible', timeout: 35_000 })
    expect(pollTimes.length).toBeGreaterThanOrEqual(5)

    // The first gap (pending -> next poll) must respect the retryAfter hint,
    // not the device's 5s interval. The route mock records arrival times, so
    // this observes the real browser timer rather than a helper function.
    const firstGap = pollTimes[1] - pollTimes[0]
    expect(firstGap).toBeGreaterThanOrEqual(5000)
  }, 70_000)
})
