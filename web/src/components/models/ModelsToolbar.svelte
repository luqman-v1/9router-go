<script lang="ts">
  // The Models page's toolbar: the search, the status filter, the counts and
  // the bulk actions.
  //
  // It is one row and one place. The old page spread the same numbers over
  // three spots — the filter chips, a block on the right and a line of prose —
  // so the answer to "what does this publish?" had to be assembled by the
  // reader from three places.
  //
  // The bulk actions are the same in two registers: icon buttons on a phone,
  // where a labelled button would wrap the toolbar onto a third row, and
  // labelled buttons on a desktop, where the labels say what the icons mean.
  import Button from '../../lib/ui/Button.svelte'
  import type { ModelStatusFilter } from '../../lib/modelsViewState'

  interface Props {
    search: string
    status: ModelStatusFilter
    /** Totals over the whole inventory. */
    totals: { models: number; enabled: number; disabled: number }
    /** How many models the current search shows, and how many of those are off. */
    shown: { total: number; enabled: number; disabled: number }
    busy: boolean
    loading: boolean
    onSearch: (value: string) => void
    onStatus: (status: ModelStatusFilter) => void
    onEnableShown: () => void
    onDisableShown: () => void
    onReload: () => void
  }

  let {
    search,
    status,
    totals,
    shown,
    busy,
    loading,
    onSearch,
    onStatus,
    onEnableShown,
    onDisableShown,
    onReload,
  }: Props = $props()

  const FILTERS: { id: ModelStatusFilter; label: string }[] = [
    { id: 'all', label: 'All' },
    { id: 'enabled', label: 'Enabled' },
    { id: 'disabled', label: 'Disabled' },
  ]

  let searchInput = $state<HTMLInputElement | undefined>()

  /** Focuses the search field from outside the toolbar. */
  export function focusSearch() {
    searchInput?.focus()
  }
</script>

<div class="flex flex-wrap items-center gap-2 rounded-xl border border-border bg-surface px-3 py-2">
  <div class="relative min-w-0 flex-1 sm:max-w-sm">
    <span
      class="material-symbols-outlined pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-[16px] text-text-muted"
    >
      search
    </span>
    <input
      type="text"
      placeholder="Search model, id, or provider…"
      bind:this={searchInput}
      value={search}
      oninput={(e) => onSearch(e.currentTarget.value)}
      aria-label="Search models"
      class="h-8 w-full rounded-[8px] border border-border bg-background pl-8 pr-8 text-xs text-text-main placeholder:text-text-muted focus:border-brand-500/50 focus:outline-none focus:ring-1 focus:ring-brand-500/40"
    />
    {#if search}
      <button
        type="button"
        onclick={() => onSearch('')}
        aria-label="Clear search"
        class="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-text-muted transition-colors hover:bg-surface-2 hover:text-text-main"
      >
        <span class="material-symbols-outlined block text-[15px]">close</span>
      </button>
    {/if}
  </div>

  <div class="inline-flex overflow-hidden rounded-[8px] border border-border text-[11px]">
    {#each FILTERS as filter (filter.id)}
      <button
        type="button"
        onclick={() => onStatus(filter.id)}
        aria-pressed={status === filter.id}
        class="flex h-8 items-center gap-1.5 border-r border-border px-2.5 font-medium transition-colors last:border-r-0 {status ===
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

  <div class="ml-auto flex items-center gap-2">
    <span class="hidden text-[11px] text-text-muted sm:inline">
      {shown.total} of {totals.models} shown · {totals.enabled} published · {totals.disabled} disabled
    </span>

    <span class="flex items-center gap-1 sm:hidden">
      <button
        type="button"
        onclick={onEnableShown}
        disabled={busy || shown.disabled === 0}
        aria-label="Enable shown"
        title="Enable every model the current search and filter show"
        class="inline-flex size-8 items-center justify-center rounded-[8px] border border-border bg-surface-2 text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-40"
      >
        <span class="material-symbols-outlined text-[16px]">visibility</span>
      </button>
      <button
        type="button"
        onclick={onDisableShown}
        disabled={busy || shown.enabled === 0}
        aria-label="Disable shown"
        title="Disable every model the current search and filter show"
        class="inline-flex size-8 items-center justify-center rounded-[8px] border border-border bg-surface-2 text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:cursor-not-allowed disabled:opacity-40"
      >
        <span class="material-symbols-outlined text-[16px]">block</span>
      </button>
    </span>

    <span class="hidden items-center gap-2 sm:flex">
      <Button
        variant="outline"
        size="sm"
        icon="visibility"
        disabled={busy || shown.disabled === 0}
        title="Enable every model the current search and filter show"
        onclick={onEnableShown}
      >
        Enable shown
      </Button>
      <Button
        variant="outline"
        size="sm"
        icon="block"
        disabled={busy || shown.enabled === 0}
        title="Disable every model the current search and filter show"
        onclick={onDisableShown}
      >
        Disable shown
      </Button>
    </span>

    <Button
      variant="secondary"
      size="sm"
      icon="refresh"
      {loading}
      onclick={onReload}
      title="Reload the inventory"
    >
      <span class="hidden sm:inline">Refresh</span>
    </Button>
  </div>
</div>
