/**
 * The preset modal renders untrusted third-party content: presets are
 * imported from operator-entered URLs, uploads and git auto-sync, so a
 * synced preset can carry `<img src=x onerror=...>` and the preview pane
 * must not run it on the dashboard's own origin, where the admin session
 * cookie lives. A source scan is the cheap guard here — the hardened
 * renderer's own behaviour is pinned by `web/src/lib/markdown.test.ts`,
 * and there is no component-test harness under bun:test to mount the
 * modal itself.
 */

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, test } from 'bun:test'

import { renderMarkdown } from '../../lib/markdown'

const modalSource = readFileSync(join(import.meta.dirname, 'JailbreakPresetModal.svelte'), 'utf8')

describe('JailbreakPresetModal preview', () => {
  test('renders through the hardened renderer, never the raw marked export', () => {
    expect(modalSource).toContain('renderMarkdown(presetForm.prompt)')
    expect(modalSource).not.toContain('marked.parse')
  })

  test('the renderer it uses escapes an onerror payload and drops javascript: hrefs', () => {
    const html = renderMarkdown("<img src=x onerror=fetch('/api/keys')>")
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img') // the payload renders as escaped text
    const link = renderMarkdown('[x](javascript:alert(1))')
    expect(link).not.toContain('href="javascript:')
  })
})
