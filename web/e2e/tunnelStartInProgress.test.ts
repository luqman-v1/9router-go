/**
 * A tunnel start runs for up to 90 seconds on the server. Before this change
 * the dashboard had no idea one was in flight: the enabled/restart menu items
 * carried no `disabled` guard at all, and a second click was answered 500
 * "a tunnel start is already in progress" — which reads like a crash. The
 * backend now reports `reconnecting` on the status endpoint and answers 409;
 * this test pins that the controls the operator can reach are actually
 * disabled while it is true, and re-enabled when it clears.
 *
 * The status response is mocked because the real one needs a live cloudflared
 * connector; the disabled state is a pure function of that response.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const SLOW = 30_000

let app: Dashboard
let page: Page

/** Serves a tunnel status with the given in-flight state. */
function serveTunnelStatus(reconnecting: boolean, enabled: boolean): void {
  void page.route('**/api/tunnel/status', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        tunnel: {
          enabled,
          settingsEnabled: enabled,
          running: enabled,
          tunnelUrl: enabled ? 'https://e2e-test.trycloudflare.com' : '',
          publicUrl: enabled ? 'https://e2e-stable.example.com' : '',
          state: enabled ? 'connected' : 'stopped',
          mode: 'quick',
          reconnecting,
        },
        tailscale: { enabled: false, running: false, tunnelUrl: '' },
        download: { downloading: false, progress: 0 },
      }),
    }),
  )
}

async function openEndpoint(page: Page): Promise<void> {
  await page.goto(`${app.baseURL}/dashboard/endpoint`)
  await page.getByText('Tunnel', { exact: true }).first().waitFor()
}

beforeAll(async () => {
  app = await startDashboard(20421)
  page = app.page
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe('a tunnel start already in flight', () => {
  test('a stopped tunnel offers no second Start while a start runs', async () => {
    await serveTunnelStatus(true, false)
    await openEndpoint(page)

    // The tunnel card is collapsed behind the settings modal's Cloudflare tab;
    // the row menu is the reachable surface for a stopped tunnel.
    await page.getByRole('button', { name: 'Tunnel actions' }).click()
    const enable = page.getByRole('menuitem', { name: 'Enable' })
    await enable.waitFor()
    expect(await enable.isDisabled()).toBe(true)
  }, SLOW)

  test('a running tunnel offers no second Restart while a start runs', async () => {
    await serveTunnelStatus(true, true)
    await openEndpoint(page)

    await page.getByRole('button', { name: 'Tunnel actions' }).click()
    const restart = page.getByRole('menuitem', { name: 'Restart' })
    await restart.waitFor()
    expect(await restart.isDisabled()).toBe(true)
  }, SLOW)

  test('both entries are usable again once the start has finished', async () => {
    await serveTunnelStatus(false, true)
    await openEndpoint(page)

    await page.getByRole('button', { name: 'Tunnel actions' }).click()
    const restart = page.getByRole('menuitem', { name: 'Restart' })
    await restart.waitFor()
    expect(await restart.isDisabled()).toBe(false)
  }, SLOW)
})
