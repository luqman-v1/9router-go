/**
 * The Qoder CN OAuth button must start the device-code flow.
 *
 * `isDeviceOAuth` in ProviderDetailView gates which flow the Connect button
 * opens. It listed `qoder` but not `qoder-cn`, while the backend device
 * endpoint has served qoder-cn the whole time (`deviceProviders` in
 * internal/handlers/oauth/device.go has carried it since a8d6a74f). The button
 * fell through to `openGenericOAuth`, which makes no network call at all — the
 * operator got the manual "paste a token" modal instead of a login page, and
 * the device login could never be started from the dashboard. Exactly the
 * class §6.H exists for: every other gate (tsc, vite build, svelte-check,
 * go test) reads source or calls the HTTP API directly and none of them
 * renders the button.
 *
 * The contract pinned here: clicking OAuth on the Qoder CN page calls
 * POST /api/oauth/device/start with provider `qoder-cn`, and the modal shows
 * the device user code. The endpoints are intercepted in the browser
 * (page.route), so the suite stays offline and deterministic; the intercept is
 * also the proof — on the broken gate the request is never made, so the hit
 * counter stays at zero and the test fails there.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page, Request } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20452

/** The provider whose Connect button must open the device flow. */
const PROVIDER_ID = 'qoder-cn'

/** The fake device authorization the intercept hands the dashboard. */
const USER_CODE = 'E2E-QODER-CODE'
const DEVICE_START_BODY = {
  verification_uri_complete: 'https://qoder.com.cn/device/selectAccounts?code=E2E-QODER-CODE',
  user_code: USER_CODE,
  device_code: 'dc-e2e',
  session: {},
  // A minute, so the poll timer never fires inside the test.
  interval: 60,
}

let app: Dashboard
let page: Page

/**
 * Installs the device-endpoint intercepts and returns the request log.
 * Both routes are browser-level: nothing reaches the gateway, so no Qoder
 * host is contacted and the assertions stay hermetic.
 */
function interceptDeviceFlow(): { starts: Request[] } {
  const starts: Request[] = []
  const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })

  page.route('**/api/oauth/device/start', async (route) => {
    starts.push(route.request())
    await route.fulfill(json(DEVICE_START_BODY))
  })
  // Anything that is not authorized/error keeps the modal open.
  page.route('**/api/oauth/device/poll', (route) => route.fulfill(json({ status: 'pending' })))

  return { starts }
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('qoder device oauth', () => {
  test('the OAuth button on qoder-cn starts the device flow', async () => {
    const hits = interceptDeviceFlow()

    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
    // The icon ligature ("lock") is part of the accessible name, so the match
    // is a contains-match on the label.
    // The page renders the same dual-auth button in the header and the
    // empty-state card; the first is the empty-state one, which is the path
    // handleAddConnectionClick drives.
    const oauthButton = page.getByRole('button', { name: 'OAuth' }).first()
    await oauthButton.waitFor({ state: 'visible', timeout: 30_000 })
    await oauthButton.click()

    // The button called the device endpoint for this provider — the request
    // the broken gate never made.
    expect(hits.starts.length).toBe(1)
    const sent = JSON.parse(hits.starts[0].postData() ?? '{}')
    expect(sent.provider).toBe(PROVIDER_ID)

    // The modal shows the device user code, and the manual-token modal the
    // generic flow shows is gone. That string is what the broken gate
    // rendered (see the before-screenshot), so this half of the assertion is
    // the visible half of the regression.
    await page.getByText(USER_CODE, { exact: true }).waitFor({ state: 'visible' })
    // bun:test has no locator matchers; count the elements directly.
    expect(await page.getByText('Manual token import (no browser login for this provider)').count()).toBe(0)
  }, 60_000)
})