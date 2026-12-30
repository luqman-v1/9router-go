/**
 * Command Code Go OAuth wiring (ProviderOAuthModal).
 *
 * The studio sign-in at commandcode.ai issues an API key and hands it back in
 * the callback URL (`apiKey=...&state=...`). The dashboard has to do three
 * things with it, and every one of them is invisible to `tsc`, `vite build`,
 * svelte-check and `go test`:
 *
 *   1. Clicking OAuth on the commandcode-go page calls
 *      GET /api/oauth/commandcode-go/authorize (the modal has no generic
 *      fallback for this provider id) and shows the paste field.
 *   2. Submitting the callback URL POSTs it to
 *      /api/oauth/commandcode-go/exchange together with the CSRF state the
 *      authorize response minted.
 *   3. The connection that comes back closes the modal.
 *
 * The real endpoints are intercepted in the browser (page.route), so the suite
 * stays offline and deterministic, and a dropped branch of the modal shows up
 * as a request that was never made.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page, Request } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20456
const PROVIDER_ID = 'commandcode-go'
const MINTED_STATE = 'st-e2e-minted'
const STUDIO_URL = `https://commandcode.ai/studio/auth/cli?callback=http%3A%2F%2Flocalhost%3A${PORT}%2Fcallback&state=${MINTED_STATE}&mode=redirect`
const CALLBACK = `apiKey=user_e2e_key&state=${MINTED_STATE}&userId=u1&userName=Ada`

let app: Dashboard
let page: Page

interface OAuthCalls {
  authorizes: Request[]
  exchanges: Request[]
}

/**
 * Installs the intercepts. The authorize response carries the state the
 * exchange must echo; the exchange response is the success shape the modal
 * closes on. Both are registered on the browser context so the popup window the
 * modal opens is covered too, not only the dashboard page.
 */
function interceptOAuth(): OAuthCalls {
  const calls: OAuthCalls = { authorizes: [], exchanges: [] }
  const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })

  page.context().route(`**/api/oauth/${PROVIDER_ID}/authorize**`, async (route) => {
    calls.authorizes.push(route.request())
    await route.fulfill(
      json({
        url: STUDIO_URL,
        authUrl: STUDIO_URL,
        state: MINTED_STATE,
        redirectUri: `http://localhost:${PORT}/callback`,
      })
    )
  })
  page.context().route(`**/api/oauth/${PROVIDER_ID}/exchange`, async (route) => {
    calls.exchanges.push(route.request())
    await route.fulfill(
      json({
        success: true,
        status: 'authorized',
        id: 'commandcode-go-e2e',
        connectionId: 'commandcode-go-e2e',
        provider: PROVIDER_ID,
        name: 'Ada',
      })
    )
  })

  return calls
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
}, 90_000)

afterAll(async () => {
  await app?.stop()
})

describe('command code go oauth', () => {
  test(
    'the OAuth button authorizes, and the pasted callback exchanges with the minted state',
    async () => {
      const calls = interceptOAuth()

      await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
      // A single-auth-mode OAuth provider renders "Add Connection" (the
      // dual-auth "OAuth" button only exists when authModes has both), and it
      // opens the same ProviderOAuthModal.
      const oauthButton = page.getByRole('button', { name: 'Add Connection' }).first()
      await oauthButton.waitFor({ state: 'visible', timeout: 30_000 })
      await oauthButton.click()

      // 1. The modal asked the gateway for the studio URL instead of falling
      //    through to the generic/manual flow. On the base commit the modal
      //    shows "Manual token import (no browser login for this provider)"
      //    and no authorize call is ever made, so this assertion is the
      //    regression gate.
      await page.getByText('Step 2: Paste the callback URL here').waitFor({ state: 'visible', timeout: 30_000 })
      expect(calls.authorizes.length).toBe(1)
      expect(await page.getByText('Manual token import (no browser login for this provider)').count()).toBe(0)

      // 2. The callback URL the studio redirected to is exchanged with the
      //    state the authorize step minted (CSRF echo).
      const input = page.locator(`input[placeholder*="apiKey="]`)
      await input.fill(`http://localhost:${PORT}/callback?${CALLBACK}`)
      await page.getByRole('button', { name: 'Connect', exact: true }).last().click()

      await page.getByText('Step 2: Paste the callback URL here').waitFor({ state: 'hidden', timeout: 30_000 })
      expect(calls.exchanges.length).toBe(1)
      const body = JSON.parse(calls.exchanges[0].postData() ?? '{}')
      expect(body.state).toBe(MINTED_STATE)
      expect(String(body.code)).toContain('apiKey=user_e2e_key')
    },
    120_000
  )
})
