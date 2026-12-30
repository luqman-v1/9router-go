import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20579
const TIMEOUT = 90_000
const NAME = 'e2e-combo-thinking'
let app: Dashboard
let page: Page
let capsRequests = 0

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  const created = await page.request.post(`${app.baseURL}/api/combos`, {
    data: { name: NAME, kind: 'llm', models: ['ds/deepseek-reasoner(fast,high)', 'ds/deepseek-chat(8192)', 'ds/deepseek-auto(auto)', 'ds/deepseek-tier(fast)', 'ds/live-only', 'unknown/model(mystery)'], strategy: 'fallback' },
  })
  if (!created.ok()) throw new Error(`seed combo: ${created.status()} ${await created.text()}`)
  await page.route('**/api/models/caps?provider=ds', (route) => {
    capsRequests++
    if (capsRequests === 1) return route.fulfill({ status: 503, body: 'temporary failure' })
    return route.fulfill({
      json: { provider: 'deepseek', caps: {
        'deepseek-reasoner': { reasoning: true, thinkingLevels: ['low', 'high'] },
        'deepseek-chat': { reasoning: true, thinkingLevels: ['low', 'high'] },
        'deepseek-auto': { reasoning: true, thinkingLevels: ['low', 'high'] },
        'deepseek-tier': { reasoning: true, thinkingLevels: ['low', 'high'] },
      } },
    })
  })
  await page.route('**/api/models/caps?provider=unknown', (route) => route.fulfill({ json: { provider: 'unknown', caps: {} } }))
  await page.goto(`${app.baseURL}/dashboard/combos`)
  const card = page.locator('div.rounded-\\[14px\\]').filter({ hasText: NAME })
  await card.waitFor({ timeout: TIMEOUT })
  await card.getByRole('button', { name: 'Combo actions' }).first().click()
  await page.getByRole('menuitem', { name: 'Edit' }).click()
}, TIMEOUT)

afterAll(async () => { if (app) await app.stop() })

describe('combo thinking selector', () => {
  test('uses reported levels and preserves tier and opaque suffixes on save', async () => {
    const dialog = page.getByRole('dialog').filter({ hasText: 'Edit Combo' }).first()
    const retry = dialog.getByLabel('Retry thinking capabilities for ds/deepseek-reasoner(fast,high)')
    await retry.waitFor({ timeout: TIMEOUT })
    await page.waitForTimeout(500)
    expect(capsRequests).toBe(1)
    await retry.click()
    const selector = dialog.getByLabel('Thinking level for ds/deepseek-reasoner(fast,high)')
    await selector.waitFor({ timeout: TIMEOUT })
    expect(capsRequests).toBe(2)
    for (const width of [1280, 390]) {
      await page.setViewportSize({ width, height: 900 })
      const bounds = await dialog.getByRole('textbox').filter({ hasText: 'ds/deepseek-reasoner(fast,high)' }).evaluate((element) => {
        const row = element.parentElement!
        const text = element.querySelector('code span:last-child')!
        const range = document.createRange()
        range.selectNodeContents(text)
        const box = element.getBoundingClientRect()
        const rowBox = row.getBoundingClientRect()
        return {
          fits: element.scrollWidth <= element.clientWidth && [...range.getClientRects()].every((rect) =>
            rect.left >= box.left && rect.right <= box.right && rect.top >= box.top && rect.bottom <= box.bottom),
          rowFits: rowBox.left >= 0 && rowBox.right <= window.innerWidth && row.scrollWidth <= row.clientWidth,
        }
      })
      expect(bounds).toEqual({ fits: true, rowFits: true })
    }
    await page.setViewportSize({ width: 1280, height: 900 })
    expect(await selector.locator('option').allTextContents()).toEqual(['Tier only (client thinking not inherited)', 'Thinking: Auto', 'Thinking: low', 'Thinking: high'])
    expect(await selector.locator('option[value=""]').isEnabled()).toBe(true)
    const tierSelector = dialog.getByLabel('Thinking level for ds/deepseek-tier(fast)')
    expect(await tierSelector.inputValue()).toBe('')
    expect(await tierSelector.locator('option[value=""]').isEnabled()).toBe(true)
    const autoSelector = dialog.getByLabel('Thinking level for ds/deepseek-auto(auto)')
    expect(await autoSelector.inputValue()).toBe('auto')
    expect(await dialog.getByText('Thinking capabilities unavailable').count()).toBe(2)
    await autoSelector.selectOption('')
    const inheritSelector = dialog.getByLabel('Thinking level for ds/deepseek-auto')
    expect(await inheritSelector.inputValue()).toBe('')
    await inheritSelector.selectOption('auto')
    expect(await dialog.getByLabel('Thinking level for ds/deepseek-chat(8192)').count()).toBe(0)
    expect(await dialog.getByLabel('Thinking level for unknown/model(mystery)').count()).toBe(0)
    await selector.selectOption('low')
    const updatedSelector = dialog.getByLabel('Thinking level for ds/deepseek-reasoner(fast,low)')
    await updatedSelector.selectOption('')
    expect(await dialog.getByLabel('Thinking level for ds/deepseek-reasoner(fast)').inputValue()).toBe('')
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
    await dialog.waitFor({ state: 'hidden', timeout: TIMEOUT })
    const response = await page.request.get(`${app.baseURL}/api/combos`)
    expect(response.ok()).toBe(true)
    const body = await response.json()
    const combo = body.find((item: { name: string }) => item.name === NAME)
    expect(JSON.parse(combo.models)).toEqual(['ds/deepseek-reasoner(fast)', 'ds/deepseek-chat(8192)', 'ds/deepseek-auto(auto)', 'ds/deepseek-tier(fast)', 'ds/live-only', 'unknown/model(mystery)'])
  }, TIMEOUT)
})
