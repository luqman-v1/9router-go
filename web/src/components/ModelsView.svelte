<script lang="ts">
  import { onMount } from 'svelte'
  import Badge from '../lib/ui/Badge.svelte'
  import Button from '../lib/ui/Button.svelte'
  import ConfirmModal from '../lib/ui/ConfirmModal.svelte'
  import { api, type ModelCaps, type ModelInventoryEntry, type ModelInventoryProvider } from '../api/client'
  import { notifications } from '../lib/notifications'
  import {
    bulkTargets,
    defaultPublisher,
    filterPublishers,
    inventoryTotals,
    modelsPageCount,
    modelsPageItems,
    pageSlice,
    shownCounts,
    summarizePublishers,
  } from '../lib/modelsViewState'
  import ModelList from './models/ModelList.svelte'
  import ModelProviderRail from './models/ModelProviderRail.svelte'
  import ModelsToolbar from './models/ModelsToolbar.svelte'

  // Central control for what /v1/models publishes.
  //
  // The backend already stores one disabled list per publisher (the provider
  // alias, or the "combos" bucket for combo names) and the listing endpoint
  // honours it, so this page is the aggregate surface: every model the gateway
  // can serve, grouped by publisher, writing the same rows the provider detail
  // page writes. One list, two views.
  //
  // The layout is a rail of publishers beside the selected publisher's models,
  // not a stack of groups. The old page opened every group, so its height grew
  // with the catalog — an install with a dozen connections produced a page
  // several thousand pixels tall, and finding one model meant scrolling past
  // every other provider's. Here the rail scrolls, the page does not grow, and
  // the models of one publisher are the only thing on screen.

  interface Props {
    onOpenProviders?: () => void
  }

  let { onOpenProviders = () => {} }: Props = $props()

  type StatusFilter = 'all' | 'enabled' | 'disabled'

  let providers = $state<ModelInventoryProvider[]>([])
  let loading = $state(true)
  let loadError = $state('')
  let search = $state('')
  let statusFilter = $state<StatusFilter>('all')
  let selectedProvider = $state('')
  let page = $state(1)
  let busy = $state<Record<string, boolean>>({})
  let bulkBusy = $state(false)
  /** Capabilities per publisher, fetched when a publisher is opened. */
  let capsByProvider = $state<Record<string, Record<string, ModelCaps>>>({})
  let capsPendingFor = $state('')
  /** The pending destructive action, awaiting the operator's confirmation. */
  let confirmState = $state<{
    title: string
    message: string
    confirmText: string
    onConfirm: () => void
  } | null>(null)

  let summaries = $derived(summarizePublishers(providers))
  let totals = $derived(inventoryTotals(providers))

  /**
   * The publisher on the right. The first visit opens the publisher with the
   * most models, so the operator lands on real content rather than an empty
   * pane. The choice is derived rather than stored: an explicit selection
   * always wins, and a publisher that disappears from the inventory falls
   * back to the default on its own.
   */
  let activeProvider = $derived(selectedProvider || defaultPublisher(summaries))

  /**
   * The publishers the search keeps, with the models that survive the status
   * filter. This is the rail's job: it tells the operator which publishers
   * hold a match, so a search across the catalogue still leads somewhere.
   */
  let slices = $derived(filterPublishers(providers, search, statusFilter))
  /**
   * The publishers the search keeps. Without a query that is every
   * publisher, so the rail is never dimmed for a reason the operator did
   * not ask for; with one it is the publishers that actually hold a match.
   */
  let matching = $derived(
    search.trim() ? new Set(slices.map((slice) => slice.publisher.provider)) : new Set<string>()
  )

  /**
   * The publisher on the right. It is looked up in the full inventory and
   * not in the search result, so opening a publisher that holds no model
   * shows its empty state instead of another publisher's rows.
   */
  let selectedGroup = $derived(
    providers.find((publisher) => publisher.provider === activeProvider) ?? null
  )

  /**
   * The models of the selected publisher the search keeps. A query that
   * names the publisher keeps its whole catalogue — "deepseek" means the
   * DeepSeek list, not the two models whose id happens to spell it.
   */
  let selectedModels = $derived(
    slices.find((slice) => slice.publisher.provider === activeProvider)?.models ?? []
  )
  let pageCount = $derived(modelsPageCount(selectedModels.length))
  let pageItems = $derived(modelsPageItems(page, pageCount))
  let visible = $derived(pageSlice(selectedModels, page))

  /**
   * Every model the search shows, across all publishers. This is the scope
   * of the toolbar's bulk actions: the operator asked for a search, and the
   * search is what the buttons act on.
   */
  let shownAll = $derived(slices.flatMap((slice) => slice.models))
  let shown = $derived(shownCounts(shownAll))

  /**
   * The counts of the publisher's whole catalogue, independent of the search.
   * The header buttons act on the publisher, so a filter that happens to hide
   * every row must not disable them.
   */
  let groupCounts = $derived(shownCounts(selectedGroup?.models ?? []))

  let caps = $derived(
    selectedGroup ? (capsByProvider[selectedGroup.id] ?? {}) : ({} as Record<string, ModelCaps>)
  )
  let capsPending = $derived(
    !!selectedGroup && capsPendingFor === selectedGroup.id && !capsByProvider[selectedGroup.id]
  )

  // A new search, filter or page resets to the first page, so the operator is
  // never left on a page that no longer exists.
  $effect(() => {
    void search
    void statusFilter
    page = 1
  })


  // The capabilities of a publisher are fetched when it is opened, not for the
  // whole registry: one request per publisher beats a request per model, and
  // a visit to a publisher is the only moment its chips are on screen.
  $effect(() => {
    const group = selectedGroup
    if (!group || group.kind === 'combos') return
    if (capsByProvider[group.id]) return
    const id = group.id
    capsPendingFor = id
    let cancelled = false
    api
      .getModelCaps(id)
      .then((data) => {
        if (cancelled) return
        capsByProvider = { ...capsByProvider, [id]: data?.caps || {} }
      })
      .catch(() => {
        // A failed caps fetch leaves the rows without chips. The switches are
        // the page's job; the chips are context.
      })
      .finally(() => {
        if (!cancelled && capsPendingFor === id) capsPendingFor = ''
      })
    return () => {
      cancelled = true
    }
  })

  function setBusy(key: string, value: boolean) {
    busy = { ...busy, [key]: value }
  }

  function statusOf(group: ModelInventoryProvider): { label: string; dot: string } {
    if (group.kind === 'combos') return { label: 'Published by combos', dot: 'bg-info' }
    if (group.active) return { label: 'Active connection', dot: 'bg-emerald-500' }
    if (group.connected) return { label: 'Connection switched off', dot: 'bg-amber-500' }
    return { label: 'No connection', dot: 'bg-text-muted/50' }
  }

  async function load() {
    loading = true
    loadError = ''
    try {
      const res = await api.getModelInventory()
      providers = res.providers || []
    } catch {
      loadError = 'Could not load the model inventory.'
      notifications.error('Failed to load models')
    } finally {
      loading = false
    }
  }

  /** Writes the publisher's whole disabled list, the shape the API expects. */
  async function persist(group: ModelInventoryProvider) {
    const ids = group.models.filter((m) => m.disabled).map((m) => m.id)
    await api.saveDisabledModels(group.provider, ids)
  }

  async function toggleModel(group: ModelInventoryProvider, entry: ModelInventoryEntry, enabled: boolean) {
    if (busy[group.provider] || bulkBusy) return
    const before = entry.disabled
    entry.disabled = !enabled
    setBusy(group.provider, true)
    try {
      await persist(group)
    } catch {
      entry.disabled = before
      notifications.error(`Failed to update ${entry.id}`)
    } finally {
      setBusy(group.provider, false)
    }
  }

  /**
   * Applies one direction to every row the current search/filter shows.
   * Publishers are separate storage rows, so each group is written on its own
   * and a failed group rolls back without discarding the groups that saved.
   */
  async function bulkSet(enabled: boolean) {
    if (bulkBusy) return
    const plan = new Map<string, { group: ModelInventoryProvider; entries: ModelInventoryEntry[] }>()
    for (const slice of slices) {
      const entries = bulkTargets(slice.models, enabled) as ModelInventoryEntry[]
      if (entries.length > 0) plan.set(slice.publisher.provider, { group: slice.publisher, entries })
    }
    await applyPlan(enabled, plan)
  }

  /** Bulk-flips every model a publisher owns, independent of the search. */
  async function groupSet(group: ModelInventoryProvider, enabled: boolean) {
    if (bulkBusy || busy[group.provider]) return
    const entries = bulkTargets(group.models, enabled) as ModelInventoryEntry[]
    if (entries.length === 0) return
    await applyPlan(enabled, new Map([[group.provider, { group, entries }]]))
  }

  /**
   * The confirmation for a destructive bulk action. Hiding a whole catalog is
   * one click away, so it asks first — the same guard the provider detail page
   * puts on its bulk disable. A single row toggles directly, and enabling
   * never needs a confirmation.
   */
  function askConfirm(
    title: string,
    message: string,
    confirmText: string,
    onConfirm: () => void
  ) {
    confirmState = { title, message, confirmText, onConfirm }
  }

  async function applyPlan(
    enabled: boolean,
    plan: Map<string, { group: ModelInventoryProvider; entries: ModelInventoryEntry[] }>
  ) {
    if (plan.size === 0) return
    const targets = [...plan.values()].reduce((sum, item) => sum + item.entries.length, 0)
    if (!enabled && targets > 1) {
      askConfirm(
        'Hide models',
        `Hide ${targets} model${targets === 1 ? '' : 's'} from /v1/models? They stay callable by id.`,
        'Hide them',
        () => void runPlan(enabled, plan)
      )
      return
    }
    await runPlan(enabled, plan)
  }

  async function runPlan(
    enabled: boolean,
    plan: Map<string, { group: ModelInventoryProvider; entries: ModelInventoryEntry[] }>
  ) {
    bulkBusy = true
    let changed = 0
    let failed = 0
    for (const [key, { group, entries }] of plan) {
      const before = entries.map((m) => m.disabled)
      for (const entry of entries) entry.disabled = !enabled
      setBusy(key, true)
      try {
        await persist(group)
        changed += entries.length
      } catch {
        entries.forEach((entry, i) => (entry.disabled = before[i]))
        failed += entries.length
      } finally {
        setBusy(key, false)
      }
    }
    bulkBusy = false

    if (changed > 0) {
      notifications.success(
        `${changed} model${changed === 1 ? '' : 's'} ${enabled ? 'enabled' : 'disabled'}`
      )
    }
    if (failed > 0) {
      notifications.error(`Failed to update ${failed} model${failed === 1 ? '' : 's'}`)
    }
  }

  /** "/" focuses the search field from anywhere on the page. */
  function onPageKeydown(event: KeyboardEvent) {
    if (event.key !== '/' || event.metaKey || event.ctrlKey || event.altKey) return
    const target = event.target as HTMLElement | null
    if (target && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.isContentEditable)) {
      return
    }
    event.preventDefault()
    toolbar?.focusSearch()
  }

  /** The toolbar, for the "/" shortcut that focuses its search field. */
  let toolbar: { focusSearch: () => void } | undefined = $state()

  onMount(load)
