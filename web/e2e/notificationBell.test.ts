/**
 * Issue #2664: the trust-inbox bell. The dashboard TopBar gains a
 * notifications button that badges the unread count of the durable
 * notification inbox and lists its events in a panel.
 *
 * Driven against the real gateway binary: the inbox starts empty (no badge),
 * a seeded unread event badges "1" and lists in the panel, and marking all
 * read clears the badge.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'

import { startDashboard } from './harness'

const SLOW = 30_000
let app: ReturnType<typeof startDashboard> extends Promise<infer T> ? T : never

beforeAll(async () => {
  app = await startDashboard(20500)
  await app.page.goto(`${app.baseURL}/dashboard/endpoint`)
  await app.page.getByRole('heading', { name: 'Endpoint' }).first().waitFor({ timeout: SLOW })
}, 60_000)

afterAll(async () => {
  await app.stop()
})

/** Seeds one unread event through the same endpoint the producers use. */
async function seedUnreadEvent(title: string): Promise<void> {
  const seeded = await app.page.evaluate(async (t) => {
    const res = await fetch('/api/notifications', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        action: 'event',
        kind: 'job',
        level: 'warn',
        subject: 'e2e-run',
        title: t,
      }),
    })
    return res.json()
  }, title)
  expect(seeded.ok).toBe(true)
}

describe('trust-inbox bell', () => {
  test('starts empty: bell without a badge and an empty panel', async () => {
    const page = app.page
    await page.getByRole('button', { name: 'Notifications' }).click()
    await expect(page.getByText("You're all caught up")).toBeTruthy()
    expect(await page.locator('[data-testid="notif-unread-badge"]').count()).toBe(0)
    await page.keyboard.press('Escape')
  }, SLOW)

  test('badges the unread count and lists the event', async () => {
    const page = app.page
    await seedUnreadEvent('E2E trust event: quota warning')

    // Opening the bell refreshes the count, so the badge needs no wait for
    // the 30s poll.
    await page.getByRole('button', { name: 'Notifications' }).click()
    const badge = page.locator('[data-testid="notif-unread-badge"]')
    await badge.waitFor({ timeout: SLOW })
    expect(await badge.textContent()).toBe('1')
    await expect(page.getByText('E2E trust event: quota warning')).toBeTruthy()

    // Mark all read: the badge disappears and the panel keeps the history.
    await page.getByRole('button', { name: 'Mark all read' }).click()
    await badge.waitFor({ state: 'hidden', timeout: SLOW })
    await expect(page.getByText('E2E trust event: quota warning')).toBeTruthy()
    await page.keyboard.press('Escape')
  }, SLOW)
})
