<script lang="ts">
  import { onMount } from 'svelte'
  import { emailPrivacy } from '../../lib/privacy'
  import Menu from '../../lib/ui/Menu.svelte'
  import MenuItem from '../../lib/ui/MenuItem.svelte'
  import { maxPanelWidth, placePanel, placementStyle } from '../../lib/ui/menuPosition'
  import { portal } from '../../lib/ui/portal'
  import { getIconPath } from '../connections/types'
  import { ACCOUNT_FILTER_OPTIONS, QUOTA_SORT_OPTIONS } from './types'

  interface Props {
    providerFilter?: string
    accountFilter?: string
    quotaSortMode?: string
    expiringFirst?: boolean
    autoRefresh?: boolean
    providerOptions: string[]
    selectedProviderLabel: string
    countdown: number
    refreshingAll: boolean
    bulkToggling: boolean
    providerLabel: (provider: string) => string
    onProviderFilterChange?: (provider: string) => void
    onAccountFilterChange?: () => void
    onDisableDepleted?: () => void
    onEnableAvailable?: () => void
    onRefreshAll?: () => void
  }

  let {
    providerFilter = $bindable('all'),
    accountFilter = $bindable('all'),
    quotaSortMode = $bindable('default'),
    expiringFirst = $bindable(false),
    autoRefresh = $bindable(true),
    providerOptions,
    selectedProviderLabel,
    countdown,
    refreshingAll,
    bulkToggling,
    providerLabel,
    onProviderFilterChange,
    onAccountFilterChange,
    onDisableDepleted,
    onEnableAvailable,
    onRefreshAll,
  }: Props = $props()

  let providerMenuOpen = $state(false)
  // The provider panel is `position: fixed` so it cannot be clipped by the
  // page's scroll container; measuring it against the trigger keeps it on
  // screen at phone widths (issue #224).
  let providerDropdownRoot: HTMLDivElement | null = $state(null)
  let providerDropdownPanel: HTMLDivElement | null = $state(null)
  let providerPanelStyle = $state('')

  /** The panel's preferred width, capped against the viewport at placement. */
  const PROVIDER_PANEL_MIN_WIDTH = '16rem'

  function placeProviderPanel(): void {
    const trigger = providerDropdownRoot?.querySelector('button')
    if (!trigger || !providerDropdownPanel) return
    providerPanelStyle = `${placementStyle(
      placePanel({
        align: 'left',
        rect: trigger.getBoundingClientRect(),
        panelWidth: providerDropdownPanel.offsetWidth,
      }),
    )};max-width:${maxPanelWidth()};min-width:min(${PROVIDER_PANEL_MIN_WIDTH}, ${maxPanelWidth()})`
  }


  // The panel's width is only known once it renders, so placement runs on the
  // render that opens it rather than on the click.
  $effect(() => {
    if (providerMenuOpen && providerDropdownPanel) placeProviderPanel()
  })

function selectProviderFilter(provider: string) {
  providerMenuOpen = false
  onProviderFilterChange?.(provider)
}

function handleAccountFilterChange() {
  onAccountFilterChange?.()
}

function handleDisableDepleted() {
  onDisableDepleted?.()
}

function handleEnableAvailable() {
  onEnableAvailable?.()
}

function refreshAll(_force?: boolean) {
  onRefreshAll?.()
}

  onMount(() => {
    // The provider filter closes when a click lands outside either the trigger
    // or the panel. The panel is `position: fixed` and detached from the
    // trigger's subtree, so `closest()` on an ancestor id would no longer
    // cover it (issue #224).
    function handleDocClick(e: MouseEvent): void {
      const target = e.target as HTMLElement | null
      if (
        !providerDropdownRoot?.contains(target) &&
        !providerDropdownPanel?.contains(target)
      ) {
        providerMenuOpen = false
      }
    }
    document.addEventListener('click', handleDocClick)

    function repositionProviderPanel(): void {
      placeProviderPanel()
    }
    window.addEventListener('resize', repositionProviderPanel)
    window.addEventListener('scroll', repositionProviderPanel, true)

    return () => {
      document.removeEventListener('click', handleDocClick)
      window.removeEventListener('resize', repositionProviderPanel)
      window.removeEventListener('scroll', repositionProviderPanel, true)
    }
  })
