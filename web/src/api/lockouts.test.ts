import { afterEach, describe, expect, it } from 'bun:test'
import { api } from './client'

// Login lockouts read (issue #2660). The endpoint is always-protected
// server-side, so an install whose dashboard is open without a session answers
// 401. The read must degrade to an empty list instead of throwing — a throw
// would reach the global unauthorized handler and bounce the operator off the
// Security tab, the same degradation the TOTP status read uses.

const realFetch = globalThis.fetch

function withFetch(handler: (input: string, init?: RequestInit) => Response | Promise<Response>) {
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) =>
    handler(String(input), init)) as typeof fetch
}

afterEach(() => {
  globalThis.fetch = realFetch
})

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

describe('login lockouts read', () => {
  it('maps the lockouts list on 200', async () => {
    withFetch((input) => {
      expect(input).toBe('/api/security/lockouts')
      return jsonResponse(200, {
        lockouts: [
          {
            ip: '203.0.113.7',
            fails: 5,
            lockLevel: 2,
            lockUntil: '2026-12-23T00:00:00Z',
            lastFailAt: '2026-12-22T23:59:00Z',
          },
        ],
      })
    })
    const res = await api.getLoginLockouts()
    expect(res.lockouts).toHaveLength(1)
    expect(res.lockouts[0]).toEqual({
      ip: '203.0.113.7',
      fails: 5,
      lockLevel: 2,
      lockUntil: '2026-12-23T00:00:00Z',
      lastFailAt: '2026-12-22T23:59:00Z',
    })
  })

  it('degrades to an empty list when the gate answers 401', async () => {
    withFetch(() => jsonResponse(401, { error: 'Unauthorized' }))
    expect(await api.getLoginLockouts()).toEqual({ lockouts: [] })
  })

  it('degrades to an empty list on a network failure', async () => {
    withFetch(() => {
      throw new Error('network down')
    })
    expect(await api.getLoginLockouts()).toEqual({ lockouts: [] })
  })
})