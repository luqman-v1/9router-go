/**
 * The preset editor must expose the delivery fields the backend already
 * understands, and the resolver panel must recognize every reason the
 * resolver can emit. There is no component harness under bun:test, so these
 * assertions pin the wiring at the source plus a Svelte compilation check.
 */
import { describe, expect, test } from 'bun:test'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { compile } from 'svelte/compiler'

const MODAL_SRC = readFileSync(join(import.meta.dirname, 'JailbreakPresetModal.svelte'), 'utf8')
const VIEW_SRC = readFileSync(join(import.meta.dirname, '..', 'JailbreakView.svelte'), 'utf8')
const PLAYGROUND_SRC = readFileSync(join(import.meta.dirname, 'JailbreakPlayground.svelte'), 'utf8')
const ENDPOINTS_SRC = readFileSync(
  join(import.meta.dirname, '..', '..', 'api', 'endpoints', 'jailbreak.ts'),
  'utf8',
)
const DOCS_SRC = readFileSync(
  join(import.meta.dirname, '..', '..', '..', '..', 'docs', 'jailbreak.md'),
  'utf8',
)

describe('jailbreak delivery controls', () => {
  test('the preset modal exposes position and mode and sends them on save', () => {
    expect(() =>
      compile(MODAL_SRC, { filename: 'JailbreakPresetModal.svelte', generate: 'client' }),
    ).not.toThrow()
    expect(MODAL_SRC).toContain('aria-label="Prompt position"')
    expect(MODAL_SRC).toContain('aria-label="Prompt mode"')
    expect(MODAL_SRC).toContain('position: presetForm.position')
    expect(MODAL_SRC).toContain('mode: presetForm.mode')
    expect(MODAL_SRC).toContain("disabled={presetForm.mode === 'chat'}")
    expect(MODAL_SRC).toContain('selectJailbreakMode')
  })

  test('the view seeds and loads both delivery fields for create and edit', () => {
    expect(VIEW_SRC).toContain('position: coerceJailbreakPosition(preset.position, preset.mode)')
    expect(VIEW_SRC).toContain('mode: coerceJailbreakMode(preset.mode)')
    expect(VIEW_SRC).toContain("position: ''")
    expect(VIEW_SRC).toContain("mode: ''")
  })

  test('the API client accepts both fields for preset saves', () => {
    const fallbackBlock = ENDPOINTS_SRC.slice(
      ENDPOINTS_SRC.indexOf('saveJailbreak:'),
      ENDPOINTS_SRC.indexOf('listJailbreakPresets:'),
    )
    expect(fallbackBlock).toContain('position?: string')
    expect(fallbackBlock).toContain('mode?: string')
    const presetBlock = ENDPOINTS_SRC.slice(
      ENDPOINTS_SRC.indexOf('saveJailbreakPreset:'),
      ENDPOINTS_SRC.indexOf('deleteJailbreakPreset:'),
    )
    expect(presetBlock).toContain('position?: string')
    expect(presetBlock).toContain('mode?: string')
  })

  test('the resolver check explains every current resolver reason', () => {
    for (const reason of [
      'key-binding',
      'key-disabled',
      'exact-binding',
      'variant',
      'keyword',
      'global-exclude',
      'preset-exclude',
      'empty-prompt',
      'no-match',
    ]) {
      const key = reason.includes('-') ? `'${reason}':` : `${reason}:`
      expect(PLAYGROUND_SRC).toContain(key)
    }
  })
})

describe('jailbreak REST API documentation', () => {
  test('documents placement, mode, key scopes, variants and disabled imports', () => {
    expect(DOCS_SRC).toContain('**Position**')
    expect(DOCS_SRC).toContain('**Mode**')
    expect(DOCS_SRC).toContain('key-disabled')
    expect(DOCS_SRC).toContain('empty-prompt')
    expect(DOCS_SRC).toContain('join the library **disabled**')
    expect(DOCS_SRC).toContain('### Variants (named personas)')
    expect(DOCS_SRC).toContain('### Keeping a collection in sync')
  })

  test('lists every registered jailbreak and variant route', () => {
    for (const route of [
      '/api/jailbreak',
      '/api/jailbreak/presets',
      '/api/jailbreak/presets/{id}',
      '/api/jailbreak/presets/{id}/duplicate',
      '/api/jailbreak/presets/order',
      '/api/jailbreak/presets/upload',
      '/api/jailbreak/models',
      '/api/jailbreak/models/catalog',
      '/api/jailbreak/keys/bindings',
      '/api/jailbreak/keys/model',
      '/api/jailbreak/excludes',
      '/api/jailbreak/resolve',
      '/api/jailbreak/preview',
      '/api/jailbreak/usage',
      '/api/jailbreak/import',
      '/api/jailbreak/sync/sources',
      '/api/jailbreak/sync/run',
      '/api/jailbreak/github',
      '/api/jailbreak/github/token',
      '/api/variants',
      '/api/variants/{name}',
    ]) {
      expect(DOCS_SRC).toContain(route)
    }
  })
})
