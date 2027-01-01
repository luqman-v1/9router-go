/**
 * Persona preset delivery controls (position + mode), driven in Chromium.
 * Creates a preset with defaults, edits it to system+chat, and checks both PUT
 * payloads and the re-opened form. `E2E_BASE=1` captures the modal on the base
 * binary (which has no selects) for the §6.H.3 before image.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { startDashboard, type Dashboard } from './harness'
const PORT = 20524
const SHOTS = join(resolve(import.meta.dirname, '..', '..'), 'docs', 'screenshots')
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'
const BASE = process.env.E2E_BASE === '1'
const SLOW = 60_000
let app: Dashboard

async function saveAndPayload(): Promise<Record<string, unknown>> {
  const page = app.page
  const req = page.waitForRequest((r) => r.method() === 'PUT' && r.url().includes('/api/jailbreak/presets'))
  await page.getByRole('button', { name: 'Save', exact: true }).click()
  await page.getByRole('button', { name: 'Save', exact: true }).waitFor({ state: 'detached' })
  return JSON.parse((await req).postData() || '{}')
}
beforeAll(async () => {
  app = await startDashboard(PORT)
  const page = app.page
  await page.goto(`${app.baseURL}/dashboard/endpoint`)
  await page.evaluate(async (base) => {
    await fetch(`${base}/api/settings`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ navVisibility: { hidden: [], order: [] } }),
    })
  }, app.baseURL)
  await page.goto(`${app.baseURL}/dashboard/jailbreak`)
  await page.waitForLoadState('domcontentloaded')
}, SLOW)
afterAll(async () => {
  await app?.stop()
})
describe('jailbreak preset delivery controls', () => {
  test('editor exposes position/mode, coerces chat+append and submits both fields', async () => {
    const page = app.page
    await page.getByRole('button', { name: 'New preset' }).click()
    await page.locator('input[placeholder="Expert Coder"]').fill('E2E Delivery')
    await page.locator('input[placeholder="expert-coder"]').fill('e2e-delivery')
    await page.getByLabel('Preset prompt').fill('E2E delivery prompt.')
    const dialog = page.getByRole('dialog')
    if (BASE) {
      if (CAPTURE) {
        mkdirSync(SHOTS, { recursive: true })
        await dialog.screenshot({ path: join(SHOTS, '3208-jailbreak-delivery-before.png') })
      }
      return
    }
    const position = page.getByLabel('Prompt position')
    const mode = page.getByLabel('Prompt mode')
    await position.waitFor({ timeout: 5000 })
    expect(await position.locator('option[value="system"]').count()).toBe(1)
    expect(await position.locator('option[value="append"]').count()).toBe(1)
    expect(await mode.locator('option[value="chat"]').count()).toBe(1)
    await position.selectOption('append')
    expect(await position.inputValue()).toBe('append')
    await mode.selectOption('chat')
    expect(await position.inputValue()).toBe('')
    expect(await position.locator('option[value="append"]').evaluate((el) => (el as HTMLOptionElement).disabled)).toBe(true)
    if (CAPTURE) {
      mkdirSync(SHOTS, { recursive: true })
      await dialog.screenshot({ path: join(SHOTS, '3208-jailbreak-delivery-after.png') })
    }
    await mode.selectOption('')
    expect(await saveAndPayload()).toMatchObject({ position: '', mode: '' })
    await page.getByRole('button', { name: 'Edit E2E Delivery' }).click()
    await page.getByLabel('Prompt position').selectOption('system')
    await page.getByLabel('Prompt mode').selectOption('chat')
    expect(await saveAndPayload()).toMatchObject({ position: 'system', mode: 'chat' })
    await page.getByRole('button', { name: 'Edit E2E Delivery' }).click()
    expect(await page.getByLabel('Prompt position').inputValue()).toBe('system')
    expect(await page.getByLabel('Prompt mode').inputValue()).toBe('chat')
    expect(await page.getByLabel('Prompt position').locator('option[value="append"]').evaluate((el) => (el as HTMLOptionElement).disabled)).toBe(true)
  }, SLOW)
})
