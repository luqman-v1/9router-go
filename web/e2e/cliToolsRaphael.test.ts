import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20533
const REPO_ROOT = resolve(import.meta.dirname, '..', '..')
const SHOTS = join(REPO_ROOT, 'docs', 'screenshots')
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'
const BASE = process.env.E2E_BASE === '1'

let app: Dashboard
let page: Page
let seededKey = ''

function card(name: string) {
  return page.locator('[role="button"]').filter({ has: page.getByRole('heading', { name, exact: true }) })
}

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
  seededKey = await page.evaluate(async () => {
    const res = await fetch('/api/keys', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: 'E2E Raphael setup' }),
    })
    return (await res.json()).key as string
  })
  await page.goto(`${app.baseURL}/dashboard/cli-tools`)
  await card('Claude Code').waitFor()
}, 120_000)

afterAll(async () => {
  await app.stop()
})

describe('Raphael Agent CLI connection', () => {
  test('appears before Claude Code with its description and artwork', async () => {
    if (BASE) return
    const cards = page.locator('[role="button"][tabindex="0"]')
    await expect(cards.nth(0).getByRole('heading').innerText()).resolves.toBe('Raphael Agent')
    await expect(cards.nth(1).getByRole('heading').innerText()).resolves.toBe('Claude Code')
    await expect(card('Raphael Agent').innerText()).resolves.toContain(
      'Open-source autonomous AI agent for CLI, desktop, editors, and messaging',
    )

    const repoLink = card('Raphael Agent').getByRole('link', { name: 'Raphael Agent repository' })
    await expect(repoLink.getAttribute('href')).resolves.toBe('https://github.com/lw-xiong/raphael-agent')
    expect(await repoLink.isVisible()).toBe(true)

    const statuses = await page.evaluate(async () => {
      const res = await fetch('/api/cli-tools/all-statuses', { credentials: 'include' })
      return (await res.json()) as Record<string, { installed?: boolean } | null>
    })
    expect(statuses.raphael).not.toBeNull()
    expect(typeof statuses.raphael.installed).toBe('boolean')

    const img = card('Raphael Agent').locator('img').first()
    await img.evaluate(
      (el) =>
        new Promise<void>((resolve, reject) => {
          if ((el as HTMLImageElement).complete) return resolve()
          el.addEventListener('load', () => resolve(), { once: true })
          el.addEventListener('error', () => reject(new Error('Raphael artwork failed to load')), { once: true })
        }),
    )
    await expect(img.getAttribute('src')).resolves.toBe('/providers/raphael.png')
    expect(await img.evaluate((el) => (el as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)

    if (CAPTURE) {
      mkdirSync(SHOTS, { recursive: true })
      await page.screenshot({ path: join(SHOTS, 'cli-tools-raphael-after.png') })
    }
  }, 15_000)

  test('links the project and shows a pasteable custom-endpoint setup', async () => {
    if (BASE) return
    await card('Raphael Agent').click()
    const dialog = page.locator('.fixed.inset-0')
    await dialog.waitFor()
    const repo = dialog.getByRole('link', { name: 'Raphael Agent repository' })
    await expect(repo.getAttribute('href')).resolves.toBe('https://github.com/lw-xiong/raphael-agent')

    const text = (await dialog.innerText()).replace(/\s+/g, ' ')
    expect(text).toContain('raphael model')
    expect(text).toContain(`${app.baseURL}/v1`)
    expect(text).toContain(seededKey)
    expect(text).toContain('~/.raphael/config.yaml')
    expect(text).toContain('~/.raphael/.env')
    expect(text).toContain('OPENAI_API_KEY')
    expect(text).not.toContain('<your-9router-api-key>')
  })

  test('captures the base page without Raphael', async () => {
    const count = await card('Raphael Agent').count()
    if (BASE) {
      expect(count).toBe(0)
      if (CAPTURE) {
        mkdirSync(SHOTS, { recursive: true })
        await page.screenshot({ path: join(SHOTS, 'cli-tools-raphael-before.png') })
      }
    } else {
      expect(count).toBe(1)
    }
  })
})
