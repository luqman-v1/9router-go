import { describe, expect, test } from 'bun:test'
import { readFileSync } from 'node:fs'

// bun:test wiring for the focus helper (issue #2958): focusPasswordField must
// target the [data-login-focus] attribute — the only selector present in every
// branch (setup wizard / must-change / normal login) — and each branch's
// primary field must actually carry the attribute, or first run mounts with
// nothing focused.

const source = readFileSync(new URL('./LoginView.svelte', import.meta.url), 'utf8')

describe('LoginView autofocus', () => {
  test('focusPasswordField queries [data-login-focus]', () => {
    const start = source.indexOf('function focusPasswordField')
    const end = source.indexOf('type LoginFailure', start)
    const fn = source.slice(start, end)
    expect(fn).toContain("querySelector<HTMLElement>('[data-login-focus]')")
  })

  test('every branch field the operator types into first is stamped', () => {
    for (const id of ['setup-password', 'login-new-password', 'login-password']) {
      const at = source.indexOf(`id="${id}"`)
      expect(at).toBeGreaterThan(-1)
      const tag = source.slice(at, source.indexOf('>', at))
      expect(tag).toContain('data-login-focus')
    }
  })
})
