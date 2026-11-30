/**
 * Qoder Teams (qoder-team) must render as its own provider with the Qoder
 * model-list button, driven by an active qoder-team connection.
 *
 * The provider is registered in `internal/providers/provider_registry.go` and
 * the dashboard resolves the whole page from `GET /api/providers/catalog`, so
 * the base failure is a missing catalog entry: on `origin/main` the provider
 * tile does not exist, the route renders an empty shell, and the
 * `Fetch Qoder Models` button never appears (§6.H "prove it fails on base").
 *
 * The connection is seeded through the API the dashboard itself uses, so the
 * page renders the same state an operator sees after a Teams login.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20499

const PROVIDER_ID = 'qoder-team'
const PROVIDER_PATH = `/dashboard/providers/${PROVIDER_ID}`

let app: Dashboard
let page: Page

async function seedTeamsConnection(): Promise<void> {
  const res = await page.evaluate(async () => {
    const response = await fetch('/api/connections', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        provider: 'qoder-team',
        authType: 'oauth',
        name: 'Teams (Acme)',
        apiKey: 'dt-e2e',
        providerSpecificData: { authMethod: 'device', userId: 'u-e2e', orgId: 'org-e2e', orgName: 'Acme' },
      }),
    })
    return { status: response.status, body: await response.text() }
  })
  expect(res.status).toBeLessThan(300)
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await seedTeamsConnection()
}, 90_000)

afterAll(async () => {
  await app.stop()
})

describe('qoder-team provider page', () => {
  test('catalog exposes Qoder Teams with the qdteam alias and dual auth', async () => {
    const catalog = await page.evaluate(async () => {
      const res = await fetch('/api/providers/catalog')
      return res.json() as Promise<{
        sections: { providers: { id: string; name: string; alias?: string; category: string; authModes?: string[] }[] }[]
      }>
    })
    const teams = catalog.sections
      .flatMap((s) => s.providers)
      .find((p) => p.id === PROVIDER_ID)
    expect(teams).toBeDefined()
    expect(teams!.name).toBe('Qoder Teams')
    expect(teams!.alias).toBe('qdteam')
    expect(teams!.category).toBe('oauth')
    expect(teams!.authModes).toEqual(['oauth', 'apikey'])
  })

  test('renders the connection and the Fetch Qoder Models button', async () => {
    await page.goto(`${app.baseURL}${PROVIDER_PATH}`)
    await page.waitForLoadState('networkidle')
    await page.waitForTimeout(500)

    const button = page.getByRole('button', { name: 'Fetch Qoder Models' })
    await button.waitFor({ state: 'visible' })

    // The seeded Teams row is on the page, not the personal qoder-cn one.
    const body = await page.locator('body').innerText()
    expect(body).toContain('Teams (Acme)')
  })

  test('model ids are published under the qdteam prefix', async () => {
    const prefixes = await page.evaluate(() =>
      Array.from(document.querySelectorAll('code'))
        .map((el) => (el.textContent ?? '').trim())
        .filter((t) => t.includes('/'))
        .map((id) => id.slice(0, id.indexOf('/'))),
    )
    expect(prefixes.length).toBeGreaterThan(0)
    expect(new Set(prefixes)).toEqual(new Set(['qdteam']))
  })
})