</script>

<svelte:window onkeydown={onPageKeydown} />

<div class="flex min-h-0 flex-1 flex-col gap-3">
  <h1 class="sr-only">Models</h1>

  {#if loading}
    <div class="rounded-xl border border-border bg-surface px-4 py-6 text-sm text-text-muted">
      Loading models…
    </div>
  {:else if loadError}
    <div class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-border bg-surface px-4 py-4">
      <p class="text-sm text-text-muted">{loadError}</p>
      <Button variant="secondary" size="sm" onclick={load}>Retry</Button>
    </div>
  {:else if providers.length === 0}
    <div class="rounded-xl border border-dashed border-border bg-surface px-4 py-8 text-center">
      <p class="text-sm font-medium text-text-main">No models yet</p>
      <p class="mx-auto mt-1 max-w-md text-sm text-text-muted">
        Add a provider connection first. Every model it can serve will show up here, and you can
        switch each one on or off at any time.
      </p>
      <div class="mt-4">
        <Button variant="primary" size="sm" onclick={onOpenProviders}>Go to Providers</Button>
      </div>
    </div>
  {:else}
    <!-- One toolbar row: the search, the status filter, the counts and the
         reload. The numbers live here and nowhere else, so the answer to
         "what does this publish?" is in one place. -->
    <ModelsToolbar
      {search}
      status={statusFilter}
      {totals}
      {shown}
      busy={bulkBusy}
      {loading}
      onSearch={(value) => (search = value)}
      onStatus={(value) => (statusFilter = value)}
      onEnableShown={() => bulkSet(true)}
      onDisableShown={() => bulkSet(false)}
      onReload={load}
      bind:this={toolbar}
    />

    <!-- On a phone the rail would take a quarter of a 390px screen and leave
         the models a sliver, so the publisher picker is a dropdown there
         instead. It carries the same counts, so the operator knows what a
         publisher holds before opening it. -->
    <div class="lg:hidden">
      <label class="sr-only" for="models-publisher-picker">Publisher</label>
      <select
        id="models-publisher-picker"
        value={selectedGroup?.provider ?? ''}
        onchange={(e) => (selectedProvider = (e.target as HTMLSelectElement).value)}
        class="h-10 w-full rounded-[10px] border border-border bg-surface px-2 text-xs text-text-main focus:border-brand-500/50 focus:outline-none focus:ring-1 focus:ring-brand-500/40"
      >
        {#each summaries as summary (summary.publisher.provider)}
          <option value={summary.publisher.provider}>
            {summary.label} — {summary.enabled}/{summary.total} published
          </option>
        {/each}
      </select>
    </div>

    <!-- The two panes. The rail is desktop-only; the dropdown above takes its
         place on a phone. -->
    <div class="flex min-h-0 flex-1 flex-col gap-3 lg:flex-row">
      <div class="hidden w-64 shrink-0 lg:block">
        <ModelProviderRail
          {summaries}
          selected={selectedGroup?.provider ?? ''}
          {matching}
          onSelect={(provider) => (selectedProvider = provider)}
        />
      </div>

      <div
        class="flex min-h-0 flex-1 flex-col overflow-hidden rounded-xl border border-border bg-surface"
      >
        {#if selectedGroup}
          {@const status = statusOf(selectedGroup)}
          <div
            class="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2 border-b border-border bg-surface-2/40 px-3 py-2"
          >
            <span class="text-xs font-semibold text-text-main">
              {selectedGroup.label || selectedGroup.provider}
            </span>
            <span class="hidden shrink-0 font-code text-[10px] text-text-subtle sm:inline">
              {selectedGroup.provider}
            </span>
            {#if selectedGroup.kind === 'combos'}
              <Badge tone="info" size="sm">combo</Badge>
            {:else}
              <span class="size-1.5 shrink-0 rounded-full {status.dot}" title={status.label}></span>
            {/if}
            <span class="font-code text-[10px] tabular-nums text-text-muted">
              {groupCounts.enabled}/{selectedGroup.models.length} published
            </span>

            <div class="ml-auto flex items-center gap-1">
              <button
                type="button"
                onclick={() => groupSet(selectedGroup, true)}
                disabled={bulkBusy || !!busy[selectedGroup.provider] || groupCounts.disabled === 0}
                aria-label={`Enable all ${selectedGroup.label || selectedGroup.provider} models`}
                title={`Enable all ${selectedGroup.label || selectedGroup.provider} models`}
                class="inline-flex size-7 items-center justify-center rounded-[6px] text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-30"
              >
                <span class="material-symbols-outlined text-[15px]">visibility</span>
              </button>
              <button
                type="button"
                onclick={() => groupSet(selectedGroup, false)}
                disabled={bulkBusy || !!busy[selectedGroup.provider] || groupCounts.enabled === 0}
                aria-label={`Disable all ${selectedGroup.label || selectedGroup.provider} models`}
                title={`Disable all ${selectedGroup.label || selectedGroup.provider} models`}
                class="inline-flex size-7 items-center justify-center rounded-[6px] text-text-muted transition-colors hover:bg-red-500/10 hover:text-red-500 disabled:cursor-not-allowed disabled:opacity-30"
              >
                <span class="material-symbols-outlined text-[15px]">block</span>
              </button>
            </div>
          </div>

          {#if selectedModels.length === 0}
            <!-- Two different empties, and they need different words: a
                 publisher with no catalogue is a fact about the installation,
                 while an empty result is a fact about the search. -->
            <div class="flex flex-1 flex-col items-center justify-center px-4 py-10 text-center">
              <p class="text-sm text-text-muted">
                {#if groupCounts.total === 0}
                  {selectedGroup.label || selectedGroup.provider} publishes no model yet.
                {:else}
                  No model of {selectedGroup.label || selectedGroup.provider} matches that search or
                  filter.
                {/if}
              </p>
              {#if groupCounts.total > 0}
                <button
                  type="button"
                  onclick={() => {
                    search = ''
                    statusFilter = 'all'
                  }}
                  class="mt-2 text-xs font-medium text-brand-600 transition-colors hover:text-brand-500 dark:text-brand-400"
                >
                  Clear the search and filter
                </button>
              {/if}
            </div>
          {:else}
            <div class="min-h-0 flex-1 overflow-y-auto custom-scrollbar">
              <ModelList
                rows={visible}
                {caps}
                {capsPending}
                busy={bulkBusy}
                onToggle={(row, enabled) => toggleModel(selectedGroup, row, enabled)}
              />
            </div>

            {#if pageCount > 1}
              <nav
                class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-border-subtle bg-surface-2/40 px-3 py-1.5 text-[11px] text-text-muted"
                aria-label="Pagination"
              >
                <span>
                  Page {page} of {pageCount} · {selectedModels.length} model{selectedModels.length ===
                  1
                    ? ''
                    : 's'}
                </span>
                <div class="flex flex-wrap items-center gap-1">
                  <button
                    type="button"
                    onclick={() => (page = Math.max(1, page - 1))}
                    disabled={page <= 1}
                    aria-label="Previous page"
                    class="inline-flex h-7 items-center rounded-md border border-border bg-surface px-2 text-[11px] font-medium text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    Prev
                  </button>
                  {#each pageItems as item, i (i)}
                    {#if item === 'gap'}
                      <span class="px-0.5 text-text-subtle" aria-hidden="true">…</span>
                    {:else}
                      <button
                        type="button"
                        onclick={() => (page = item as number)}
                        aria-current={page === item ? 'page' : undefined}
                        aria-label="Page {item}"
                        class="inline-flex h-7 min-w-7 items-center justify-center rounded-md border px-1.5 text-[11px] font-medium tabular-nums transition-colors {page ===
                        item
                          ? 'border-brand-500 bg-brand-500/15 text-brand-600 dark:text-brand-400'
                          : 'border-border bg-surface text-text-main hover:bg-surface-3'}"
                      >
                        {item}
                      </button>
                    {/if}
                  {/each}
                  <button
                    type="button"
                    onclick={() => (page = Math.min(pageCount, page + 1))}
                    disabled={page >= pageCount}
                    aria-label="Next page"
                    class="inline-flex h-7 items-center rounded-md border border-border bg-surface px-2 text-[11px] font-medium text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    Next
                  </button>
                </div>
              </nav>
            {/if}
          {/if}
        {:else}
          <div class="flex flex-1 items-center justify-center px-4 py-10 text-center text-sm text-text-muted">
            No model matches that search or filter.
          </div>
        {/if}
      </div>
    </div>
  {/if}
</div>

<ConfirmModal
  isOpen={!!confirmState}
  title={confirmState?.title ?? ''}
  message={confirmState?.message ?? ''}
  confirmText={confirmState?.confirmText ?? 'Confirm'}
  onClose={() => (confirmState = null)}
  onConfirm={() => {
    const action = confirmState?.onConfirm
    confirmState = null
    action?.()
  }}
/>
