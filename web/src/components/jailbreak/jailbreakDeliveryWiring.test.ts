/** Pins the delivery controls the preset editor exposes and the docs that cover them. */
import { describe, expect, test } from 'bun:test'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { compile } from 'svelte/compiler'

const read = (rel: string) => readFileSync(join(import.meta.dirname, rel), 'utf8')
const MODAL = read('JailbreakPresetModal.svelte')
const VIEW = read('../JailbreakView.svelte')
const PLAYGROUND = read('JailbreakPlayground.svelte')
const ENDPOINTS = read('../../api/endpoints/jailbreak.ts')
const DOCS = read('../../../../docs/jailbreak.md')

describe('jailbreak delivery controls', () => {
  test('preset modal, view and API client wire position and mode', () => {
    expect(() => compile(MODAL, { filename: 'JailbreakPresetModal.svelte', generate: 'client' })).not.toThrow()
    for (const needle of [
      'aria-label="Prompt position"',
      'aria-label="Prompt mode"',
      'position: presetForm.position',
      'mode: presetForm.mode',
      "disabled={presetForm.mode === 'chat'}",
      'selectJailbreakMode',
    ]) {
      expect(MODAL).toContain(needle)
    }
    for (const needle of [
      'position: coerceJailbreakPosition(preset.position, preset.mode)',
      'mode: coerceJailbreakMode(preset.mode)',
      "position: ''",
      "mode: ''",
    ]) {
      expect(VIEW).toContain(needle)
    }
    for (const call of ['saveJailbreak:', 'saveJailbreakPreset:']) {
      const block = ENDPOINTS.slice(ENDPOINTS.indexOf(call), ENDPOINTS.indexOf('listJailbreakPresets:', ENDPOINTS.indexOf(call)))
      expect(block).toContain('position?: string')
      expect(block).toContain('mode?: string')
    }
  })

  test('resolver reasons and REST reference stay documented', () => {
    for (const reason of ['key-binding', 'key-disabled', 'exact-binding', 'variant', 'keyword', 'global-exclude', 'preset-exclude', 'empty-prompt', 'no-match']) {
      expect(PLAYGROUND).toContain(reason.includes('-') ? `'${reason}':` : `${reason}:`)
    }
    for (const text of ['**Position**', '**Mode**', 'key-disabled', 'empty-prompt', 'join the library **disabled**', '### Variants (named personas)', '### Keeping a collection in sync']) {
      expect(DOCS).toContain(text)
    }
    for (const route of [
      '/api/jailbreak', '/api/jailbreak/presets', '/api/jailbreak/presets/{id}', '/api/jailbreak/presets/{id}/duplicate',
      '/api/jailbreak/presets/order', '/api/jailbreak/presets/upload', '/api/jailbreak/models', '/api/jailbreak/models/catalog',
      '/api/jailbreak/keys/bindings', '/api/jailbreak/keys/model', '/api/jailbreak/excludes', '/api/jailbreak/resolve',
      '/api/jailbreak/preview', '/api/jailbreak/usage', '/api/jailbreak/import', '/api/jailbreak/sync/sources',
      '/api/jailbreak/sync/run', '/api/jailbreak/github', '/api/jailbreak/github/token', '/api/variants', '/api/variants/{name}',
    ]) {
      expect(DOCS).toContain(route)
    }
  })
})
