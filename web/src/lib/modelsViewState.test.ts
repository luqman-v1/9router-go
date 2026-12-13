import { describe, expect, test } from 'bun:test'
import {
  bulkTargets,
  defaultPublisher,
  filterModels,
  filterPublishers,
  inventoryTotals,
  modelsPageCount,
  modelsPageItems,
  MODELS_PAGE_SIZE,
  pageSlice,
  publisherLabel,
  shownCounts,
  summarizePublishers,
  type ModelPublisher,
  type ModelRow,
} from './modelsViewState'

function model(id: string, extra: Partial<ModelRow> = {}): ModelRow {
  return { id, disabled: false, ...extra }
}

function publisher(over: Partial<ModelPublisher> = {}): ModelPublisher {
  return {
    provider: 'deepseek',
    id: 'deepseek',
    label: 'DeepSeek',
    connected: true,
    active: true,
    models: [model('deepseek-chat'), model('deepseek-reasoner', { disabled: true })],
    ...over,
  }
}

describe('publisherLabel', () => {
  test('prefers the label, falls back to the storage alias', () => {
    expect(publisherLabel(publisher())).toBe('DeepSeek')
    expect(publisherLabel(publisher({ label: '' }))).toBe('deepseek')
  })
})

describe('summarizePublishers', () => {
  test('counts published and switched-off models per publisher', () => {
    const summaries = summarizePublishers([publisher(), publisher({ provider: 'x', id: 'x', label: 'X', models: [model('a')] })])
    expect(summaries[0]).toMatchObject({ label: 'DeepSeek', total: 2, enabled: 1, disabled: 1 })
    expect(summaries[1]).toMatchObject({ label: 'X', total: 1, enabled: 1, disabled: 0 })
  })
})

describe('inventoryTotals', () => {
  test('adds up every publisher', () => {
    const totals = inventoryTotals([
      publisher(),
      publisher({ provider: 'x', id: 'x', models: [model('a'), model('b', { disabled: true })] }),
    ])
    expect(totals).toEqual({ models: 4, enabled: 2, disabled: 2, publishers: 2 })
  })

  test('an empty inventory is all zeroes', () => {
    expect(inventoryTotals([])).toEqual({ models: 0, enabled: 0, disabled: 0, publishers: 0 })
  })
})

describe('filterPublishers', () => {
  test('a publisher-named query keeps the whole publisher list', () => {
    const slices = filterPublishers([publisher()], 'deepseek', 'all')
    expect(slices).toHaveLength(1)
    expect(slices[0].models.map((m) => m.id)).toEqual(['deepseek-chat', 'deepseek-reasoner'])
  })

  test('a model-named query keeps only the matching model', () => {
    const slices = filterPublishers([publisher()], 'reasoner', 'all')
    expect(slices[0].models.map((m) => m.id)).toEqual(['deepseek-reasoner'])
  })

  test('a publisher whose models do not match is dropped', () => {
    expect(filterPublishers([publisher()], 'claude', 'all')).toHaveLength(0)
  })

  test('the status filter narrows the models but not the publisher', () => {
    const slices = filterPublishers([publisher()], '', 'disabled')
    expect(slices).toHaveLength(1)
    expect(slices[0].models.map((m) => m.id)).toEqual(['deepseek-reasoner'])
  })

  test('an excluded term removes the rows that carry it', () => {
    const slices = filterPublishers([publisher()], '!reasoner', 'all')
    expect(slices[0].models.map((m) => m.id)).toEqual(['deepseek-chat'])
  })

  test('a regex query matches on the model id', () => {
    const slices = filterPublishers([publisher()], '/^deepseek-c/', 'all')
    expect(slices[0].models.map((m) => m.id)).toEqual(['deepseek-chat'])
  })
})

describe('filterModels', () => {
  test('an empty query keeps every model', () => {
    expect(filterModels([model('a'), model('b')], '', 'all')).toHaveLength(2)
  })

  test('the status filter keeps only the requested state', () => {
    const models = [model('a'), model('b', { disabled: true })]
    expect(filterModels(models, '', 'enabled').map((m) => m.id)).toEqual(['a'])
    expect(filterModels(models, '', 'disabled').map((m) => m.id)).toEqual(['b'])
  })

  test('the name of a model is searched too', () => {
    const models = [model('a', { name: 'Opus Sonnet' })]
    expect(filterModels(models, 'sonnet', 'all')).toHaveLength(1)
  })
})

describe('shownCounts', () => {
  test('counts the states a bulk action would change', () => {
    expect(shownCounts([model('a'), model('b', { disabled: true })])).toEqual({
      enabled: 1,
      disabled: 1,
      total: 2,
    })
  })
})

describe('bulkTargets', () => {
  const models = [model('a'), model('b', { disabled: true })]

  test('enable targets the switched-off models', () => {
    expect(bulkTargets(models, true).map((m) => m.id)).toEqual(['b'])
  })

  test('disable targets the published models', () => {
    expect(bulkTargets(models, false).map((m) => m.id)).toEqual(['a'])
  })
})

describe('pagination', () => {
  test('the page count is at least one', () => {
    expect(modelsPageCount(0)).toBe(1)
    expect(modelsPageCount(460)).toBe(Math.ceil(460 / MODELS_PAGE_SIZE))
  })

  test('every page shows below the button budget', () => {
    expect(modelsPageItems(2, 5)).toEqual([1, 2, 3, 4, 5])
  })

  test('a long list keeps the first page, a window and the last page', () => {
    const items = modelsPageItems(5, 20)
    expect(items[0]).toBe(1)
    expect(items[items.length - 1]).toBe(20)
    expect(items.filter((i) => i === 'gap').length).toBe(2)
  })

  test('a page outside the range is clamped into it', () => {
    expect(modelsPageItems(99, 3)).toEqual([1, 2, 3])
    expect(modelsPageItems(0, 3)).toEqual([1, 2, 3])
  })

  test('a page shows only its own slice', () => {
    const items = Array.from({ length: 75 }, (_, i) => i)
    expect(pageSlice(items, 1)).toHaveLength(MODELS_PAGE_SIZE)
    expect(pageSlice(items, 3)[0]).toBe(60)
    expect(pageSlice(items, 3)).toHaveLength(15)
  })
})

describe('defaultPublisher', () => {
  test('the publisher with the most models opens first', () => {
    const summaries = summarizePublishers([
      publisher({ provider: 'a', models: [model('1')] }),
      publisher({ provider: 'b', models: [model('1'), model('2'), model('3')] }),
    ])
    expect(defaultPublisher(summaries)).toBe('b')
  })

  test('a publisher the operator can serve opens before a bigger one it cannot', () => {
    // A provider whose catalogue grew — or that has no connection because its
    // CLI is not installed — must not take the page away from the provider
    // that is actually connected.
    const summaries = summarizePublishers([
      publisher({ provider: 'connected', models: [model('1')] }),
      publisher({
        provider: 'disconnected',
        connected: false,
        active: false,
        models: [model('1'), model('2'), model('3')],
      }),
    ])
    expect(defaultPublisher(summaries)).toBe('connected')
  })

  test('with no connected publisher the biggest one still opens', () => {
    const summaries = summarizePublishers([
      publisher({ provider: 'a', connected: false, active: false, models: [model('1')] }),
      publisher({
        provider: 'b',
        connected: false,
        active: false,
        models: [model('1'), model('2'), model('3')],
      }),
    ])
    expect(defaultPublisher(summaries)).toBe('b')
  })

  test('no publisher opens nothing', () => {
    expect(defaultPublisher([])).toBe('')
  })
})
