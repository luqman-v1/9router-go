/**
 * Provider connection lists with hundreds of rows: bulk API-key import, single
 * and group on/off switches, and quota reads. The assertions are on the requests the browser
 * sends and on what the operator sees, because the regression was a flood of
 * per-row requests that no unit test of a helper could show.
 */
import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import type { Page, Request } from '@playwright/test'

import { startDashboard, type Dashboard } from './harness'

const SLOW = 60_000
const PROVIDERS = ['tokenharbor', 'groq']

let app: Dashboard
let page: Page

async function seed(provider: string, count: number, active: boolean): Promise<void> {
  const res = await page.request.post(`${app.baseURL}/api/connections/bulk`, {
    data: {
      connections: Array.from({ length: count }, (_, i) => ({
        provider,
        name: `${provider}-${i + 1}`,
        apiKey: `sk-e2e-${provider}-${i + 1}`,
        testStatus: 'unknown',
      })),
    },
  })
  expect(res.ok()).toBe(true)
  if (active) return
  const list = (await (await page.request.get(`${app.baseURL}/api/connections`)).json()) as {
    connections?: { id: string; provider: string }[]
  } | { id: string; provider: string }[]
  const rows = Array.isArray(list) ? list : (list.connections ?? [])
  for (const row of rows.filter((r) => r.provider === provider)) {
    await page.request.put(`${app.baseURL}/api/connections/${row.id}`, { data: { isActive: 0 } })
  }
}

async function untilCount(urls: string[], match: (u: string) => boolean, count: number): Promise<void> {
  const deadline = Date.now() + 15_000
  while (urls.filter(match).length < count && Date.now() < deadline) await page.waitForTimeout(100)
  // A short settle window so an unexpected extra request is counted too.
  await page.waitForTimeout(300)
}

function writes(): { urls: string[]; stop: () => void } {
  const urls: string[] = []
  const onRequest = (r: Request) => {
    if (r.url().includes('/api/connections') && r.method() !== 'GET') urls.push(`${r.method()} ${new URL(r.url()).pathname}`)
  }
  page.on('request', onRequest)
  return { urls, stop: () => page.off('request', onRequest) }
}

beforeAll(async () => {
  app = await startDashboard(20475)
  page = app.page
}, SLOW)

afterAll(async () => {
  await app.stop()
})

describe.each(PROVIDERS)('%s connections', (provider) => {
  test('bulk add sends one request per 100 keys and marks the rows unverified', async () => {
    await page.goto(`${app.baseURL}/dashboard/providers/${provider}`)
    await page.getByRole('button', { name: /Add Connection|^Add$/ }).first().click()
    await page.getByRole('button', { name: 'Bulk Add' }).click()
    const seen = writes()
    await page
      .getByLabel('Keys to import')
      .fill(Array.from({ length: 120 }, (_, i) => `bulk-${i + 1}|sk-bulk-${provider}-${i + 1}`).join('\n'))
    await page.getByRole('button', { name: 'Add All Keys' }).click()
    await page.getByText('120 added. 0 failed.').waitFor()
    seen.stop()
    expect(seen.urls.filter((u) => u === 'POST /api/connections/bulk')).toHaveLength(2)
    expect(seen.urls.filter((u) => u === 'POST /api/connections')).toHaveLength(0)
    await page.getByRole('button', { name: 'Done' }).click()
    await page.getByText('unverified').first().waitFor()
  }, SLOW)

  test('one switch writes once and the group off switch writes only the rows that are on', async () => {
    await seed(provider, 5, false)
    await page.goto(`${app.baseURL}/dashboard/providers/${provider}`)
    const toggles = page.getByRole('switch', { name: 'Toggle connection active' })
    await toggles.first().waitFor()

    const single = writes()
    const before = await toggles.first().getAttribute('aria-checked')
    await toggles.first().click()
    await page.waitForFunction(
      (was) => document.querySelector('[aria-label="Toggle connection active"]')?.getAttribute('aria-checked') !== was,
      before,
    )
    await untilCount(single.urls, (u) => u.startsWith('PUT '), 1)
    single.stop()
    expect(single.urls.filter((u) => u.startsWith('PUT '))).toHaveLength(1)

    const checked = await page.locator('[aria-label="Toggle connection active"][aria-checked="true"]').count()
    const group = writes()
    await page.locator('button[role="switch"][title$="all connections for this provider"]').click()
    await page.waitForFunction(
      (n) => document.querySelectorAll('[aria-label="Toggle connection active"][aria-checked="true"]').length === n,
      0,
    )
    await untilCount(group.urls, (u) => u.startsWith('PUT '), checked)
    group.stop()
    expect(group.urls.filter((u) => u.startsWith('PUT '))).toHaveLength(checked)
  }, SLOW)
})

test('quota reads go only to visible active eligible rows', async () => {
  const create = async (provider: string, name: string): Promise<string> => {
    const res = await page.request.post(`${app.baseURL}/api/connections`, {
      data: { provider, authType: 'apikey', name, apiKey: `sk-e2e-${name}`, testStatus: 'active' },
    })
    expect(res.ok()).toBe(true)
    return ((await res.json()) as { id: string }).id
  }
  // deepseek API keys are usage-eligible; tokenharbor rows are not.
  const active = [await create('deepseek', 'quota-a'), await create('deepseek', 'quota-b')]
  const inactive = await create('deepseek', 'quota-off')
  await page.request.put(`${app.baseURL}/api/connections/${inactive}`, { data: { isActive: 0 } })
  await create('tokenharbor', 'quota-ineligible')

  const usageIds: string[] = []
  const onRequest = (r: Request) => {
    const path = new URL(r.url()).pathname
    const id = path.slice('/api/usage/'.length)
    // Per-connection quota reads only; /api/usage/request-details is another view.
    if (r.method() === 'GET' && /^[0-9a-f-]{36}$/.test(id)) usageIds.push(id)
  }
  page.on('request', onRequest)
  try {
    await page.goto(`${app.baseURL}/dashboard/providers/deepseek`)
    await page.getByRole('switch', { name: 'Toggle connection active' }).first().waitFor()
    await untilCount(usageIds, () => true, active.length)
    expect([...usageIds].sort()).toEqual([...active].sort())

    usageIds.length = 0
    await page.goto(`${app.baseURL}/dashboard/providers/tokenharbor`)
    await page.getByRole('switch', { name: 'Toggle connection active' }).first().waitFor()
    await page.waitForTimeout(1_000)
    expect(usageIds).toEqual([])
  } finally {
    page.off('request', onRequest)
  }
}, SLOW)
