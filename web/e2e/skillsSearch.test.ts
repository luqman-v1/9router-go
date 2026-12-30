/**
 * The "Agent Skills on GitHub" card on the Skills tab, driven through the real
 * dashboard.
 *
 * The card is a visible UI change a green type-check does not prove
 * (AGENTS.md §6.H.3): this drives the built binary in Chromium, asserts the
 * card, search input and Search button render, and captures the card when
 * asked.
 *
 * The `before` state is the base binary with CAPTURE_SCREENSHOTS=1 E2E_BASE=1;
 * the base run skips the assertions (the card does not exist there) and
 * captures the Skills tab without it.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20493
const REPO_ROOT = resolve(import.meta.dirname, '..', '..')
const SHOTS = join(REPO_ROOT, 'docs', 'screenshots')
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'
const BASE = process.env.E2E_BASE === '1'

let app: Dashboard
let page: Page

/** The GitHub agent-skills card: the card whose heading is the marker. */
function ghCard(page: Page) {
  return page.locator('h2', { hasText: 'Agent Skills on GitHub' })
    .locator('xpath=ancestor::div[contains(@class,"rounded-")][1]')
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  await page.goto(`${app.baseURL}/dashboard/skills`)
  await page.waitForTimeout(1500)
}, 120_000)

afterAll(async () => {
  await app.stop()
})

describe('agent skills GitHub search card', () => {
  test('the card, search input and Search button render', async () => {
    if (BASE) return
    const card = ghCard(page)
    expect(await card.count()).toBe(1)
    expect(await card.locator('input[type="search"]').count()).toBe(1)
    expect(await card.getByRole('button', { name: 'Search' }).count()).toBe(1)
    if (CAPTURE) {
      mkdirSync(SHOTS, { recursive: true })
      await card.screenshot({ path: join(SHOTS, '1633-skills-github-card-after.png') })
    }
  })

  test('the card is absent on the base build', async () => {
    const count = await ghCard(page).count()
    if (BASE) {
      expect(count).toBe(0)
      mkdirSync(SHOTS, { recursive: true })
      await page.screenshot({ path: join(SHOTS, '1633-skills-github-card-before.png'), fullPage: true })
    } else {
      expect(count).toBe(1)
    }
  })
})
