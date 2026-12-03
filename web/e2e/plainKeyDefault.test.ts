/**
 * The create-key dialog must start from a plain key.
 *
 * The buyer presets pre-fill an allowlist, a spend cap and an expiry, and the
 * dialog used to open on the first preset. That silently issued an ordinary
 * key with a resale allowlist (deepseek-chat, gpt-5.5-mini, claude-sonnet), so
 * every model the operator actually served was denied and `/v1/models` came
 * back empty for that key.
 *
 * This drives the real dialog and reads the stored policy back through the same
 * dashboard API the key table uses: an unrestricted key must have no allowlist
 * rows, an empty `expiresAt`, and `access.restricted === false`.
 */

import { afterAll, beforeAll, describe, expect, test } from 'bun:test'

import { createKey, startDashboard, type Dashboard } from './harness'

const SLOW = 60_000

let app: Dashboard

beforeAll(async () => {
  app = await startDashboard(20541)
}, SLOW)

afterAll(async () => {
  await app?.stop()
})

describe('key creation default', () => {
  test('a new key is unrestricted and never expires', async () => {
    const name = await createKey(app.page, 'E2E Plain Default')

    const state = await app.page.evaluate(async (keyName: string) => {
      const rows = (await fetch('/api/keys').then((r) => r.json())) as Array<{
        id: string
        name: string
        access: { restricted: boolean; allow: string[] }
        expiresAt: string
      }>
      const key = rows.find((row) => row.name === keyName)
      if (!key) return null
      const policy = (await fetch(`/api/keys/${key.id}/models`).then((r) => r.json())) as {
        models: string[]
      }
      return { access: key.access, expiresAt: key.expiresAt, models: policy.models }
    }, name)

    expect(state).not.toBeNull()
    expect(state!.models).toEqual([])
    expect(state!.expiresAt).toBe('')
    expect(state!.access).toEqual({ restricted: false, allow: [] })
  }, SLOW)
})
