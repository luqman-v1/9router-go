/**
 * CLI tool model fields only suggest model ids the gateway can route right now,
 * and warn next to the field when a typed id resolves to a provider with no
 * active connection.
 *
 * Mirrors issue #2777: a custom Anthropic-compatible node holds the model the
 * operator wants under its own prefix, while the built-in deepseek provider has
 * no connection. Before this fix the form suggested nothing useful and accepted
 * `deepseek/...`, which then failed with 502 "no active connections".
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const PORT = 20555
const NODE_SUFFIX = 'e2emodelroute'
const PREFIX = 'e2eroute'
const MODEL_ID = 'deepseek-v4.1-flash-1214'

let app: Dashboard
let page: Page

beforeAll(async () => {
  app = await startDashboard(PORT)
  page = app.page
}, 60_000)

afterAll(async () => {
  await app.stop()
})

/** The CLI-tools card whose heading is exactly `name`. */
function card(name: string) {
  return page
    .getByRole('heading', { name, exact: true })
    .locator('xpath=ancestor::div[.//button[normalize-space(.)="Configure"]][1]')
}

describe('CLI tool model suggestions follow routable models', () => {
  test('suggests routable ids and warns on a disconnected provider', async () => {
    const nodeRes = await page.request.post(`${app.baseURL}/api/provider-nodes`, {
      data: {
        name: 'E2E DeepSeek Node',
        prefix: PREFIX,
        type: 'anthropic-compatible',
        baseUrl: 'https://api.example.com',
        urlSuffix: NODE_SUFFIX,
      },
    })
    expect(nodeRes.ok()).toBe(true)
    const nodeId = (await nodeRes.json()).node.id as string

    const modelRes = await page.request.post(`${app.baseURL}/api/models/custom`, {
      data: { providerAlias: nodeId, models: [{ id: MODEL_ID }] },
    })
    expect(modelRes.ok()).toBe(true)
    const connRes = await page.request.post(`${app.baseURL}/api/connections`, {
      data: { provider: nodeId, name: 'e2e-model-route', apiKey: 'sk-e2e', authType: 'apiKey', isActive: 1 },
    })
    expect(connRes.ok()).toBe(true)

    const routableRes = await page.request.get(`${app.baseURL}/api/models/routable`)
    expect(routableRes.ok()).toBe(true)
    const routable = (await routableRes.json()) as { models: string[] }
    expect(routable.models).toContain(`${PREFIX}/${MODEL_ID}`)
    expect(routable.models).not.toContain(`deepseek/${MODEL_ID}`)

    await page.goto(`${app.baseURL}/dashboard/cli-tools`)
    const piCard = card('Pi')
    await piCard.waitFor()
    await piCard.getByRole('button', { name: 'Configure' }).click()

    const dialog = page.locator('.fixed.inset-0')
    await dialog.waitFor({ timeout: 10_000 })
    const modelInput = dialog.locator('input[list="cli-tool-models-datalist"]').first()
    await modelInput.waitFor()

    const datalist = dialog.locator('datalist#cli-tool-models-datalist')
    await datalist.locator(`option[value="${PREFIX}/${MODEL_ID}"]`).waitFor({ state: 'attached', timeout: 10_000 })
    expect(await datalist.locator(`option[value="deepseek/${MODEL_ID}"]`).count()).toBe(0)

    await modelInput.fill(`deepseek/${MODEL_ID}`)
    const warning = dialog.locator('p[role="status"]')
    await warning.waitFor({ timeout: 10_000 })
    expect((await warning.textContent()) ?? '').toContain('Provider "deepseek" has no active connection')

    await modelInput.fill(`${PREFIX}/${MODEL_ID}`)
    await warning.waitFor({ state: 'detached', timeout: 10_000 })
  }, 60_000)
})
