/**
 * Provider model rows on a phone-width viewport.
 *
 * The row used to put every action icon beside the model id, so on a 353px
 * viewport the id chip only had room for the repeated provider prefix
 * ("autocla…") and the model was unidentifiable. The row now puts the actions
 * on their own line and drops the prefix from the visible chip on mobile; the
 * copy button still carries the routable id.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20481
const PROVIDER = 'autoclaw'
const VIEWPORT = { width: 353, height: 784 }

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await page.setViewportSize(VIEWPORT)
  await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER}`)
  await page.locator('code').first().waitFor({ state: 'visible' })
}, 90_000)

afterAll(async () => {
  await app.stop()
})

describe('provider model rows on a phone viewport', () => {
  test('no model id chip truncates', async () => {
    const chips = await page.$$eval(
      'code',
      (codes, provider) =>
        codes
          .filter((c) => (c.textContent ?? '').trim().startsWith(`${provider}/`))
          .map((c) => ({
            text: (c.textContent ?? '').trim(),
            clientWidth: c.clientWidth,
            scrollWidth: c.scrollWidth,
          })),
      PROVIDER,
    )
    expect(chips.length).toBeGreaterThan(0)
    for (const chip of chips) {
      expect(chip.scrollWidth, `${chip.text} is clipped`).toBeLessThanOrEqual(chip.clientWidth + 1)
    }
  })

  test('a row keeps its content inside its border', async () => {
    const overflowing = await page.$$eval(
      'code',
      (codes, provider) => {
        const rows = codes
          .filter((c) => (c.textContent ?? '').trim().startsWith(`${provider}/`))
          .map((c) => c.closest('div.group') as HTMLElement | null)
          .filter((row): row is HTMLElement => row !== null)
        return rows.flatMap((row) => {
          const rect = row.getBoundingClientRect()
          return Array.from(row.querySelectorAll('*')).flatMap((node) => {
            // The row carries hover tooltips positioned outside the text flow;
            // they are invisible until hovered and must not count as overflow.
            const style = getComputedStyle(node)
            if (style.position === 'absolute' || style.display === 'none') return []
            const box = node.getBoundingClientRect()
            return box.right > rect.right + 1 || box.left < rect.left - 1
              ? [{ tag: node.tagName, cls: (node as HTMLElement).className?.toString().slice(0, 60) }]
              : []
          })
        })
      },
      PROVIDER,
    )
    expect(overflowing).toEqual([])
  })
})
