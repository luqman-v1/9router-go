/**
 * "Check Latest Models" on the Antigravity page must report an upstream
 * rejection instead of logging the operator out.
 *
 * The dashboard's models endpoint mirrored the provider's own status, so an
 * expired Google token came back as HTTP 401. The SPA's API client reads any
 * 401 as an expired dashboard session and navigates to the login screen, and
 * after the re-login it lands on the endpoint tab: the click silently threw the
 * operator off the provider page. The endpoint now answers a gateway error and
 * keeps the upstream status in the message.
 *
 * Driven the way the report described: a real gateway, a real Antigravity
 * connection with a rejected token, one click, then the URL the operator is
 * left on and the message the panel shows.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20510
/** The upstream probe waits up to 8s before the panel answers. */
const SLOW = 60_000

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  // One Antigravity connection whose Google token is already rejected — the
  // state every OAuth connection drifts into. authType oauth keeps the access
  // token in `data`, which is what the models branch reads.
  const res = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: 'antigravity',
      authType: 'oauth',
      name: 'e2e-antigravity',
      data: { accessToken: 'ya29.e2e-rejected-token', providerSpecificData: { projectId: 'e2e-proj' } },
    },
  })
  if (!res.ok()) throw new Error(`seed antigravity: ${res.status()} ${await res.text()}`)
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('Check Latest Models on Antigravity', () => {
  test('an upstream rejection keeps the operator on the provider page', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/antigravity`)

    const actions = page.getByRole('button', { name: 'Model actions' })
    const menu = page.getByRole('menu', { name: 'Model actions' })
    // ArrowDown on the closed trigger opens the menu (WAI-ARIA menu button)
    // and moves focus into the panel; Escape returns focus to the trigger.
    await actions.press('ArrowDown')
    await menu.waitFor()
    expect(await menu.evaluate((el) => el.contains(document.activeElement))).toBe(true)
    await page.keyboard.press('Escape')
    await menu.waitFor({ state: 'hidden' })
    expect(await actions.evaluate((el) => el === document.activeElement)).toBe(true)
    await actions.press('Enter')
    await menu.waitFor()
    expect(await menu.evaluate((el) => el.contains(document.activeElement))).toBe(true)
    await page.keyboard.press('End')
    expect(await menu.getByRole('menuitem', { name: 'Disable All' }).evaluate((el) => el === document.activeElement)).toBe(true)
    await page.keyboard.press('Escape')
    await menu.waitFor({ state: 'hidden' })
    expect(await actions.evaluate((el) => el === document.activeElement)).toBe(true)
    await actions.click()
    const button = page.getByRole('menuitem', { name: 'Check Latest Models' })
    // The toolbar only renders once the connection poll has answered, so the
    // wait is about the page settling rather than the button being late work.
    await button.waitFor({ state: 'visible', timeout: 15_000 })
    await button.click()

    // The panel answers with the fetch failure; the URL must not move. A 401
    // mirrored by the endpoint used to bounce the SPA to /login and then to
    // the endpoint tab, which is the regression under test. Poll rather than
    // sleep: the probe owns up to 8s before the body changes.
    const deadline = Date.now() + 25_000
    let body = ''
    while (Date.now() < deadline) {
      const url = page.url()
      expect(url).toContain('/dashboard/providers/antigravity')
      expect(url).not.toContain('/login')
      body = await page.locator('body').innerText()
      if (/failed to fetch models: 401/i.test(body)) break
      await new Promise((r) => setTimeout(r, 500))
    }
    expect(body).toMatch(/failed to fetch models: 401/i)
  }, SLOW)
})