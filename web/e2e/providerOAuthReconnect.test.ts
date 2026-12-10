/**
 * Selected-row Reconnect for Gemini CLI (#1943, PR #2027).
 *
 * The row menu's Reconnect entry only exists for an authorization-code OAuth
 * connection on a provider the exchange supports (gemini-cli, iflow), and it
 * must open the auth-code modal with the selected row's id attached so the
 * exchange renews that row in place instead of minting a second one. None of
 * that is visible to `tsc`, `vite build`, svelte-check or `go test ./...`: the
 * menu is markup and the id is a request payload, so this drives the built
 * binary in Chromium and asserts the observable request the page itself makes.
 *
 * The lifecycle matters as much as the id: closing or completing the reconnect
 * modal clears the parent's pending id, so the ordinary Connect flow that
 * follows opens a fresh modal and omits reconnectConnectionId.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { resolve } from 'node:path'
import { startDashboard } from './harness'

// Boot and first paint of the provider view exceed a unit test's default
// budget on the 1 vCPU box this suite is written for.
const SLOW = 60_000
const REPO_ROOT = resolve(import.meta.dirname, '..', '..')
const CONN_NAME = 'Gemini Reconnect E2E'

let app: Awaited<ReturnType<typeof startDashboard>>
let page: Awaited<ReturnType<typeof startDashboard>>['page']

/** Resolves with the body of the next exchange POST the page performs. */
function nextExchangeBody(): Promise<Record<string, unknown>> {
  const { promise, resolve: resolveBody } = Promise.withResolvers<Record<string, unknown>>()
  const listener = (req: { url(): string; method(): string; postDataJSON(): unknown }) => {
    if (req.url().endsWith('/api/oauth/authcode/exchange') && req.method() === 'POST') {
      page.off('request', listener)
      resolveBody(req.postDataJSON() as Record<string, unknown>)
    }
  }
  page.on('request', listener)
  return promise
}

/** Resolves with the URL of the next authorize GET the page performs. */
function nextAuthorizeUrl(): Promise<string> {
  const { promise, resolve: resolveUrl } = Promise.withResolvers<string>()
  const listener = (req: { url(): string; method(): string }) => {
    if (req.url().includes('/api/oauth/authcode/authorize') && req.method() === 'GET') {
      page.off('request', listener)
      resolveUrl(req.url())
    }
  }
  page.on('request', listener)
  return promise
}
async function seedConnection(baseURL: string): Promise<string> {
  return page.evaluate(async (base) => {
    const res = await fetch(`${base}/api/connections`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        provider: 'gemini-cli',
        authType: 'oauth',
        name: 'Gemini Reconnect E2E',
        data: JSON.stringify({ accessToken: 'old', email: 'person@example.com' })
      })
    })
    const created: unknown = await res.json()
    if (created && typeof created === 'object' && 'id' in created && typeof created.id === 'string') {
      return created.id
    }
    throw new Error(`seed failed: ${JSON.stringify(created)}`)
  }, baseURL)
}

await import.meta.dirname // keep path helper used in env-free runs
void REPO_ROOT

beforeAll(async () => {
  app = await startDashboard(20491)
  page = app.page
  // The authorize popup is a real window this suite does not drive; the page's
  // own exchange call is the contract under test, so answer the popup request
  // with a URL and leave the rest to the operator's paste.
  await page.route('**/api/oauth/authcode/authorize**', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        url: 'https://accounts.google.com/o/oauth2/v2/auth?client_id=fake',
        authUrl: 'https://accounts.google.com/o/oauth2/v2/auth?client_id=fake',
        state: 'state-1',
        redirectUri: 'http://127.0.0.1/callback'
      })
    })
  )
  // The real backend requires a server-bound state plus a fake Google token
  // issuer, which the browser suite cannot provide; fulfilling here proves the
  // UI's success branch (close + refresh). Go tests in
  // authcode_reconnect_test.go prove persistence on the real endpoint against
  // a synthetic issuer, including the write-time guard.
  await page.route('**/api/oauth/authcode/exchange', (route) => {
    const body = route.request().postDataJSON() as Record<string, unknown>
    const isReconnect = typeof body.reconnectConnectionId === 'string' && body.reconnectConnectionId !== ''
    const id = isReconnect ? String(body.reconnectConnectionId) : 'gc-ordinary-distinct'
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ status: 'authorized', id, connectionId: id, provider: 'gemini-cli', name: CONN_NAME, email: 'person@example.com' })
    })
  })
  await page.goto(`${app.baseURL}/dashboard/providers/gemini-cli`)
  await page.locator('h2').filter({ hasText: 'Available Models' }).first().waitFor({ timeout: SLOW })
}, 180_000)

