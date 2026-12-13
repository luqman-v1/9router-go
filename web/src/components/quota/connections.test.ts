import { describe, expect, it } from 'bun:test'
import { orderProviderGroups, type ProviderConnectionGroup } from './connections'

function groups(...providers: string[]): ProviderConnectionGroup<{ id: string }>[] {
  return providers.map((provider) => ({ provider, connections: [{ id: provider + '-1' }] }))
}

describe('orderProviderGroups', () => {
  it('arranges groups in the saved order', () => {
    const arranged = orderProviderGroups(groups('claude', 'codex', 'gemini'), ['gemini', 'claude'])
    expect(arranged.map((g) => g.provider)).toEqual(['gemini', 'claude', 'codex'])
  })

  it('leaves the list alone when nothing is saved', () => {
    const input = groups('claude', 'codex')
    expect(orderProviderGroups(input, []).map((g) => g.provider)).toEqual(['claude', 'codex'])
  })

  it('ignores a saved provider that no longer exists', () => {
    const arranged = orderProviderGroups(groups('claude', 'codex'), ['deleted', 'codex'])
    expect(arranged.map((g) => g.provider)).toEqual(['codex', 'claude'])
  })

  it('puts a provider missing from the saved order after the arranged ones', () => {
    const arranged = orderProviderGroups(groups('new', 'claude', 'codex'), ['codex'])
    expect(arranged.map((g) => g.provider)).toEqual(['codex', 'new', 'claude'])
  })

  it('keeps the inner connection order of each group', () => {
    const input: ProviderConnectionGroup<{ id: string }>[] = [
      { provider: 'a', connections: [{ id: 'a1' }, { id: 'a2' }] },
      { provider: 'b', connections: [{ id: 'b1' }] },
    ]
    const arranged = orderProviderGroups(input, ['b', 'a'])
    expect(arranged[1].connections.map((c) => c.id)).toEqual(['a1', 'a2'])
  })
})
