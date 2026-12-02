<script lang="ts">
  import { onMount } from 'svelte'
  import Badge from '../lib/ui/Badge.svelte'
  import Button from '../lib/ui/Button.svelte'
  import Toggle from '../lib/ui/Toggle.svelte'
  import { api, type ModelInventoryEntry, type ModelInventoryProvider } from '../api/client'
  import { matchesSearch, parseSearchQuery } from '../lib/modelSearchFilter'
  import { notifications } from '../lib/notifications'

  // Central control for what /v1/models publishes.
  //
  // The backend already stores one disabled list per publisher (the provider
  // alias, or the "combos" bucket for combo names) and the listing endpoint
  // honours it, so this page is the aggregate surface: every model the gateway
  // can serve, grouped by publisher, writing the same rows the provider detail
  // page writes. One list, two views.
  //
  // The layout is a dense grouped list rather than cards: an install can carry
  // dozens of providers and hundreds of models, and a card per group spends
  // more space on padding than on the toggle it exists for.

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
  let collapsed = $state<Record<string, boolean>>({})
  let busy = $state<Record<string, boolean>>({})
  let bulkBusy = $state(false)

  const FILTERS: { id: StatusFilter; label: string }[] = [
    { id: 'all', label: 'All' },
    { id: 'enabled', label: 'Enabled' },
    { id: 'disabled', label: 'Disabled' },
  ]

  let totals = $derived.by(() => {
    let models = 0
    let disabled = 0
    for (const p of providers) {
      models += p.models.length
      disabled += p.models.filter((m) => m.disabled).length
    }
    return { models, disabled, enabled: models - disabled, providers: providers.length }
  })

  let filteredGroups = $derived.by(() => {
    const parsed = parseSearchQuery(search)
    // A query that names a provider ("deepseek") shows that provider's whole
    // list, so the bulk buttons can act on it without opening another filter.
    const providerQuery = parsed.isRegex || parsed.positiveTerms.length > 0
    return providers
      .map((group) => {
        const providerMatches =
          providerQuery &&
          matchesSearch({ id: group.provider, name: group.label, alias: group.id }, parsed)
        const models = group.models.filter((m) => {
          if (statusFilter === 'enabled' && m.disabled) return false
          if (statusFilter === 'disabled' && !m.disabled) return false
          return providerMatches || matchesSearch({ id: m.id, name: m.name }, parsed)
        })
        return { group, models }
      })
      .filter((entry) => entry.models.length > 0)
  })

  let shown = $derived.by(() => {
    let enabled = 0
    let disabled = 0
    for (const { models } of filteredGroups) {
      for (const m of models) {
        if (m.disabled) disabled++
        else enabled++
      }
    }
    return { enabled, disabled, total: enabled + disabled }
  })

  function setBusy(key: string, value: boolean) {
    busy = { ...busy, [key]: value }
  }

  function toggleCollapsed(key: string) {
    collapsed = { ...collapsed, [key]: !collapsed[key] }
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
   * Providers are separate storage rows, so each group is written on its own
   * and a failed group rolls back without discarding the groups that saved.
   */
  async function bulkSet(enabled: boolean) {
    if (bulkBusy) return
    const plan = new Map<string, { group: ModelInventoryProvider; entries: ModelInventoryEntry[] }>()
    for (const { group, models } of filteredGroups) {
      const entries = models.filter((m) => m.disabled === enabled)
      if (entries.length > 0) plan.set(group.provider, { group, entries })
    }
    await applyPlan(enabled, plan)
  }

  /** Bulk-flips every model a provider header owns, independent of the search. */
  async function groupSet(group: ModelInventoryProvider, enabled: boolean) {
    if (bulkBusy || busy[group.provider]) return
    const entries = group.models.filter((m) => m.disabled === enabled)
    if (entries.length === 0) return
    await applyPlan(enabled, new Map([[group.provider, { group, entries }]]))
  }

  async function applyPlan(
    enabled: boolean,
    plan: Map<string, { group: ModelInventoryProvider; entries: ModelInventoryEntry[] }>
  ) {
    if (plan.size === 0) return
    const targets = [...plan.values()].reduce((sum, item) => sum + item.entries.length, 0)
    // Hiding a whole catalog is one click away, so it asks first — the same
    // guard the provider detail page puts on its bulk disable. A single row
    // toggles directly, and enabling never needs a confirmation.
    if (!enabled && targets > 1 && !confirm(`Hide ${targets} models from /v1/models? They stay callable by id.`)) {
      return
    }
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

  onMount(load)
</script>

<div class="space-y-4">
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
    <div class="overflow-hidden rounded-xl border border-border bg-surface">
      <!-- Toolbar and list share one surface: the search, the filter and the
           rows they act on read as one control instead of four stacked cards. -->
      <div class="space-y-2 border-b border-border bg-surface-2/40 px-3 py-2.5">
        <!-- Row 1: search, then bulk + refresh. Phones get three 32px icon
             buttons so the row stays a single line; the labelled buttons are
             desktop-only, where there is room for them. -->
        <div class="flex items-center gap-2">
          <div class="relative min-w-0 flex-1 sm:max-w-sm">
            <span
              class="material-symbols-outlined pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-[16px] text-text-muted"
            >
              search
            </span>
            <input
              type="text"
              placeholder="Search model, id, or provider…"
              bind:value={search}
              aria-label="Search models"
              class="h-8 w-full rounded-[8px] border border-border bg-background pl-8 pr-8 text-xs text-text-main placeholder:text-text-muted focus:border-brand-500/50 focus:outline-none focus:ring-1 focus:ring-brand-500/40"
            />
            {#if search}
              <button
                type="button"
                onclick={() => (search = '')}
                aria-label="Clear search"
                class="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-text-muted transition-colors hover:bg-surface-2 hover:text-text-main"
              >
                <span class="material-symbols-outlined block text-[15px]">close</span>
              </button>
            {/if}
          </div>

          <div class="flex shrink-0 items-center gap-1 sm:hidden">
            <button
              type="button"
              onclick={() => bulkSet(true)}
              disabled={bulkBusy || shown.disabled === 0}
              aria-label="Enable shown"
              title="Enable every model the current search and filter show"
              class="inline-flex size-8 items-center justify-center rounded-[8px] border border-border bg-surface-2 text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-40"
            >
              <span class="material-symbols-outlined text-[16px]">visibility</span>
            </button>
            <button
              type="button"
              onclick={() => bulkSet(false)}
              disabled={bulkBusy || shown.enabled === 0}
              aria-label="Disable shown"
              title="Disable every model the current search and filter show"
              class="inline-flex size-8 items-center justify-center rounded-[8px] border border-border bg-surface-2 text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-40"
            >
              <span class="material-symbols-outlined text-[16px]">block</span>
            </button>
            <button
              type="button"
              onclick={load}
              disabled={loading}
              aria-label="Refresh models"
              title="Reload the inventory"
              class="inline-flex size-8 items-center justify-center rounded-[8px] border border-border bg-surface-2 text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-40"
            >
              <span class="material-symbols-outlined text-[16px] {loading ? 'animate-spin' : ''}">
                refresh
              </span>
            </button>
          </div>

          <div class="ml-auto hidden flex-wrap items-center gap-2 sm:flex">
            <span class="text-[11px] text-text-muted">
              {shown.total} of {totals.models} shown
            </span>
            <Button
              variant="outline"
              size="sm"
              icon="visibility"
              disabled={bulkBusy || shown.disabled === 0}
              title="Enable every model the current search and filter show"
              onclick={() => bulkSet(true)}
            >
              Enable shown
            </Button>
            <Button
              variant="outline"
              size="sm"
              icon="block"
              disabled={bulkBusy || shown.enabled === 0}
              title="Disable every model the current search and filter show"
              onclick={() => bulkSet(false)}
            >
              Disable shown
            </Button>
            <Button
              variant="secondary"
              size="sm"
              icon="refresh"
              loading={loading}
              onclick={load}
              title="Reload the inventory"
            >
              Refresh
            </Button>
          </div>
        </div>

        <!-- Row 2: the status filter, with the summary on desktop. Phones read
             the same counts from the filter chips, so the extra line is hidden
             rather than wrapped. -->
        <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
          <div class="inline-flex overflow-hidden rounded-[8px] border border-border text-[11px]">
            {#each FILTERS as filter (filter.id)}
              <button
                type="button"
                onclick={() => (statusFilter = filter.id)}
                aria-pressed={statusFilter === filter.id}
                class="flex h-8 items-center gap-1.5 border-r border-border px-2.5 font-medium transition-colors last:border-r-0 {statusFilter ===
                filter.id
                  ? 'bg-brand-500/10 text-brand-600 dark:text-brand-400'
                  : 'bg-background text-text-muted hover:bg-surface-2 hover:text-text-main'}"
              >
                {filter.label}
                <span class="font-code text-[10px] tabular-nums text-text-muted">
                  {filter.id === 'all'
                    ? totals.models
                    : filter.id === 'enabled'
                      ? totals.enabled
                      : totals.disabled}
                </span>
              </button>
            {/each}
          </div>

          <div class="ml-auto hidden items-center gap-x-2 text-[11px] text-text-muted sm:flex">
            <span><strong class="font-semibold text-text-main">{totals.enabled}</strong> published</span>
            <span aria-hidden="true">·</span>
            <span><strong class="font-semibold text-text-main">{totals.disabled}</strong> disabled</span>
            <span aria-hidden="true">·</span>
            <span>{totals.providers} source{totals.providers === 1 ? '' : 's'}</span>
            <span aria-hidden="true">·</span>
            <span>Select a provider header to fold its models away.</span>
          </div>
        </div>
      </div>

      {#if filteredGroups.length === 0}
        <div class="px-4 py-10 text-center text-sm text-text-muted">
          No model matches that search or filter.
        </div>
      {:else}
        {#each filteredGroups as { group, models } (group.provider)}
          {@const off = group.models.filter((m) => m.disabled).length}
          {@const status = statusOf(group)}
          <section class="border-b border-border last:border-b-0">
            <div
              class="flex items-center bg-surface-2/25 pr-1.5 transition-colors hover:bg-surface-2/70"
            >
              <button
                type="button"
                onclick={() => toggleCollapsed(group.provider)}
                aria-expanded={!collapsed[group.provider]}
                aria-label={`Toggle ${group.label || group.provider} models`}
                class="flex min-w-0 flex-1 items-center gap-2 py-1.5 pl-3 text-left"
              >
                <span
                  class="material-symbols-outlined text-[15px] text-text-muted transition-transform {collapsed[
                    group.provider
                  ]
                    ? '-rotate-90'
                    : ''}"
                >
                  expand_more
                </span>
                <span class="truncate text-xs font-semibold text-text-main">
                  {group.label || group.provider}
                </span>
                {#if group.kind === 'combos'}
                  <Badge tone="info" size="sm">combo</Badge>
                {:else}
                  <span class="hidden shrink-0 font-code text-[10px] text-text-subtle sm:inline">
                    {group.provider}
                  </span>
                  <span
                    class="size-1.5 shrink-0 rounded-full {status.dot}"
                    title={status.label}
                  ></span>
                {/if}
                <span class="ml-auto shrink-0 font-code text-[10px] tabular-nums text-text-muted">
                  {group.models.length - off}/{group.models.length}
                </span>
                {#if off > 0}
                  <Badge tone="danger" size="sm">{off} off</Badge>
                {/if}
              </button>

              <!-- Per-provider bulk on pointer layouts; phones use the toolbar
                   bulk over a search, which keeps the header to one line. -->
              <div class="hidden shrink-0 items-center gap-0.5 sm:flex">
                <button
                  type="button"
                  onclick={() => groupSet(group, true)}
                  disabled={bulkBusy || !!busy[group.provider] || off === 0}
                  aria-label={`Enable all ${group.label || group.provider} models`}
                  title={`Enable all ${group.label || group.provider} models (${off} off)`}
                  class="inline-flex size-7 items-center justify-center rounded-[6px] text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-30"
                >
                  <span class="material-symbols-outlined text-[15px]">visibility</span>
                </button>
                <button
                  type="button"
                  onclick={() => groupSet(group, false)}
                  disabled={bulkBusy || !!busy[group.provider] || off === group.models.length}
                  aria-label={`Disable all ${group.label || group.provider} models`}
                  title={`Disable all ${group.label || group.provider} models (${group.models.length - off} listed)`}
                  class="inline-flex size-7 items-center justify-center rounded-[6px] text-text-muted transition-colors hover:bg-red-500/10 hover:text-red-500 disabled:cursor-not-allowed disabled:opacity-30"
                >
                  <span class="material-symbols-outlined text-[15px]">block</span>
                </button>
              </div>
            </div>

            {#if !collapsed[group.provider]}
              <ul class="m-0 list-none divide-y divide-border-subtle p-0">
                {#each models as entry (entry.id)}
                  <li
                    class="flex items-center gap-2.5 py-1.5 pl-9 pr-3 transition-colors hover:bg-surface-2/40"
                  >
                    <Toggle
                      checked={!entry.disabled}
                      disabled={bulkBusy || !!busy[group.provider]}
                      label={`${entry.disabled ? 'Enable' : 'Disable'} ${entry.id}`}
                      title={`${entry.disabled ? 'Publish' : 'Hide'} ${entry.id}`}
                      size="sm"
                      onChange={(enabled) => toggleModel(group, entry, enabled)}
                    />
                    <span class="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2 gap-y-0.5">
                      <span
                        class="truncate font-code text-xs {entry.disabled
                          ? 'text-text-muted'
                          : 'text-text-main'}"
                      >
                        {entry.id}
                      </span>
                      {#if entry.name && entry.name !== entry.id}
                        <span class="truncate text-[11px] text-text-muted">{entry.name}</span>
                      {/if}
                    </span>
                    {#if entry.custom}
                      <Badge tone="primary" size="sm">custom</Badge>
                    {/if}
                    {#if entry.disabled}
                      <span
                        class="hidden shrink-0 text-[10px] uppercase tracking-wide text-text-subtle sm:inline"
                      >
                        hidden
                      </span>
                    {/if}
                  </li>
                {/each}
              </ul>
            {/if}
          </section>
        {/each}
      {/if}
    </div>
  {/if}
</div>
