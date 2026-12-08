<script lang="ts">
  import type { ModelListFilter, SortMode } from './modelListFilter'

  interface Props {
    filter: ModelListFilter
    onChange: (next: ModelListFilter) => void
    /** Compatible nodes have no disabled-models concept; hide those chips. */
    showStatus?: boolean
    /**
     * Capabilities at least one visible row actually has. A chip whose
     * capability no row carries is hidden: on a compatible node whose
     * imported models declare no flags, "Vision" would filter everything
     * out and read as a bug rather than as "none of these have it".
     */
    availableCaps?: { thinking: boolean; vision: boolean; search: boolean; free: boolean; jailbreak: boolean }
  }

  let { filter, onChange, showStatus = true, availableCaps }: Props = $props()

  interface Chip {
    key: string
    label: string
    on: boolean
    title: string
    toggle: () => void
  }

  // Chips are derived, not stored: the filter object is the single source
  // of truth, so a "reset" that clears the object clears the chips too.
  // A capability no visible row carries is not offered: the chip would
  // empty the list and read as a bug. `availableCaps` undefined means
  // "not computed yet" — show everything until the caller knows.
  let capChips = $derived<Chip[]>([
    {
      key: 'thinking',
      label: 'Thinking',
      on: filter.caps.thinking,
      title: 'Models that accept a reasoning level',
      toggle: () => onChange({ ...filter, caps: { ...filter.caps, thinking: !filter.caps.thinking } }),
    },
    {
      key: 'vision',
      label: 'Vision',
      on: filter.caps.vision,
      title: 'Models that accept image input',
      toggle: () => onChange({ ...filter, caps: { ...filter.caps, vision: !filter.caps.vision } }),
    },
    {
      key: 'search',
      label: 'Web search',
      on: filter.caps.search,
      title: 'Models with live web search',
      toggle: () => onChange({ ...filter, caps: { ...filter.caps, search: !filter.caps.search } }),
    },
    {
      key: 'free',
      label: 'Free tier',
      on: filter.caps.free,
      title: 'Models on the provider free tier',
      toggle: () => onChange({ ...filter, caps: { ...filter.caps, free: !filter.caps.free } }),
    },
    {
      key: 'jailbreak',
      label: 'Jailbreak',
      on: filter.caps.jailbreak,
      title: 'Uncensored / unrestricted models — accept prompts a filtered model refuses',
      toggle: () => onChange({ ...filter, caps: { ...filter.caps, jailbreak: !filter.caps.jailbreak } }),
    },
  ].filter((chip) => !availableCaps || availableCaps[chip.key as keyof typeof availableCaps]))

  let statusChips = $derived<Chip[]>([
    {
      key: 'available',
      label: 'Available',
      on: filter.status.available,
      title: 'Enabled and usable — not disabled, not failed, not deprecated',
      toggle: () => onChange({ ...filter, status: { ...filter.status, available: !filter.status.available } }),
    },
    {
      key: 'unavailable',
      label: 'Unavailable',
      on: filter.status.unavailable,
      title: 'Listed but not usable: disabled, failed its last probe, or deprecated',
      toggle: () => onChange({ ...filter, status: { ...filter.status, unavailable: !filter.status.unavailable } }),
    },
    {
      key: 'disabled',
      label: 'Disabled',
      on: filter.status.disabled,
      title: 'Switched off by you',
      toggle: () => onChange({ ...filter, status: { ...filter.status, disabled: !filter.status.disabled } }),
    },
    {
      key: 'error',
      label: 'Error',
      on: filter.status.error,
      title: 'Last probe failed, or the account is in cooldown',
      toggle: () => onChange({ ...filter, status: { ...filter.status, error: !filter.status.error } }),
    },
    {
      key: 'untested',
      label: 'Untested',
      on: filter.status.untested,
      title: 'Never probed',
      toggle: () => onChange({ ...filter, status: { ...filter.status, untested: !filter.status.untested } }),
    },
    {
      key: 'deprecated',
      label: 'Deprecated',
      on: filter.status.deprecated,
      title: 'Retired upstream',
      toggle: () => onChange({ ...filter, status: { ...filter.status, deprecated: !filter.status.deprecated } }),
    },
  ])

  // Every order is offered. The earlier build hid the latency orders until
  // something had been probed, which meant the control changed shape between
  // visits — an operator who had not tested yet could not discover the option
  // existed. The register-date orders are always meaningful on a compatible
  // node (every row there was added by someone) and harmless elsewhere.
  const SORT_LABELS: Record<SortMode, string> = {
    registry: 'Registry order',
    'added-desc': 'Register date — newest',
    'added-asc': 'Register date — oldest',
    az: 'A–Z',
    za: 'Z–A',
    'latency-asc': 'Latency — fastest',
    'latency-desc': 'Latency — slowest',
  }

  function setSort(sort: SortMode) {
    onChange({ ...filter, sort })
  }

</script>

{#snippet filterRow(label: string, chips: Chip[])}
  <div role="group" aria-label={label} class="grid min-w-0 grid-cols-[4.5rem_minmax(0,1fr)] items-start gap-2">
    <span class="pt-2 text-xs font-medium text-text-muted sm:pt-1.5">{label}</span>
    <div class="flex min-w-0 flex-wrap gap-1.5">
      {#each chips as chip (chip.key)}
        <button
          type="button"
          aria-pressed={chip.on}
          onclick={chip.toggle}
          title={chip.title}
          class="inline-flex min-h-9 cursor-pointer items-center rounded-full border px-2.5 text-xs font-semibold leading-none transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand-500 sm:min-h-7 {chip.on
            ? 'border-brand-500/40 bg-brand-500/10 text-brand-600 hover:bg-brand-500/20 dark:text-brand-400'
            : 'border-border bg-surface text-text-muted hover:bg-surface-2 hover:text-text-main'}"
        >
          {chip.label}
        </button>
      {/each}
    </div>
  </div>
{/snippet}

<div class="flex flex-col gap-2.5">
  {#if capChips.length > 0}
    {@render filterRow('Capabilities', capChips)}
  {/if}
  {#if showStatus}
    {@render filterRow('Status', statusChips)}
  {/if}
  <div class="grid grid-cols-[4.5rem_minmax(0,1fr)] items-center gap-2">
    <span class="text-xs font-medium text-text-muted">Order</span>
    <select
      aria-label="Sort models"
      value={filter.sort}
      onchange={(event) => setSort(event.currentTarget.value as SortMode)}
      class="h-7 min-w-0 max-w-56 rounded-lg border border-border bg-surface px-2 text-xs text-text-main"
    >
      {#each Object.entries(SORT_LABELS) as [mode, label] (mode)}
        <option value={mode}>{label}</option>
      {/each}
    </select>
  </div>
</div>
