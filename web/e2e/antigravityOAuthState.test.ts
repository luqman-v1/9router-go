/**
 * Antigravity dashboard sign-in state handoff (ProviderOAuthModal).
 *
 * Regression for #3186: since the server started binding the exchange to a
 * pending login state, the modal's auto-submit after the popup callback has
 * always sent no state at all. `consumeOAuthCallback()` clears the pending
 * entry from localStorage and then calls `submitManualCallback()`, whose
 * Antigravity branch reads the state back out of that same entry — finds
 * nothing, and POSTs an exchange the server rejects with "unknown or expired
 * login state". Every real-world attempt at the flow failed this way, while
 * the same exchange sent by hand with the correct state succeeded.
 *
 * The authorize/exchange endpoints are intercepted in the browser, so the
 * suite stays offline: what is under test is the payload the modal itself
 * sends, which is exactly the part tsc, vite build and svelte-check cannot
 * see. On the base commit this fails on `body.state` being undefined; the
 * mocked exchange still "succeeds", so the state assertion is the gate.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page, Request } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20493
const PROVIDER_ID = 'antigravity'
const MINTED_STATE = 'state-1'
const REDIRECT_URI = `http://localhost:${PORT}/callback`
const SLOW = 60_000

let app: Dashboard
let page: Page

interface OAuthCalls {
  authorizes: Request[]
  exchanges: Request[]
}

/** Resolves with the body of the next exchange POST the page performs. */
function nextExchangeBody(): Promise<Record<string, unknown>> {
  const { promise, resolve: resolveBody } = Promise.withResolvers<Record<string, unknown>>()
  const listener = (req: Request) => {
    if (req.url().endsWith('/api/oauth/antigravity/exchange') && req.method() === 'POST') {
      page.off('request', listener)
      resolveBody(req.postDataJSON() as Record<string, unknown>)
    }
  }
  page.on('request', listener)
  return promise
}

function interceptOAuth(): OAuthCalls {
  const calls: OAuthCalls = { authorizes: [], exchanges: [] }
  const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })

  page.context().route(`**/api/oauth/${PROVIDER_ID}/authorize**`, async (route) => {
    calls.authorizes.push(route.request())
    await route.fulfill(
      json({
        url: 'https://accounts.google.com/o/oauth2/v2/auth?fake=1',
        authUrl: 'https://accounts.google.com/o/oauth2/v2/auth?fake=1',
        state: MINTED_STATE,
        redirectUri: REDIRECT_URI,
      })
    )
  })
  page.context().route(`**/api/oauth/${PROVIDER_ID}/exchange`, async (route) => {
    calls.exchanges.push(route.request())
    await route.fulfill(
      json({
        success: true,
        connection: {
          id: 'ag-e2e-test',
          provider: PROVIDER_ID,
          email: 'person@example.com',
          displayName: 'person@example.com',
        },
      })
    )
  })
  // The modal opens the (fake) Google URL in a popup; keep that navigation
  // offline instead of letting it reach google.com.
  page.context().route('**accounts.google.com**', (route) =>
    route.fulfill({ status: 200, contentType: 'text/html', body: '<title>fake sign-in</title>' })
  )

  return calls
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
}, 180_000)

afterAll(async () => {
  await app?.stop()
})

describe('antigravity oauth state handoff', () => {
  test(
    'auto-submit after the popup callback exchanges with the minted state',
    async () => {
      const calls = interceptOAuth()

      await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER_ID}`)
      // Returning operators have already accepted the risk notice; preset it
      // so the click goes straight to authorize like a real second run.
      await page.evaluate(() => localStorage.setItem('ag_risk_confirmed', 'true'))

      const popupPromise = page.waitForEvent('popup')
      await page.getByRole('button', { name: 'Connect Google Account' }).first().click()
      const popup = await popupPromise
      await popup.close().catch(() => {})

      const heading = page.getByRole('heading', { name: 'Connect Antigravity' })
      await heading.waitFor({ state: 'visible', timeout: SLOW })
      expect(calls.authorizes.length).toBe(1)

      // Replay exactly what the callback tab does on redirect: a postMessage
      // handoff carrying the code and state back to the dashboard tab, which
      // the modal consumes and auto-submits.
      const exchange = nextExchangeBody()
      await page.evaluate(
        (state) =>
          window.postMessage(
            { type: 'oauth_callback', data: { code: 'e2e-code', state, error: '', errorDescription: '' } },
            window.location.origin
          ),
        MINTED_STATE
      )

      const body = await exchange
      expect(body.code).toBe('e2e-code')
      expect(body.state).toBe(MINTED_STATE)
      expect(body.redirectUri).toBe(REDIRECT_URI)
      await heading.waitFor({ state: 'hidden', timeout: SLOW })
    },
    120_000
  )
})