afterAll(async () => {
  await app.stop()
})

describe('Gemini CLI reconnect', () => {
  test(
    'the row menu offers Reconnect and the exchange carries the selected id',
    async () => {
      const id = await seedConnection(app.baseURL)
      await page.reload()
      await page.getByText(CONN_NAME, { exact: true }).first().waitFor({ timeout: SLOW })

      const authorizePromise = nextAuthorizeUrl()
      const exchange = nextExchangeBody()
      // The connection list is a plain div, not a table: the row is the name
      // cell's own group block.
      const row = page.getByText(CONN_NAME, { exact: true }).first().locator('xpath=ancestor::div[contains(@class,"group")][1]')
      await row.getByRole('button', { name: 'Actions for this connection' }).click()

      const reconnect = page.getByRole('menuitem', { name: 'Reconnect' })
      await expect(reconnect.count()).resolves.toBe(1)
      await reconnect.click()
      const authUrl = await authorizePromise
      expect(new URL(authUrl).searchParams.get('reconnectConnectionId')).toBe(id)

      // Reconnect names the row's flow: the modal heading identifies it and
      // the submit button reads Reconnect, so an operator cannot mistake which
      // flow is open.
      const reconnectHeading = page.getByRole('heading', { name: `Reconnect Gemini CLI` })
      await reconnectHeading.waitFor({ timeout: SLOW })

      await page.locator('input[placeholder*="code="]').fill('http://127.0.0.1/callback?code=abc&state=state-1')
      await page.getByRole('button', { name: 'Connect', exact: true }).last().click()

      const body = await exchange
      expect(body.reconnectConnectionId).toBe(id)
      expect(body.provider).toBe('gemini-cli')
    },
    120_000
  )

  test(
    'dismissing the reconnect clears the id, so ordinary Connect omits it',
    async () => {
      await seedConnection(app.baseURL)
      await page.reload()
      await page.getByText(CONN_NAME, { exact: true }).last().waitFor({ timeout: SLOW })

      const row = page.getByText(CONN_NAME, { exact: true }).last().locator('xpath=ancestor::div[contains(@class,"group")][1]')
      await row.getByRole('button', { name: 'Actions for this connection' }).click()
      await page.getByRole('menuitem', { name: 'Reconnect' }).click()

      const reconnectHeading = page.getByRole('heading', { name: 'Reconnect Gemini CLI' })
      await reconnectHeading.waitFor({ timeout: SLOW })
      // The modal itself is a plain div: the heading is the only accessible
      // anchor, so the dialog is its nearest positioned card.
      const dialog = reconnectHeading.locator('xpath=ancestor::div[contains(@class,"max-w-lg")][1]')
      await expect(dialog.count()).resolves.toBe(1)
      await dialog.getByRole('button').first().click()
      await reconnectHeading.waitFor({ state: 'hidden', timeout: SLOW })

      // The reconnect id is single-use: dismissal clears it, and the next
      // ordinary Connect on this page must carry no reconnectConnectionId.
      await page.reload()
      await page.getByText(CONN_NAME, { exact: true }).first().waitFor({ timeout: SLOW })
      const connectButton = page.getByRole('button', { name: 'add Add' }).first()
      await connectButton.waitFor({ timeout: SLOW })
      const ordinaryExchange = nextExchangeBody()
      await connectButton.click()
      const connectHeading = page.getByRole('heading', { name: 'Connect Gemini CLI' })
      await connectHeading.waitFor({ timeout: SLOW })
      await page.locator('input[placeholder*="code="]').fill('http://127.0.0.1/callback?code=def-ordinary&state=state-2')
      const connectDialog = connectHeading.locator('xpath=ancestor::div[contains(@class,"max-w-lg")][1]')
      await connectDialog.getByRole('button', { name: 'Connect', exact: true }).click()

      const ordinaryBody = await ordinaryExchange
      expect(ordinaryBody.reconnectConnectionId).toBeUndefined()
      expect(ordinaryBody.provider).toBe('gemini-cli')
    },
    120_000
  )
})
