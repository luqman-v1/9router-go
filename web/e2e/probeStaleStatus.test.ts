/**
 * A passed Check All probe must not stay green after a real request to the
 * same model fails.
 *
 * Verified live divergence this pins: a short probe (`hi`, max_tokens=1024)
 * can return 200 while a subsequent long `/v1/chat/completions` request to
 * the same provider/model returns 429 free_tier_quota_exhausted. The probe
 * verdict itself is correct — the failure is that the dashboard kept showing
 * it as current. Real request outcomes are already persisted per
 * provider/model in requestDetails (the same rows behind
 * `/api/usage/request-details`), so the panel now overlays the latest real
 * outcome on the probe verdict instead of inventing telemetry.
 *
 * The fake upstream reproduces the divergence without any live provider
 * call: short probe bodies succeed, long bodies get the free-tier 429.
 * `CAPTURE_SCREENSHOTS=1` writes before/after row captures (§6.H.3).
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Page } from '@playwright/test'
import { startDashboard, type Dashboard } from './harness'

const PORT = 20497
const UPSTREAM_PORT = 20498
const REPO_ROOT = resolve(import.meta.dirname, '..', '..')
const SHOTS = join(REPO_ROOT, 'docs', 'screenshots')
const CAPTURE = process.env.CAPTURE_SCREENSHOTS === '1'

const PROVIDER = 'deepseek'
const MODEL = 'deepseek-chat'

let app: Dashboard
let page: Page
let stopUpstream: (() => void) | undefined
let clientToken = ''

/** Element-scoped capture: the row box padded to include the chip. */
async function captureRow(name: string) {
  if (!CAPTURE) return
  mkdirSync(SHOTS, { recursive: true })
  const code = page.locator('code', { hasText: MODEL }).first()
  await code.scrollIntoViewIfNeeded()
  // Element-scoped capture of the whole model card (border + chip), not just
  // the <code> text node, so the before/after diff is actually visible.
  const card = code.locator('xpath=ancestor::div[contains(@class,"rounded-lg") and contains(@class,"border")][1]')
  await card.screenshot({ path: join(SHOTS, name) })
}

beforeAll(async () => {
  const server = Bun.serve({
    port: UPSTREAM_PORT,
    async fetch(req) {
      const url = new URL(req.url)
      if (!url.pathname.endsWith('/chat/completions')) {
        return new Response('not found', { status: 404 })
      }
      let content = ''
      try {
        const body = (await req.clone().json()) as { messages?: { content?: unknown }[] }
        content = String(body.messages?.[0]?.content ?? '')
      } catch {}
      // The probe asks "hi"; real work is long. Same split as the verified
      // live case: the short probe passes, the long request is refused.
      if (content.length > 50) {
        return new Response(
          JSON.stringify({
            error: { message: 'free_tier_quota_exhausted for this model', type: 'rate_limit_error' },
          }),
          { status: 429, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(
        JSON.stringify({
          id: 'chatcmpl-probe',
          object: 'chat.completion',
          model: MODEL,
          choices: [
            { index: 0, message: { role: 'assistant', content: 'hello' }, finish_reason: 'stop' },
          ],
          usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    },
  })
  stopUpstream = () => {
    void server.stop(true)
  }

  app = await startDashboard(PORT)
  page = app.page

  const conn = await page.request.post(`${app.baseURL}/api/connections`, {
    data: {
      provider: PROVIDER,
      name: 'e2e-probe-stale',
      apiKey: 'e2e-dummy-key',
      authType: 'apiKey',
      isActive: 1,
      data: {
        apiKey: 'e2e-dummy-key',
        baseUrl: `http://127.0.0.1:${UPSTREAM_PORT}/chat/completions`,
      },
    },
  })
  if (!conn.ok()) {
    throw new Error(`seed connection failed: ${conn.status()} ${await conn.text()}`)
  }

  const key = await page.request.post(`${app.baseURL}/api/keys`, {
    data: { name: 'e2e-probe-stale-key' },
  })
  if (!key.ok()) {
    throw new Error(`seed api key failed: ${key.status()} ${await key.text()}`)
  }
  const keyBody = await key.json()
  clientToken = keyBody.key ?? keyBody.token ?? keyBody.apiKey ?? ''
  if (!clientToken) {
    throw new Error('seeded api key carried no token in the response')
  }
}, 120_000)

afterAll(async () => {
  await app?.stop()
  stopUpstream?.()
})

describe('Check All probe status vs real request outcome', () => {
  test('probe pass turns stale when a later real request to the same model fails', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${PROVIDER}`)
    await page.waitForLoadState('networkidle')

    // Wait for the model list to render before probing, otherwise the
    // sweep has nothing to run and no verdict lands.
    await page.waitForFunction(
      (model) => [...document.querySelectorAll('code')].some((el) => el.textContent?.includes(model)),
      MODEL,
      { timeout: 30_000 },
    )
    // Run the sweep. The fake upstream passes every short probe. #2070
    // moved the bulk actions into the "Model actions" menu, so open it
    // first — the sweep item does not exist in the DOM while closed.
    await page.getByRole('button', { name: 'Model actions' }).click()
    await page.getByRole('menuitem', { name: /Check All Models/ }).click()

    // Probe verdict lands: green check on the row, and no stale chip yet —
    // a probe's own rows must never paint the row stale.
    const chip = page.getByTestId('latest-request-failed')
    // The probe must actually have landed as green, and no stale chip may
    // exist yet — otherwise the test is proving nothing about the before
    // state. Do not swallow this assertion.
    await page.waitForFunction(
      (model) => {
        const code = [...document.querySelectorAll('code')].find((el) =>
          el.textContent?.includes(model),
        )
        const card = code?.closest('.group')
        if (!card) return false
        const isGreen = card.className.includes('border-green-500')
        const hasNoStaleChip = !card.querySelector('[data-testid="latest-request-failed"]')
        return isGreen && hasNoStaleChip
      },
      MODEL,
      { timeout: 30_000 },
    )
    expect(await chip.count()).toBe(0)
    await captureRow('probe-stale-status-before.png')

    // A real, long request to the same model: refused with the free-tier 429.
    const res = await page.request.post(`${app.baseURL}/v1/chat/completions`, {
      headers: { Authorization: `Bearer ${clientToken}` },
      data: {
        model: `${PROVIDER}/${MODEL}`,
        messages: [{ role: 'user', content: 'x'.repeat(200) }],
      },
    })
    expect(res.status()).toBe(429)

    // The row must now say the probe is stale — the green check alone is a
    // lie about current usability. Poll covers the panel's refresh cadence.
    await page.waitForFunction(
      () => !!document.querySelector('[data-testid="latest-request-failed"]'),
      undefined,
      { timeout: 20_000 },
    )
    expect(await chip.count()).toBe(1)
    expect(await chip.first().textContent()).toMatch(/Last failed/)
    await captureRow('probe-stale-status-after.png')

    // Attribution: exactly one row carries the chip, the one naming MODEL.
    expect(await chip.count()).toBe(1)
    const rowText = await chip.evaluate((el) => {
      let node: HTMLElement | null = el
      while (node && !node.textContent?.includes('deepseek-chat')) node = node.parentElement
      return node?.textContent ?? ''
    })
    expect(rowText).toContain(MODEL)
  }, 90_000)
})
