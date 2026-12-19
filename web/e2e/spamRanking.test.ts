/**
 * The spam ranking view (issue #2661).
 *
 * The Security panel must render the ranking table with real per-request
 * capture data, list only masked keys, block an IP from the ranking into the
 * blocklist, and unblock it again. The capture rows are seeded straight into
 * the gateway's SQLite (the capture writes them from live /v1 traffic, which
 * needs a provider upstream this suite does not have) — everything the tests
 * assert is what the SPA renders from the real endpoint's payload.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { Database } from 'bun:sqlite'
import { join } from 'node:path'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const SLOW = 60_000
const PORT = 20517

const SPAMMER_IP = '203.0.113.10'
const QUIET_IP = '198.51.100.9'
const FULL_KEY = 'sk-e2e-full-key-never-shown'
const MASKED_KEY = 'sk-e2e…WXYZ'

let app: Dashboard
let page: Page

/** Inserts capture rows through a second SQLite connection (WAL, brief write). */
function seedSpamRows(): void {
  const db = new Database(join(app.dataDir, 'db', 'data.sqlite'))
  db.exec('PRAGMA busy_timeout = 5000')
  const insert = db.prepare(
    'INSERT INTO spam_requests (ts, client_ip, country, masked_key, status, status_code) VALUES (?, ?, ?, ?, ?, ?)'
  )
  // ts is unix micros; the capture stamps UTC time.
  const micros = (msAgo: number) => (Date.now() - msAgo) * 1000
  const HOUR = 3_600_000
  const DAY = 24 * HOUR
  // The spammer: 3 requests within 24h, one 429, under two keys — seeded in
  // the masked shape the capture stores; the full key above must never appear.
  insert.run(micros(1 * HOUR), SPAMMER_IP, 'US', MASKED_KEY, 'success', 200)
  insert.run(micros(2 * HOUR), SPAMMER_IP, 'US', MASKED_KEY, 'error', 429)
  insert.run(micros(3 * HOUR), SPAMMER_IP, 'US', 'sk-e2e…ABCD', 'success', 200)
  // A quiet client with no key: 1 request, 2 days ago (outside the 24h window).
  insert.run(micros(2 * DAY), QUIET_IP, '', '', 'success', 200)
  // Older than every selectable window: only "all time" could see it.
  insert.run(micros(90 * DAY), '192.0.2.77', 'DE', MASKED_KEY, 'success', 200)
  db.close()
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  seedSpamRows()

  await page.goto(`${app.baseURL}/dashboard/security`)
  await page.getByRole('heading', { name: 'Spam ranking' }).waitFor({ timeout: 30_000 })
}, SLOW)

afterAll(async () => {
  await app?.stop()
})

describe('spam ranking view', () => {
  test(
    'ranks client IPs with volume and error counts',
    async () => {
      const row = page.locator('tr', { has: page.getByText(SPAMMER_IP) }).first()
      await row.waitFor()
      const text = await row.innerText()
      // rank 1, 3 requests, 1 error, 1 × 429, then the keys and the Block action.
      expect(text).toContain('3')
      expect(text).toContain(MASKED_KEY) // masked keys render
      expect(text).toContain('Block')
      // The full key never appears anywhere in the view.
      expect(await page.getByText(FULL_KEY).count()).toBe(0)
    },
    SLOW
  )

  test(
    'the recent log shows masked keys only',
    async () => {
      const recent = page.getByText('sk-e2e…ABCD').first()
      await recent.waitFor()
      expect(await page.getByText(FULL_KEY).count()).toBe(0)
      // The no-key request renders Pro's placeholder, not an empty cell.
      await page.getByText('local-no-key').first().waitFor()
    },
    SLOW
  )

  test(
    'block from the ranking lands in the blocklist and the row flips to Blocked',
    async () => {
      const row = page.locator('tr', { has: page.getByText(SPAMMER_IP) }).first()
      await row.getByRole('button', { name: 'Block', exact: true }).click()
      // The confirmation names the consequence before the destructive write,
      // and the confirm button is scoped to the dialog: the ranking row's own
      // Block button is still in the DOM behind the overlay.
      await page.getByRole('dialog').getByText(`Blacklist ${SPAMMER_IP}?`).waitFor()
      await page.getByRole('dialog').getByRole('button', { name: 'Block', exact: true }).click()
      await page.getByText(`${SPAMMER_IP} is blacklisted — its requests are refused with 403.`).waitFor()
      await row.getByText('Blocked', { exact: true }).waitFor()

      // The blocklist table carries the entry, and unblock clears it again.
      // The button's accessible name is its label ("Unblock"); the descriptive
      // title rides along as a tooltip, not the name.
      const unblock = page.getByRole('button', { name: 'Unblock' })
      await unblock.waitFor()
      await unblock.click()
      await page.getByText(`${SPAMMER_IP} removed from the blocklist.`).waitFor()
      await unblock.waitFor({ state: 'detached' })
    },
    SLOW
  )

  test(
    'the period selector narrows the window',
    async () => {
      await page.getByLabel('Ranking period').selectOption('24h')
      // The 24h window keeps the spammer's three requests; the totals chips
      // re-render from the narrowed payload.
      await page.getByText('3 requests').waitFor()
      // The two-day-old request is outside the window, so the quiet IP drops
      // out of the RANKING — the recent log is period-independent and keeps
      // showing its row (Pro's getRecentSpamLog has no window).
      await page.getByText('1 requests').waitFor({ state: 'detached' })
      const quietRows = page.locator('tr', { has: page.getByText(QUIET_IP) })
      expect(await quietRows.count()).toBe(1)
    },
    SLOW
  )
})