</script>

  <!-- Header Controls -->
  <!-- Header Controls: what the operator filters by stays visible, and every
       verb moves into one menu. Email masking, expiring-first ordering, both
       bulk toggles, auto-refresh and refresh were six more controls in this
       row, which is what made it wrap onto a second line (issue #224). -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-end">
    <div class="flex flex-wrap items-center gap-1.5">
      <!-- Provider filter dropdown -->
      <div class="relative" bind:this={providerDropdownRoot}>
        <button
          type="button"
          onclick={() => (providerMenuOpen = !providerMenuOpen)}
          class="flex h-11 sm:h-8 items-center justify-between gap-1 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main transition-colors hover:bg-surface-3"
          aria-haspopup="menu"
          aria-expanded={providerMenuOpen}
          title="Filter quota providers"
        >
          <span class="flex min-w-0 items-center gap-1.5">
            {#if providerFilter === 'all'}
              <span class="material-symbols-outlined text-[14px] text-text-muted">apps</span>
            {:else}
              <img
                src={getIconPath(providerFilter)}
                alt={providerFilter}
                class="size-[18px] rounded object-contain"
                onerror={(e) => {
                  ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                }}
              />
            {/if}
            <span class="hidden truncate lg:inline">{selectedProviderLabel}</span>
          </span>
          <span class="material-symbols-outlined text-[14px] text-text-muted">expand_more</span>
        </button>

        {#if providerMenuOpen}
          <div
            use:portal
            bind:this={providerDropdownPanel}
            role="menu"
            aria-label="Filter quota providers"
            tabindex="-1"
            style={providerPanelStyle}
            class="fixed z-50 w-max rounded-xl border border-border bg-surface p-1.5 shadow-[var(--shadow-elev)]"
          >
            <button
              type="button"
              onclick={() => selectProviderFilter('all')}
              class="flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-sm transition-colors {providerFilter ===
              'all'
                ? 'bg-brand-500/10 text-brand-500'
                : 'text-text-main hover:bg-surface-2'}"
            >
              <span class="material-symbols-outlined text-[22px]">apps</span>
              <span class="font-medium">All providers</span>
              {#if providerFilter === 'all'}
                <span class="material-symbols-outlined ml-auto text-[20px]">check</span>
              {/if}
            </button>
            <div class="my-1 h-px bg-border-subtle"></div>
            <div class="max-h-72 overflow-y-auto pr-1">
              {#each providerOptions as prov (prov)}
                <button
                  type="button"
                  onclick={() => selectProviderFilter(prov)}
                  class="flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-sm transition-colors {providerFilter ===
                  prov
                    ? 'bg-brand-500/10 text-brand-500'
                    : 'text-text-main hover:bg-surface-2'}"
                >
                  <img
                    src={getIconPath(prov)}
                    alt={prov}
                    class="size-6 rounded-md object-contain"
                    onerror={(e) => {
                      ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                    }}
                  />
                  <span class="font-medium">{providerLabel(prov)}</span>
                  {#if providerFilter === prov}
                    <span class="material-symbols-outlined ml-auto text-[20px]">check</span>
                  {/if}
                </button>
              {/each}
            </div>
          </div>
        {/if}
      </div>

      <!-- Account status filter -->
      <select
        bind:value={accountFilter}
        onchange={handleAccountFilterChange}
        class="h-11 sm:h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
        aria-label="Filter accounts by status"
      >
        {#each ACCOUNT_FILTER_OPTIONS as option (option.value)}
          <option value={option.value}>{option.label}</option>
        {/each}
      </select>

      <!-- Codex quota sort -->
      {#if providerFilter === 'codex'}
        <select
          bind:value={quotaSortMode}
          class="h-11 sm:h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
          aria-label="Sort Codex quotas by remaining"
        >
          {#each QUOTA_SORT_OPTIONS as option (option.value)}
            <option value={option.value}>{option.label}</option>
          {/each}
        </select>
      {/if}

      <Menu label="Quota tracker actions" triggerIcon="tune" minWidth="17rem">
        <MenuItem
          label={$emailPrivacy ? 'Show full emails' : 'Mask emails'}
          icon={$emailPrivacy ? 'visibility' : 'visibility_off'}
          onSelect={() => emailPrivacy.toggle()}
        />
        <MenuItem
          label="Expiring first"
          icon="hourglass_top"
          checkbox
          pressed={expiringFirst}
          onSelect={() => (expiringFirst = !expiringFirst)}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Disable depleted accounts"
          icon="block"
          disabled={bulkToggling}
          onSelect={handleDisableDepleted}
        />
        <MenuItem
          label="Turn on turned-off accounts"
          note="quota unknown until refreshed"
          icon="check_circle"
          disabled={bulkToggling}
          onSelect={handleEnableAvailable}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Auto-refresh"
          icon="sync"
          checkbox
          pressed={autoRefresh}
          note={autoRefresh ? `${countdown}s` : ''}
          onSelect={() => (autoRefresh = !autoRefresh)}
        />
        <MenuItem
          label="Refresh all"
          icon="refresh"
          disabled={refreshingAll}
          onSelect={() => refreshAll(true)}
        />
      </Menu>
    </div>
  </div>

  <!-- Expiring-first notice -->
  {#if expiringFirst}
    <div
      class="rounded-xl border border-amber-500/20 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300"
    >
      Expiring-first currently reorders accounts inside the current page. Cross-page ordering still
      follows backend pagination.
    </div>
  {/if}
