/**
 * Regression test for #2792: syncing `rtkCategories` from `settings` inside
 * `$effect` must not read the `$state` `rtkCategories` signal via
 * `{ ...rtkCategories, ...settings.rtkCategories }`, because assigning a new
 * object re-triggers the effect immediately until Svelte 5 throws
 * `effect_update_depth_exceeded`.
 *
 * Asserts against the compiled Svelte client module (consistent with
 * SkillsView.test.ts and AddCustomModelModal.test.ts since `bun test` has no
 * DOM).
 */
import { describe, expect, it } from 'bun:test'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { compile } from 'svelte/compiler'

const RTK_SRC = readFileSync(join(import.meta.dirname, 'TokenSaverRtk.svelte'), 'utf8')

function compiledRtk(): string {
  return compile(RTK_SRC, { filename: 'TokenSaverRtk.svelte', generate: 'client' }).js.code
}

function extractUserEffects(js: string): string[] {
  const marker = '$.user_effect(() => {'
  const blocks: string[] = []
  let idx = 0
  while ((idx = js.indexOf(marker, idx)) !== -1) {
    let depth = 1
    let pos = idx + marker.length
    while (pos < js.length && depth > 0) {
      if (js[pos] === '{') depth++
      else if (js[pos] === '}') depth--
      pos++
    }
    blocks.push(js.slice(idx, pos))
    idx = pos
  }
  return blocks
}

describe('TokenSaverRtk settings sync effect (#2792)', () => {
  it('does not read rtkCategories or rtkFilters inside the $effect that writes them', () => {
    const js = compiledRtk()
    const effects = extractUserEffects(js)
    const syncEffect = effects.find((block) => block.includes('rtkCategories'))

    expect(syncEffect).toBeDefined()
    expect(syncEffect).not.toContain('$.get(rtkCategories)')
    expect(syncEffect).not.toContain('$.get(rtkFilters)')
    expect(syncEffect).toContain('DEFAULT_RTK_CATEGORIES')
  })

  it('merges DEFAULT_RTK_CATEGORIES in $effect and onMount without self-spread', () => {
    expect(RTK_SRC).toContain('const DEFAULT_RTK_CATEGORIES')
    expect(RTK_SRC).not.toContain('{ ...rtkCategories, ...settings.rtkCategories }')
    expect(RTK_SRC).not.toContain('{ ...rtkCategories, ...data.rtkCategories }')
    expect(RTK_SRC).toContain('{ ...DEFAULT_RTK_CATEGORIES, ...settings.rtkCategories }')
    expect(RTK_SRC).toContain('{ ...DEFAULT_RTK_CATEGORIES, ...data.rtkCategories }')
  })
})
