import assert from 'node:assert'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { beforeEach, describe, it } from 'node:test'
import type { Combo, ProviderConnection, ProviderNode } from '../../api/client'
import { __setProviderCatalogForTest } from '../../lib/providers'
import { parseProviderRegistry } from '../../lib/providers.registry-test'
import {
  fetchLiveProviderModels,
  liveEntryId,
  liveModelCaps,
  pinModelValueToConnection,
  resolveFilteredCombos,
  resolveFilteredGroups,
  resolveModelPickerGroups,
} from './pickerData'

const registryItems = parseProviderRegistry(
  readFileSync(resolve(import.meta.dirname, '../../../../internal/providers/provider_registry.go'), 'utf8'),
)

function conn(id: string, provider: string, isActive: number): ProviderConnection {
  return {
    id,
    provider,
    authType: 'apikey',
    name: id,
    email: null,
    priority: 1,
    isActive,
    data: '{}',
    createdAt: '',
    updatedAt: '',
  }
}

describe('pickerData', () => {
  beforeEach(() => {
    __setProviderCatalogForTest(registryItems)
  })
  it('includes connected providers and no-auth providers regardless of isActive', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'conn-1',
        provider: 'antigravity',
        authType: 'oauth',
        name: 'My Antigravity',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'conn-2',
        provider: 'claude',
        authType: 'oauth',
        name: 'My Claude',
        email: null,
        priority: 1,
        isActive: 0,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]

    const groups = resolveModelPickerGroups(connections, [])

    const agGroup = groups.find((g) => g.id === 'antigravity')
    assert.ok(agGroup)
    assert.ok(agGroup.models.length > 0)
    assert.strictEqual(agGroup.models[0].value.startsWith('ag/'), true)

    const ccGroup = groups.find((g) => g.id === 'claude')
    assert.ok(ccGroup)

    const ocGroup = groups.find((g) => g.id === 'opencode')
    assert.ok(ocGroup)
    assert.ok(ocGroup.models.length > 0)
  })

  it('excludes pure media providers and non-llm models from model picker groups', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'c-el',
        provider: 'elevenlabs',
        authType: 'apikey',
        name: null,
        email: null,
        priority: null,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'c-oai',
        provider: 'openai',
        authType: 'apikey',
        name: null,
        email: null,
        priority: null,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]

    const groups = resolveModelPickerGroups(connections, [])
    const elGroup = groups.find((g) => g.id === 'elevenlabs')
    assert.strictEqual(elGroup, undefined)

    const oaiGroup = groups.find((g) => g.id === 'openai')
    assert.ok(oaiGroup)
    assert.ok(oaiGroup.models.some((m) => m.id.includes('gpt')))
    assert.strictEqual(oaiGroup.models.some((m) => m.id === 'dall-e-3'), false)
    assert.strictEqual(oaiGroup.models.some((m) => m.id === 'tts-1'), false)
    assert.strictEqual(oaiGroup.models.some((m) => m.id === 'whisper-1'), false)
    assert.strictEqual(oaiGroup.models.some((m) => m.id === 'text-embedding-3-small'), false)
  })

  it('includes connected compatible nodes with prefix values from aliases', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'conn-node-1',
        provider: 'openai-compatible-chat-abc',
        authType: 'apikey',
        name: 'My Node',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
        providerSpecificData: { prefix: 'Id' },
      },
    ]
    const nodes = [
      {
        id: 'openai-compatible-chat-abc',
        name: 'Custom OpenAI Node',
        type: 'openai-compatible',
        prefix: 'Id',
      } as unknown as ProviderNode,
    ]

    const groups = resolveModelPickerGroups(connections, nodes, {
      modelAliases: { 'my-alias': 'openai-compatible-chat-abc/gpt-4o' },
      customModels: [
        { providerAlias: 'openai-compatible-chat-abc', id: 'gpt-4o-mini', name: 'gpt-4o-mini', type: 'llm' },
      ],
    })
    const customGroup = groups.find((g) => g.id === 'openai-compatible-chat-abc')
    assert.ok(customGroup)
    assert.strictEqual(customGroup.name, 'Custom OpenAI Node')
    assert.strictEqual(customGroup.models.length, 2)
    assert.strictEqual(customGroup.models[0].value, 'Id/gpt-4o')
    assert.strictEqual(customGroup.models[0].caps.vision, true)
  })

  it('keeps a named custom model beside built-in catalog models for any catalog provider', () => {
    // Kenari's repro (issue #2104): id `qwen-free`, name `Qwen Free` — the
    // catalog-provider branch filtered custom models with (name || id) === id
    // whenever the provider had built-ins, so a named custom was invisible
    // while an unnamed one (name equal to id) survived. The picker must show
    // both the catalog models and the registered custom, value routable as
    // ki/qwen-free, and the display name must be the registered one.
    const connections: ProviderConnection[] = [
      {
        id: 'conn-ki-1',
        provider: 'ki',
        authType: 'apikey',
        name: 'Kenari',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'conn-openai-1',
        provider: 'openai',
        authType: 'apikey',
        name: 'OpenAI',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]
    const groups = resolveModelPickerGroups(connections, [], {
      customModels: [
        { providerAlias: 'ki', id: 'qwen-free', name: 'Qwen Free', type: 'llm' },
        { providerAlias: 'ki', id: 'same-name', type: 'llm' },
        { providerAlias: 'ki', id: 'img-only', name: 'Image Endpoint', type: 'image' },
        { providerAlias: 'openai', id: 'finetune-x', name: 'Finetune X', type: 'llm' },
      ],
    })
    // The Kenari entry's catalog id is 'kenari' and its routing alias is 'ki',
    // so locate the group by what it lists rather than by either spelling.
    const ki = groups.find((g) => g.models.some((m) => m.id === 'qwen-free'))
    assert.ok(ki, 'kenari group must exist')
    const named = ki.models.find((m) => m.id === 'qwen-free')
    assert.ok(named, 'named custom model must be selectable beside built-in catalog models')
    assert.strictEqual(named.name, 'Qwen Free')
    assert.strictEqual(named.value, 'ki/qwen-free')
    const sameName = ki.models.find((m) => m.id === 'same-name')
    assert.ok(sameName, 'a custom whose name equals its id stays listed')
    assert.ok(!ki.models.some((m) => m.id === 'img-only'), 'a non-LLM custom stays excluded')
    const openai = groups.find((g) => g.id === 'openai')
    assert.ok(openai, 'openai group must exist')
    assert.ok(
      openai.models.some((m) => m.id === 'finetune-x' && m.name === 'Finetune X'),
      'a named custom on a built-in catalog provider is not hidden'
    )
  })

  it('hides unconnected compatible nodes and filters webSearch combos', () => {
    const nodes = [
      {
        id: 'openai-compatible-chat-xyz',
        name: 'Orphan Node',
        type: 'openai-compatible',
        prefix: 'Or',
      } as unknown as ProviderNode,
    ]
    const groups = resolveModelPickerGroups([], nodes, {
      modelAliases: { 'x-alias': 'openai-compatible-chat-xyz/gpt-4o' },
    })
    assert.strictEqual(groups.find((g) => g.id === 'openai-compatible-chat-xyz'), undefined)
    const combos: Combo[] = [
      {
        id: 'c-web',
        name: 'search-combo',
        kind: 'webSearch',
        models: '[]',
        strategy: 'fallback',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'c-llm',
        name: 'combo-wombo',
        kind: null,
        models: '[]',
        strategy: 'fallback',
        createdAt: '',
        updatedAt: '',
      },
    ]
    const filtered = resolveFilteredCombos(combos, undefined, '', 'combo')
    assert.strictEqual(filtered.length, 1)
    assert.strictEqual(filtered[0].name, 'combo-wombo')
  })

  // Upstream parity (ModelSelectModal.js 6a1573eb): a local / self-hosted
  // endpoint does not always need a stored API key, so gating the picker on
  // connections hid models the user had already added. A compatible node with
  // registered custom models must be selectable without one; a node with
  // nothing to show must stay hidden.
  it('shows an unconnected compatible node that has custom models', () => {
    const nodes = [
      {
        id: 'openai-compatible-local',
        name: 'Local Relay',
        type: 'openai-compatible',
        prefix: 'Or',
      } as unknown as ProviderNode,
    ]
    const groups = resolveModelPickerGroups([], nodes, {
      customModels: [
        { providerAlias: 'openai-compatible-local', id: 'qwen3-coder', name: 'Qwen3 Coder', type: 'llm' },
      ] as never,
    })
    const group = groups.find((g) => g.id === 'openai-compatible-local')
    assert.ok(group, 'an unconnected compatible node with a custom model must be selectable')
    assert.strictEqual(group.name, 'Local Relay')
    assert.deepStrictEqual(
      group.models.map((m) => m.value),
      ['Or/qwen3-coder'],
    )
  })

  it('still hides an unconnected node with no models of its own', () => {
    const nodes = [
      {
        id: 'openai-compatible-empty',
        name: 'Empty Relay',
        type: 'openai-compatible',
      } as unknown as ProviderNode,
    ]
    const groups = resolveModelPickerGroups([], nodes, {})
    assert.strictEqual(groups.find((g) => g.id === 'openai-compatible-empty'), undefined)
  })

  it('filters combos correctly', () => {
    const combos: Combo[] = [
      {
        id: 'c1',
        name: 'combo-fast',
        kind: null,
        models: JSON.stringify(['ag/gemini-flash']),
        strategy: 'fallback',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'c2',
        name: 'combo-smart',
        kind: null,
        models: JSON.stringify(['ag/gemini-pro']),
        strategy: 'fallback',
        createdAt: '',
        updatedAt: '',
      },
    ]

    assert.strictEqual(resolveFilteredCombos(combos, undefined, '', 'combo').length, 2)

    const withoutSelf = resolveFilteredCombos(combos, 'combo-fast', '', 'combo')
    assert.strictEqual(withoutSelf.length, 1)
    assert.strictEqual(withoutSelf[0].name, 'combo-smart')

    const searched = resolveFilteredCombos(combos, undefined, 'smart', 'combo')
    assert.strictEqual(searched.length, 1)
    assert.strictEqual(searched[0].name, 'combo-smart')

    assert.strictEqual(resolveFilteredCombos(combos, undefined, '', 'vision').length, 0)
    assert.strictEqual(resolveFilteredCombos(combos, undefined, '', 'audio').length, 0)
  })

  it('filters groups by search query and capability', () => {
    const groups = resolveModelPickerGroups(
      [
        {
          id: 'conn-1',
          provider: 'antigravity',
          authType: 'oauth',
          name: 'AG',
          email: null,
          priority: 1,
          isActive: 1,
          data: '{}',
          createdAt: '',
          updatedAt: '',
        },
      ],
      []
    )

    const flashGroups = resolveFilteredGroups(groups, 'flash', 'combo')
    assert.ok(flashGroups.length > 0)
    assert.strictEqual(
      flashGroups.every((g) =>
        g.models.every((m) => m.name.toLowerCase().includes('flash') || m.id.toLowerCase().includes('flash'))
      ),
      true
    )

    const visionGroups = resolveFilteredGroups(groups, '', 'vision')
    assert.strictEqual(
      visionGroups.every((g) => g.models.every((m) => m.caps.vision === true)),
      true
    )
  })

  it('marks a model the gateway saw refuse with a 410, and leaves the rest unmarked', () => {
    const groups = resolveModelPickerGroups(
      [
        {
          id: 'conn-ds',
          provider: 'deepseek',
          authType: 'apikey',
          name: null,
          email: null,
          priority: null,
          isActive: 1,
          data: '{}',
          createdAt: '',
          updatedAt: '',
        },
      ],
      [],
      {
        deprecations: {
          // The backend keys every deprecation by a lowercased
          // "<provider>/<model>" (providers.DeprecationKey), so the picker
          // looks that up directly rather than re-normalizing per row.
          'deepseek/deepseek-chat': { status: 'gone', successor: 'deepseek-v4' },
        },
      }
    )

    const dsGroup = groups.find((g) => g.id === 'deepseek')
    assert.ok(dsGroup)
    const chat = dsGroup.models.find((m) => m.id === 'deepseek-chat')
    assert.ok(chat, 'deepseek-chat must still be listed, not hidden')
    assert.strictEqual(chat.deprecated, true)
    assert.strictEqual(
      dsGroup.models.filter((m) => m.id !== 'deepseek-chat').every((m) => !m.deprecated),
      true
    )
  })

  it('filters groups with negation: !gpt excludes gpt models under OpenAI group even when group matches', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'conn-oai',
        provider: 'openai',
        authType: 'apikey',
        name: 'OpenAI',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]
    const groups = resolveModelPickerGroups(connections, [])
    const oaiGroup = groups.find((g) => g.id === 'openai')
    assert.ok(oaiGroup)
    assert.ok(oaiGroup.models.some((m) => m.id.includes('gpt')))
    assert.ok(oaiGroup.models.some((m) => m.id.includes('o1')))

    // Search !gpt: OpenAI group matches "!gpt" (doesn't contain gpt), but all gpt models should be excluded!
    const filtered = resolveFilteredGroups(groups, '!gpt', 'combo')
    const filteredOai = filtered.find((g) => g.id === 'openai')
    assert.ok(filteredOai, 'OpenAI group should remain because o1 models exist')
    assert.strictEqual(
      filteredOai.models.some((m) => m.id.includes('gpt')),
      false,
      'gpt models must be excluded'
    )
    assert.ok(
      filteredOai.models.some((m) => m.id.includes('o1')),
      'o1 models must remain'
    )
  })

  it('filters combos with negation: !haiku excludes combo-haiku', () => {
    const combos: Combo[] = [
      {
        id: 'c1',
        name: 'combo-sonnet',
        kind: null,
        models: JSON.stringify(['anthropic/claude-3-5-sonnet']),
        strategy: 'fallback',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'c2',
        name: 'combo-haiku',
        kind: null,
        models: JSON.stringify(['anthropic/claude-3-5-haiku']),
        strategy: 'fallback',
        createdAt: '',
        updatedAt: '',
      },
    ]

    const filtered = resolveFilteredCombos(combos, undefined, '!haiku', 'combo')
    assert.strictEqual(filtered.length, 1)
    assert.strictEqual(filtered[0].name, 'combo-sonnet')
  })

  it('groups models purely by provider without duplicating connection accounts', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'conn-oai-1',
        provider: 'openai',
        authType: 'apikey',
        name: 'Work Account',
        email: 'work@corp.com',
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
      {
        id: 'conn-oai-2',
        provider: 'openai',
        authType: 'apikey',
        name: 'Personal Account',
        email: 'me@gmail.com',
        priority: 2,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]

    const groups = resolveModelPickerGroups(connections, [])
    const oaiGroup = groups.find((g) => g.id === 'openai')
    assert.ok(oaiGroup, 'OpenAI catalog group should exist')
    assert.strictEqual(oaiGroup.name, 'OpenAI')
    assert.ok(oaiGroup.models.length > 0)
    assert.ok(oaiGroup.models.every((m) => m.value.startsWith('openai/')))
    assert.ok(oaiGroup.models.every((m) => !m.name.includes('Account')))

    // Verify no connection-specific duplicate groups exist
    const accountGroups = groups.filter((g) => g.id.startsWith('openai-'))
    assert.strictEqual(accountGroups.length, 0, 'No account-specific groups should be generated')
  })
  it('includes SearXNG as a no-auth web search provider in picker groups', () => {
    const groups = resolveModelPickerGroups([], [])
    const sxGroup = groups.find((g) => g.id === 'searxng')
    assert.ok(sxGroup, 'SearXNG should appear in picker groups (noAuth webSearch provider)')
    assert.ok(sxGroup.models.length > 0)
    assert.strictEqual(sxGroup.models[0].id, 'search')
    assert.ok(sxGroup.models[0].value.startsWith('searxng/'))
  })

  // Issue #1556: the CLI-tool providers change upstream faster than the static
  // bundle, so the picker reads their live catalogue (already enriched with the
  // capability block by the gateway) instead of the snapshot.
  it('lists a live-catalog provider from its live entries, with the caps it states', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'conn-cc',
        provider: 'commandcode',
        authType: 'apikey',
        name: 'CC',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]
    const groups = resolveModelPickerGroups(connections, [], {
      liveModels: {
        commandcode: [
          {
            id: 'moonshotai/Kimi-K2.7-Code',
            name: 'Kimi K2.7 Code',
            contextLength: 262144,
            isVL: true,
            isReasoning: true,
            thinking_levels: ['low', 'high'],
          },
        ],
      },
    })
    const cc = groups.find((g) => g.id === 'commandcode')
    assert.ok(cc, 'commandcode group must exist')
    assert.deepStrictEqual(
      cc.models.map((m) => m.value),
      ['cmc/moonshotai/Kimi-K2.7-Code']
    )
    const caps = cc.models[0].caps
    assert.strictEqual(caps.vision, true)
    assert.strictEqual(caps.reasoning, true)
    assert.strictEqual(caps.contextWindow, 262144)
    assert.deepStrictEqual(caps.thinking_levels, ['low', 'high'])
  })

  it('falls back to the static bundle when a live catalogue is absent or empty', () => {
    const connections: ProviderConnection[] = [
      {
        id: 'conn-cc',
        provider: 'commandcode',
        authType: 'apikey',
        name: 'CC',
        email: null,
        priority: 1,
        isActive: 1,
        data: '{}',
        createdAt: '',
        updatedAt: '',
      },
    ]
    const withEmpty = resolveModelPickerGroups(connections, [], { liveModels: { commandcode: [] } })
    const cc = withEmpty.find((g) => g.id === 'commandcode')
    assert.ok(cc)
    assert.ok(
      cc.models.some((m) => m.id === 'deepseek/deepseek-v4-pro'),
      'an empty live list must not empty the group'
    )
  })

  it('accepts slug and model as the live entry id', () => {
    const groups = resolveModelPickerGroups([], [], {
      liveModels: {
        zed: [{ slug: 'claude-sonnet-5-5', name: 'Sonnet' }],
        claude: [{ model: 'claude-opus-5-5' }],
      },
    })
    // Neither provider is connected, so the live list alone must not create a
    // group: the catalog gate still requires a connection or noAuth.
    assert.strictEqual(groups.find((g) => g.id === 'zed'), undefined)
    assert.strictEqual(groups.find((g) => g.id === 'claude'), undefined)
  })

  it('liveModelCaps prefers the stated flags over the id heuristic', () => {
    const caps = liveModelCaps({ id: 'gpt-4o', isVL: false, isReasoning: true, maxOutput: 4096 })
    assert.strictEqual(caps.vision, false)
    assert.strictEqual(caps.reasoning, true)
    assert.strictEqual(caps.maxOutput, 4096)
  })

  // Review blocker (PR #1580): the picker must read EVERY active connection of
  // a live-catalog provider, not just the first, and collapse duplicate model
  // ids across accounts (upstream useLiveProviderModels). An inactive
  // connection must be skipped.
  it('fetches every active connection of a live provider and dedupes by model id', async () => {
    const connections: ProviderConnection[] = [
      conn('cc-active-1', 'commandcode', 1),
      conn('cc-active-2', 'commandcode', 1),
      conn('cc-inactive', 'commandcode', 0),
    ]
    const requested: string[] = []
    const catalogues: Record<string, unknown[]> = {
      'cc-active-1': [{ id: 'alpha/model-a' }, { id: 'shared/model-x' }],
      'cc-active-2': [{ id: 'beta/model-b' }, { id: 'shared/model-x' }],
      'cc-inactive': [{ id: 'gamma/should-not-appear' }],
    }
    const live = await fetchLiveProviderModels(connections, ['commandcode'], async (id) => {
      requested.push(id)
      return { models: catalogues[id] ?? [] }
    })

    // Both active connections were queried; the inactive one was not.
    assert.deepStrictEqual(requested.sort(), ['cc-active-1', 'cc-active-2'])
    const ids = (live.commandcode ?? []).map(liveEntryId)
    // Both disjoint models appear, the shared model appears once, and the
    // inactive connection's model is absent.
    assert.deepStrictEqual(ids, ['alpha/model-a', 'shared/model-x', 'beta/model-b'])
  })

  it('pinModelValueToConnection builds two-segment <connection>/<model> values', () => {
    assert.strictEqual(pinModelValueToConnection('cc/claude-sonnet-4-6', ''), 'cc/claude-sonnet-4-6')
    assert.strictEqual(
      pinModelValueToConnection('cc/claude-sonnet-4-6', 'uuid-account-1'),
      'uuid-account-1/claude-sonnet-4-6',
    )
    assert.strictEqual(
      pinModelValueToConnection('apx/free/deepseek-v4.1-flash-1214', 'uuid-apx-1'),
      'uuid-apx-1/free/deepseek-v4.1-flash-1214',
    )
  })

  it('exposes active connections per group for account pinning while omitting inactive ones', () => {
    const connections: ProviderConnection[] = [
      { ...conn('cc-1', 'claude', 1), name: 'Claude Work', email: 'work@example.com' },
      { ...conn('cc-2', 'claude', 1), name: null, email: 'second@example.com' },
      { ...conn('cc-disabled', 'claude', 0), name: 'Disabled' },
      { ...conn('apx-1', 'openai-compatible-chat-apx', 1), name: 'Apinex' },
    ]
    const nodes = [
      {
        id: 'openai-compatible-chat-apx',
        name: 'Apinex',
        type: 'openai-compatible',
        prefix: 'apx',
      } as unknown as ProviderNode,
    ]
    const groups = resolveModelPickerGroups(connections, nodes, {
      customModels: [
        { providerAlias: 'openai-compatible-chat-apx', id: 'free/deepseek-v4.1-flash-1214', type: 'llm' },
      ],
    })

    const claudeGroup = groups.find((g) => g.id === 'claude')
    assert.ok(claudeGroup)
    assert.deepStrictEqual(claudeGroup.connections, [
      { id: 'cc-1', label: 'Claude Work' },
      { id: 'cc-2', label: 'second@example.com' },
    ])

    const nodeGroup = groups.find((g) => g.id === 'openai-compatible-chat-apx')
    assert.ok(nodeGroup)
    assert.deepStrictEqual(nodeGroup.connections, [{ id: 'apx-1', label: 'Apinex' }])
  })
})
