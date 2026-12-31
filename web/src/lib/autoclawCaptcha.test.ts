import { afterEach, describe, expect, test } from 'bun:test'
import { runAutoclawCaptcha } from './autoclawCaptcha'

class FakeElement {
  id = ''
  type = ''
  textContent = ''
  children: FakeElement[] = []
  removed = false
  clicked = false

  append(...nodes: FakeElement[]): void {
    this.children.push(...nodes)
  }

  click(): void {
    this.clicked = true
  }

  remove(): void {
    this.removed = true
  }
}

const originalWindow = globalThis.window
const originalDocument = globalThis.document
let capturedOptions: Record<string, unknown> | null = null
let destroyCalls = 0

afterEach(() => {
  globalThis.window = originalWindow
  globalThis.document = originalDocument
  capturedOptions = null
  destroyCalls = 0
})

function installSdk(destroy: () => void): void {
  ;(globalThis as any).document = {
    createElement: () => new FakeElement(),
    querySelectorAll: () => [],
    head: { appendChild: () => {} },
  }
  ;(globalThis as any).window = {
    initAliyunCaptcha: (options: Record<string, unknown>) => {
      capturedOptions = options
      const getInstance = options.getInstance as (instance: unknown) => void
      getInstance({ destroy })
    },
  }
}

async function startCaptcha(destroy: () => void) {
  installSdk(destroy)
  const host = new FakeElement()
  const pending = runAutoclawCaptcha(
    { enabled: true, region: 'ga', prefix: 'sq51tr', sceneId: 'scene-1' },
    host as any
  )
  await new Promise((resolve) => setTimeout(resolve, 0))
  expect(capturedOptions).not.toBeNull()
  return { host, pending }
}

function verifyCallback() {
  return (capturedOptions!.captchaVerifyCallback as (
    value: unknown,
    bizCb: (result: unknown) => void
  ) => Promise<unknown>)('proof-123', () => {})
}

function bizResultCallback() {
  return capturedOptions!.onBizResultCallback as (res: unknown) => void
}

describe('runAutoclawCaptcha', () => {
  test('returns the biz result to the SDK and settles from onBizResultCallback', async () => {
    const { host, pending } = await startCaptcha(() => {
      destroyCalls++
    })

    let settledProof = ''
    void pending.then((proof) => {
      settledProof = proof
    })

    const bizResult = await verifyCallback()
    expect(bizResult).toEqual({ captchaResult: true, bizResult: true })

    // The SDK has not reported the business result yet, so the proof must
    // still be pending — resolving here is what left the popup spinning.
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(settledProof).toBe('')

    bizResultCallback()(true)
    await expect(pending).resolves.toBe('proof-123')
    expect(settledProof).toBe('proof-123')
    expect(destroyCalls).toBe(1)
    expect(host.children.map((child) => child.removed)).toEqual([true, true])

    // A late duplicate SDK callback cannot change the settled proof.
    bizResultCallback()(true)
    capturedOptions!.success?.('proof-other')
    await expect(pending).resolves.toBe('proof-123')
    expect(destroyCalls).toBe(1)
  })

  test('a throwing destroy() cannot skip cleanup or hang the proof', async () => {
    const { host, pending } = await startCaptcha(() => {
      destroyCalls++
      throw new Error('sdk teardown exploded')
    })

    await verifyCallback()
    bizResultCallback()(true)

    await expect(pending).resolves.toBe('proof-123')
    expect(destroyCalls).toBe(1)
    expect(host.children.map((child) => child.removed)).toEqual([true, true])
  })
})
