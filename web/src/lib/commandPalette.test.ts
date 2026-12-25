import { beforeAll, describe, expect, it } from 'bun:test'
import { buildPaletteIndex, resetPaletteIndex, searchPalette } from './commandPalette'
import { __setProviderCatalogForTest } from './providers'
import { parseProviderRegistry } from './providers.registry-test'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
// The provider rows come from the Go registry, so the index is built from that
// file rather than a TypeScript copy.
const registryItems = parseProviderRegistry(
  readFileSync(resolve(import.meta.dirname, '../../../internal/providers/provider_registry.go'), 'utf8'),
)

beforeAll(() => {
  __setProviderCatalogForTest(registryItems)
  resetPaletteIndex()
})

describe('command palette index', () => {
  it('indexes pages, settings, providers and models', () => {
    const index = buildPaletteIndex()
    const groups = new Set(index.map((row) => row.group))
    expect(groups.has('nav')).toBe(true)
    expect(groups.has('settings')).toBe(true)
    expect(groups.has('provider')).toBe(true)
    expect(groups.has('model')).toBe(true)
    // The model catalog is the bulk of it; a build that indexes only the
    // sidebar would make the palette useless for what it exists to find.
    expect(index.length).toBeGreaterThan(500)
  })

  it('builds the index once and reuses it', () => {
    resetPaletteIndex()
    const first = buildPaletteIndex()
    const second = buildPaletteIndex()
    expect(second).toBe(first)
  })

  it('runs nothing until the operator asks', () => {
    // The whole point of the explicit trigger: an empty or whitespace query
    // must not scan the index, so typing never costs a pass over 1,600 rows.
    expect(searchPalette({ text: '' }).total).toBe(0)
    expect(searchPalette({ text: '   ' }).total).toBe(0)
  })

  it('ranks pages and settings above models', () => {
    const result = searchPalette({ text: 'settings' })
    const firstModel = result.rows.findIndex((row) => row.group === 'model')
    const lastNav = result.rows.reduce(
      (acc, row, i) => (row.group === 'nav' || row.group === 'settings' ? i : acc),
      -1
    )
    if (firstModel !== -1 && lastNav !== -1) {
      expect(lastNav).toBeLessThan(firstModel)
    }
  })

  it('requires every term to match', () => {
    const both = searchPalette({ text: 'claude sonnet' })
    const one = searchPalette({ text: 'claude' })
    expect(both.total).toBeGreaterThan(0)
    expect(both.total).toBeLessThan(one.total)
  })

  it('caps the result list so a short query cannot render everything', () => {
    const result = searchPalette({ text: 'gpt', limit: 10 })
    expect(result.rows.length).toBeLessThanOrEqual(10)
    // The total is reported even when the list is capped, so the operator can
    // narrow the query rather than wonder whether the search finished.
    expect(result.total).toBeGreaterThanOrEqual(result.rows.length)
  })

  it('finds a page by its label', () => {
    const result = searchPalette({ text: 'quota tracker' })
    expect(result.rows[0]?.group).toBe('nav')
    expect(result.rows[0]?.label).toBe('Quota Tracker')
  })

  it('finds a settings section by its name', () => {
    const result = searchPalette({ text: 'currency' })
    expect(result.rows.some((row) => row.group === 'settings')).toBe(true)
  })

  it('does not offer a hidden sidebar entry as a destination', () => {
    // Plans and Persona are hidden by default. The sidebar does not draw them,
    // and the hidden-tab guard bounces a navigation to them, so the palette
    // must not offer them either — offering one is a phantom destination that
    // opens for a frame and then throws the operator back to Endpoint & Key.
    const plans = searchPalette({ text: 'plans', hiddenNav: ['plans'] })
    expect(plans.rows.some((row) => row.id === 'nav:plans')).toBe(false)
    const persona = searchPalette({ text: 'persona', hiddenNav: ['jailbreak'] })
    expect(persona.rows.some((row) => row.id === 'nav:jailbreak')).toBe(false)
    // The same entry is offered when it is not hidden.
    expect(searchPalette({ text: 'plans' }).rows.some((row) => row.id === 'nav:plans')).toBe(true)
    expect(searchPalette({ text: 'persona' }).rows.some((row) => row.id === 'nav:jailbreak')).toBe(
      true
    )
  })

  it('hides an accordion children when the accordion itself is hidden', () => {
    // Hiding the "Media Providers" accordion hides every child tab, so the
    // palette must not offer a child whose accordion is hidden.
    const result = searchPalette({ text: 'embedding', hiddenNav: ['media-providers'] })
    expect(result.rows.some((row) => row.id === 'nav:media-embedding')).toBe(false)
    // With the accordion visible, the child is offered.
    expect(searchPalette({ text: 'embedding' }).rows.some((row) => row.id === 'nav:media-embedding')).toBe(
      true
    )
  })

  it('leaves every nav row offered when no hide list is given', () => {
    // Back-compat: a caller that passes no hiddenNav gets the full index, so
    // existing search behaviour is unchanged.
    const result = searchPalette({ text: 'security' })
    expect(result.rows.some((row) => row.id === 'nav:security')).toBe(true)
  })
})
