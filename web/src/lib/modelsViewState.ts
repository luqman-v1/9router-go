// Pure logic for the Models page.
//
// The page is a two-pane layout: a rail of publishers on the left, the
// selected publisher's models on the right. Everything that decides *what*
// the panes show lives here, so the arithmetic is testable without a component
// mount and the two panes cannot drift apart.
//
// The search vocabulary is the one the rest of the dashboard already uses
// (lib/modelSearchFilter): whitespace-separated terms, `!term` (or `-term`) to
// exclude, quoted phrases and /regex/ for a pattern. A query that names a
// publisher ("deepseek") selects that publisher's whole model list, so the
// bulk actions can act on it without the operator first opening it.

import { matchesSearch, parseSearchQuery } from './modelSearchFilter'

export type ModelStatusFilter = 'all' | 'enabled' | 'disabled'

export interface ModelRow {
  id: string
  name?: string
  custom?: boolean
  disabled: boolean
}

export interface ModelPublisher {
  /** The storage alias the disabled list is written under. */
  provider: string
  /** The canonical provider id; differs from `provider` for aliased providers. */
  id: string
  /** "combos" for the synthetic combo group; absent for a provider group. */
  kind?: 'combos' | string
  label?: string
  connected: boolean
  active: boolean
  models: ModelRow[]
}

/** One publisher plus the counts the rail row draws. */
export interface PublisherSummary {
  publisher: ModelPublisher
  label: string
  total: number
  enabled: number
  disabled: number
}

/** Totals across every publisher. */
export interface InventoryTotals {
  models: number
  enabled: number
  disabled: number
  publishers: number
}

/** A publisher together with the models the current search and filter keep. */
export interface PublisherSlice {
  publisher: ModelPublisher
  models: ModelRow[]
}

export function publisherLabel(publisher: ModelPublisher): string {
  return publisher.label || publisher.provider
}

/** Counts per publisher: how many models it publishes and how many are off. */
export function summarizePublishers(publishers: ModelPublisher[]): PublisherSummary[] {
  return publishers.map((publisher) => {
    let disabled = 0
    for (const model of publisher.models) {
      if (model.disabled) disabled++
    }
    const total = publisher.models.length
    return {
      publisher,
      label: publisherLabel(publisher),
      total,
      enabled: total - disabled,
      disabled,
    }
  })
}

/** Totals over every publisher, used by the header counts. */
export function inventoryTotals(publishers: ModelPublisher[]): InventoryTotals {
  let models = 0
  let disabled = 0
  for (const publisher of publishers) {
    models += publisher.models.length
    for (const model of publisher.models) {
      if (model.disabled) disabled++
    }
  }
  return { models, enabled: models - disabled, disabled, publishers: publishers.length }
}

/**
 * The publishers the search keeps, with the models that survive the status
 * filter.
 *
 * A query that names a publisher ("deepseek") keeps that publisher's whole
 * model list, so the bulk buttons act on it without the operator first opening
 * it. Every other query filters model by model.
 */
export function filterPublishers(
  publishers: ModelPublisher[],
  query: string,
  status: ModelStatusFilter
): PublisherSlice[] {
  const parsed = parseSearchQuery(query)
  // A query that names a provider shows that provider's whole list.
  const providerQuery = parsed.isRegex || parsed.positiveTerms.length > 0

  return publishers
    .map((publisher) => {
      const providerMatches =
        providerQuery &&
        matchesSearch({ id: publisher.provider, name: publisher.label, alias: publisher.id }, parsed)
      const models = publisher.models.filter((model) => {
        if (!matchesStatus(model, status)) return false
        if (providerMatches) return true
        return matchesSearch({ id: model.id, name: model.name }, parsed)
      })
      return { publisher, models }
    })
    .filter((slice) => slice.models.length > 0)
}

