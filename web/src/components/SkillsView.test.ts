/**
 * The Skills tab's GitHub search is the only surface that talks to
 * /api/skills/search, and its guards live in two layers: the view must not fire
 * an empty query (the endpoint answers 400), and the API module must
 * percent-encode the query before it reaches the URL (a query carrying & or
 * spaces would otherwise truncate the request line). bun test has no DOM, so
 * the assertions run against the compiled module and the endpoint source, the
 * way AddCustomModelModal.test.ts does.
 */
import { describe, expect, it } from 'bun:test'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { compile } from 'svelte/compiler'

const VIEW_SRC = readFileSync(join(import.meta.dirname, 'SkillsView.svelte'), 'utf8')
const ENDPOINTS_SRC = readFileSync(join(import.meta.dirname, '..', 'api', 'endpoints', 'skills.ts'), 'utf8')

describe('agent-skills GitHub search wiring', () => {
  it('guards the empty query before any request fires', () => {
    expect(VIEW_SRC).toContain('if (!q || ghLoading) return')
  })

  it('encodes the query in the API module and hits both endpoints', () => {
    expect(ENDPOINTS_SRC).toContain('encodeURIComponent(q)')
    expect(ENDPOINTS_SRC).toContain('/api/skills/search?q=')
    expect(ENDPOINTS_SRC).toContain('/api/skills/featured')
  })

  it('wires the search, the featured load and the result rendering', () => {
    const js = compile(VIEW_SRC, { filename: 'SkillsView.svelte', generate: 'client' }).js.code
    expect(js).toContain('api.searchSkills')
    expect(js).toContain('api.featuredSkills')
    // Enter on the input and the button both fire the same search.
    expect(js).toContain("e.key === 'Enter' && searchSkills()")
    expect(js).toContain('() => searchSkills()')
  })

  it('renders hits and featured entries with the existing card tokens', () => {
    expect(VIEW_SRC).toContain('Agent Skills on GitHub')
    expect(VIEW_SRC).toContain('ghResults as hit')
    expect(VIEW_SRC).toContain('featured as f')
    expect(VIEW_SRC).toContain('bg-surface-2')
  })
})