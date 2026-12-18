import { afterEach, describe, expect, it } from 'bun:test'
import { api } from './client'
import type { TotpSetupResponse } from './types'

// TOTP second-factor endpoints (issue #2663). These are thin fetch wrappers,
// so the tests pin the response mapping: the setup payload is shown once, and
// a failure never reads as success.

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

describe('TOTP endpoints', () => {
  it('maps the status response and defaults to disabled when the gate answers 401', async () => {
    withFetch(() => jsonResponse(200, { enabled: true, backupCodesRemaining: 7, hasPendingSetup: true }))
    expect(await api.totpStatus()).toEqual({ enabled: true, backupCodesRemaining: 7, hasPendingSetup: true })

    withFetch(() => jsonResponse(401, { error: 'Unauthorized' }))
    expect(await api.totpStatus()).toEqual({ enabled: false, backupCodesRemaining: 0, hasPendingSetup: false })
  })

  it('maps the setup response fields verbatim', async () => {
    withFetch((input) => {
      expect(input).toBe('/api/auth/totp')
      return jsonResponse(200, {
        secret: 'GEXDGMBOGEZA',
        otpauthUrl: 'otpauth://totp/9Router:9Router?secret=GEXDGMBOGEZA',
        backupCodes: ['AB2C-3D4E', 'FG5H-6J7K'],
      })
    })
    const res = await api.totpAction('setup')
    expect(res.success).toBe(true)
    const setup = res.setup as TotpSetupResponse
    expect(setup.secret).toBe('GEXDGMBOGEZA')
    expect(setup.otpauthUrl).toContain('otpauth://totp/')
    expect(setup.backupCodes).toEqual(['AB2C-3D4E', 'FG5H-6J7K'])
  })

  it('surfaces the server error text on a rejected enable', async () => {
    withFetch(() => jsonResponse(401, { error: 'Invalid authenticator code' }))
    const res = await api.totpAction('enable', '000000')
    expect(res.success).toBe(false)
    expect(res.error).toBe('Invalid authenticator code')
  })

  it('returns success with the enabled flag on disable', async () => {
    withFetch(() => jsonResponse(200, { enabled: false }))
    const res = await api.totpAction('disable', 'AB2C-3D4E')
    expect(res.success).toBe(true)
    expect(res.enabled).toBe(false)
  })

  it('treats a network failure as a failed action, not a throw', async () => {
    globalThis.fetch = (() => Promise.reject(new Error('network down'))) as typeof fetch
    const res = await api.totpAction('setup')
    expect(res.success).toBe(false)
    expect(res.error).toBe('network down')
  })
})