/** The models of one publisher that survive the search and the status filter. */
export function filterModels(
  models: ModelRow[],
  query: string,
  status: ModelStatusFilter
): ModelRow[] {
  const parsed = parseSearchQuery(query)
  return models.filter((model) => {
    if (!matchesStatus(model, status)) return false
    return matchesSearch({ id: model.id, name: model.name }, parsed)
  })
}

function matchesStatus(model: ModelRow, status: ModelStatusFilter): boolean {
  if (status === 'enabled') return !model.disabled
  if (status === 'disabled') return model.disabled
  return true
}

export interface ShownCounts {
  enabled: number
  disabled: number
  total: number
}

/**
 * The counts of the models a search shows: how many are published, how many
 * are switched off. This is what the operator would change if they pressed
 * "enable shown" or "disable shown" right now.
 */
export function shownCounts(models: ModelRow[]): ShownCounts {
  let enabled = 0
  let disabled = 0
  for (const model of models) {
    if (model.disabled) disabled++
    else enabled++
  }
  return { enabled, disabled, total: enabled + disabled }
}

/** The models a bulk action in one direction touches. */
export function bulkTargets(models: ModelRow[], enable: boolean): ModelRow[] {
  return models.filter((model) => model.disabled === enable)
}

/**
 * Items per page in the model list. A publisher with 72 models would draw 72
 * rows without it, and the dashboard is served from a small box — the list is
 * the one surface that can grow without bound.
 */
export const MODELS_PAGE_SIZE = 30

/**
 * Page count for a filtered model list, always at least 1 so the control is
 * never blank.
 */
export function modelsPageCount(total: number, pageSize = MODELS_PAGE_SIZE): number {
  return Math.max(1, Math.ceil(total / pageSize))
}

export type ModelsPageItem = number | 'gap'

/**
 * The page buttons to draw, in order. Below `maxButtons` every page shows;
 * above it the list keeps the first page, the last page and a window around
 * the current one, with a `gap` marking each elided run. Keeping the
 * endpoints means the last page of a 460-model catalogue is one click away,
 * not one scroll.
 */
export function modelsPageItems(
  current: number,
  total: number,
  maxButtons = 7
): ModelsPageItem[] {
  const last = Math.max(1, total)
  const clamped = Math.min(Math.max(1, current), last)
  if (last <= maxButtons) return Array.from({ length: last }, (_, i) => i + 1)

  const inner = maxButtons - 4
  const start = Math.max(2, Math.min(clamped - Math.floor(inner / 2), last - inner))
  const end = start + inner - 1

  const out: ModelsPageItem[] = [1]
  if (start === 3) out.push(2)
  else if (start > 3) out.push('gap')
  for (let p = start; p <= end; p++) out.push(p)
  if (end === last - 2) out.push(last - 1)
  else if (end < last - 2) out.push('gap')
  out.push(last)
  return out
}

/** The slice of the filtered list one page shows. */
export function pageSlice<T>(items: T[], page: number, pageSize = MODELS_PAGE_SIZE): T[] {
  const start = (page - 1) * pageSize
  return items.slice(start, start + pageSize)
}

/**
 * The publisher to open on a first visit.
 *
 * A publisher with a live connection comes first: the operator can actually
 * serve those models, and landing on a publisher with no connection shows a
 * catalogue they cannot use. Among the usable ones the biggest catalogue wins,
 * so the operator still lands on real content rather than an empty pane.
 *
 * The size alone is not enough of a rule. A provider that publishes many
 * models but has no connection — a no-auth lane the operator never signed
 * into, a CLI that is not installed — used to win the page over the provider
 * that is actually connected, because a catalogue grew and the landing
 * publisher changed with it.
 */
export function defaultPublisher(summaries: PublisherSummary[]): string {
  if (summaries.length === 0) return ''
  const usable = summaries.filter((summary) => summary.publisher.connected)
  const pool = usable.length > 0 ? usable : summaries
  let best = pool[0]
  for (const summary of pool) {
    if (summary.total > best.total) best = summary
  }
  return best.publisher.provider
}
