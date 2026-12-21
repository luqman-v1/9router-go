import { afterEach, describe, expect, test } from 'bun:test'
import poolsEndpoints from './pools'

describe('getProxyPools', () => {
  const originalFetch = globalThis.fetch

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  test('a 500 rejects instead of resolving to an empty list', async () => {
    globalThis.fetch = async () => new Response('boom', { status: 500 })
    await expect(poolsEndpoints.getProxyPools()).rejects.toThrow('boom')
  })

  test('a genuine empty 200 still resolves to []', async () => {
    globalThis.fetch = async () => Response.json({ proxyPools: [] })
    expect(await poolsEndpoints.getProxyPools()).toEqual([])
  })
})
