<script module lang="ts">
  import type { ResolvedPickerExtras } from './pickerExtras'
  let cachedPickerExtras: ResolvedPickerExtras | null = null
  // Ref-count for the body scroll lock below (see the effect on isOpen).
  let openPickers = 0
  let previousBodyOverflow = ''
</script>

<script lang="ts">
  import { Info, Search, X } from 'lucide-svelte'
  import { api, type Combo, type ProviderConnection, type ProviderNode } from '../../api/client'
  import ModelPill from './ModelPill.svelte'
  import ProviderArtwork from '../providers/ProviderArtwork.svelte'
  import {
    LIVE_CATALOG_PROVIDERS,
    fetchLiveProviderModels,
    pinModelValueToConnection,
    resolveFilteredCombos,
    resolveFilteredGroups,
    resolveModelPickerGroups,
  } from './pickerData'
  import { EMPTY_PICKER_EXTRAS, loadPickerExtras } from './pickerExtras'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import { parseSearchQuery } from '../../lib/modelSearchFilter'
  import { pushEscapeHandler } from '../../lib/ui/escapeStack'

  interface Props {
    isOpen: boolean
    target: 'combo' | 'vision' | 'audio' | 'judge' | 'router' | 'key'
    connections?: ProviderConnection[]
    combos?: Combo[]
    providerNodes?: ProviderNode[]
    modelAliases?: Record<string, string>
    customModels?: Array<{ providerAlias?: string; id: string; name?: string; type?: string }>
    disabledModels?: Record<string, string[]>
    /** Overrides the batched fetch; the provider page passes its own cache. */
    deprecations?: Record<string, unknown>
    currentComboName?: string
    addedModelValues?: string[]
    onSelect: (modelValue: string) => void
    onDeselect?: (modelValue: string) => void
    onClose: () => void
  }

  let {
    isOpen,
    target,
    connections = [],
    combos = [],
    providerNodes = [],
    modelAliases,
    customModels,
    disabledModels,
    deprecations,
    currentComboName,
    addedModelValues = [],
    onSelect,
    onDeselect,
    onClose,
  }: Props = $props()

  /**
   * Live catalogues for the CLI-tool providers, keyed by provider id. These
   * change upstream faster than the static bundle, so the picker reads them
   * from the gateway (which resolves the capability block server-side).
   */
  let liveModels = $state<Record<string, unknown[]>>({})

  // One request per active connection of each live-catalog provider, in one
  // batch, flattened and deduped by model id (upstream useLiveProviderModels).
  // A failed fetch leaves that provider on the static bundle instead of
  // emptying it.
  $effect(() => {
    if (!isOpen) return
    void fetchLiveProviderModels(connections, LIVE_CATALOG_PROVIDERS, (id) =>
      api.getConnectionModels(id)
    ).then((next) => {
      liveModels = next
    })
  })
  let searchQuery = $state('')
  let parsedQuery = $derived(parseSearchQuery(searchQuery))
  let pinnedConnectionByGroup = $state<Record<string, string>>({})
  let fetchedExtras = $state<ResolvedPickerExtras>(cachedPickerExtras ?? EMPTY_PICKER_EXTRAS)

  $effect(() => {
    if (isOpen) {
      searchQuery = ''
      pinnedConnectionByGroup = {}
      // Upstream parity (ComboFormModal fetchModalData): aliases drive
      // passthrough + custom-node rows; customs/disabled complete the merge.
      // One batch, one write: three chained fetches each published their own
      // $state and rebuilt the whole pill list on every settle (#61).
      void loadPickerExtras(api).then((extras) => {
        cachedPickerExtras = extras
        fetchedExtras = extras
      })
    }
  })

  // The picker opens over Create/Edit Combo. Registering on the shared stack
  // makes Escape close the picker alone; without it the dialog underneath
  // took the key and closed, leaving the picker floating over nothing.
  $effect(() => {
    if (!isOpen) return
    return pushEscapeHandler(() => onClose())
  })
  // Same scroll lock as the shared Modal: the page behind the picker must not
  // scroll while it is up. Ref-counted like Modal's own lock so closing the
  // picker does not restore scrolling while the dialog underneath is open.
  $effect(() => {
    if (!isOpen) return
    if (openPickers++ === 0) {
      previousBodyOverflow = document.body.style.overflow
      document.body.style.overflow = 'hidden'
    }
    return () => {
      if (--openPickers === 0) document.body.style.overflow = previousBodyOverflow
    }
  })

  let groups = $derived(
    resolveModelPickerGroups(connections, providerNodes, {
      modelAliases: modelAliases ?? fetchedExtras.modelAliases,
      customModels: customModels ?? fetchedExtras.customModels,
      disabledModels: disabledModels ?? fetchedExtras.disabledModels,
      deprecations: deprecations ?? fetchedExtras.deprecations,
      liveModels,
    })
  )
  let filteredCombos = $derived(
    resolveFilteredCombos(combos, currentComboName, searchQuery, target)
  )
  let filteredGroups = $derived(resolveFilteredGroups(groups, searchQuery, target))

  function handleToggle(val: string) {
    if (addedModelValues.includes(val)) {
      if (onDeselect) {
        onDeselect(val)
      } else {
        onSelect(val)
      }
    } else {
      onSelect(val)
    }
  }

  function clearSearch() {
    searchQuery = ''
  }
</script>

{#if isOpen}
  <!-- z-[110] sits above the shared Modal (z-[100]) the combo editor and the
       confirm dialogs render in: at z-[70] the picker opened behind Edit
       Combo, its overlay swallowed under the editor's backdrop. -->
  <div class="fixed inset-0 z-[110] flex items-center justify-center p-4">
    <!-- Overlay -->
    <div class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in" onclick={onClose} aria-hidden="true"></div>

    <div
      class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] fade-in overflow-hidden flex flex-col max-h-[85vh] z-10 p-4!"
      role="dialog"
      aria-modal="true"
    >
      <!-- Header (traffic lights + title) -->
      <div class="flex items-center justify-between p-2 border-b border-border-subtle -m-4 mb-4">
        <div class="flex items-center">
          <div class="hidden md:flex items-center gap-2 mr-4 ml-2">
            <button
              type="button"
              onclick={onClose}
              aria-label="Close"
              title="Close"
              class="w-4 h-4 rounded-full bg-[#FF5F56] hover:brightness-90 transition-all cursor-pointer flex items-center justify-center"
            >
              <span class="text-[9px] font-bold text-white leading-none">✕</span>
            </button>
            <div class="w-4 h-4 rounded-full bg-[#3a3a3a]/20 dark:bg-white/15 cursor-not-allowed"></div>
            <div class="w-4 h-4 rounded-full bg-[#3a3a3a]/20 dark:bg-white/15 cursor-not-allowed"></div>
          </div>
          <h2 class="text-lg font-semibold text-text-main">
            {target === 'vision'
              ? 'Add Vision Model'
              : target === 'audio'
                ? 'Add Audio Model'
                : target === 'judge'
                  ? 'Select Judge Model'
                  : target === 'router'
                    ? 'Select System One Router'
                    : target === 'key'
                      ? 'Models this key may call'
                      : 'Add Model to Combo'}
          </h2>
        </div>
        <button
          type="button"
          onclick={onClose}
          aria-label="Close"
          class="md:hidden p-1.5 rounded-[10px] text-text-muted hover:bg-surface-2 hover:text-text-main transition-colors"
        >
          <X class="w-4 h-4" />
        </button>
      </div>

      <!-- Info bar -->
      <div class="flex items-center gap-2 mb-3 px-2.5 py-2 bg-brand-500/10 border border-brand-500/20 rounded-lg text-xs text-text-muted">
        <Info class="w-3.5 h-3.5 text-brand-500 shrink-0" />
        <span>
          {target === 'key'
            ? 'Click to add or remove a model. The change is applied when the policy is saved.'
            : 'Click to add, click again to remove. Changes are saved automatically.'}
        </span>
      </div>

      <!-- Search -->
      <div class="mb-3">
        <div class="relative">
          <Search class="w-3.5 h-3.5 absolute left-2.5 top-1/2 -translate-y-1/2 text-text-muted pointer-events-none" />
          <input
            type="text"
            placeholder="Search models (e.g. claude -haiku, !embed, /regex/)..."
            bind:value={searchQuery}
            class="w-full bg-surface border border-border rounded pl-8 pr-24 py-1.5 text-xs text-text-main placeholder:text-text-muted focus:outline-none focus:ring-1 focus:ring-brand-500/50"
          />
          <div class="absolute right-2 top-1/2 -translate-y-1/2 flex items-center gap-1">
            {#if parsedQuery.isRegex}
              <span class="text-[10px] px-1 py-0.2 rounded bg-brand-500/10 text-brand-500 font-mono font-medium">regex</span>
            {:else if parsedQuery.negativeTerms.length > 0}
              <span class="text-[10px] px-1 py-0.2 rounded bg-amber-500/10 text-amber-500 font-mono font-medium">!exclude</span>
            {/if}
            {#if searchQuery}
              <button
                type="button"
                onclick={clearSearch}
                aria-label="Clear search"
                class="p-1 rounded text-text-muted hover:text-text-main hover:bg-surface-2 transition-colors"
              >
                <X class="w-3.5 h-3.5" />
              </button>
            {/if}
          </div>
        </div>
      </div>

      <!-- Categories & Models List -->
      <div class="max-h-[400px] overflow-y-auto space-y-3 custom-scrollbar">
        <!-- Combos section - always first -->
        {#if filteredCombos.length > 0}
          <div>
            <div class="flex items-center gap-1.5 mb-1.5 sticky top-0 bg-surface py-0.5 z-10">
              <span class="text-xs font-medium text-brand-500">Combos</span>
              <span class="text-[10px] text-text-muted">({filteredCombos.length})</span>
            </div>
            <div class="flex flex-wrap gap-1.5">
              {#each filteredCombos as combo (combo.id)}
                <ModelPill
                  label={combo.name}
                  value={combo.name}
                  isAdded={addedModelValues.includes(combo.name)}
                  onToggle={handleToggle}
                />
              {/each}
            </div>
          </div>
        {/if}

        <!-- Provider sections -->
        {#each filteredGroups as group (group.id)}
          {@const selectedConn = pinnedConnectionByGroup[group.id] ?? ''}
          <div>
            <div class="flex items-center justify-between gap-2 mb-1.5 sticky top-0 bg-surface py-0.5 z-10">
              <div class="flex items-center gap-1.5 min-w-0">
                <ProviderArtwork
                  id={group.id}
                  alt={group.name}
                  class="w-3.5 h-3.5 object-contain rounded-sm text-[9px] leading-none font-semibold"
                />
                <span class="text-xs font-medium text-brand-500">
                  {formatEmailLabel(group.name, $emailPrivacy)}
                </span>
                <span class="text-[10px] text-text-muted">
                  ({group.models.length})
                </span>
              </div>
              {#if target === 'combo' && group.connections && group.connections.length > 0}
                <select
                  aria-label={`Pin account for ${group.name}`}
                  value={selectedConn}
                  onchange={(e) => {
                    pinnedConnectionByGroup = {
                      ...pinnedConnectionByGroup,
                      [group.id]: e.currentTarget.value,
                    }
                  }}
                  class="text-[11px] bg-surface-2 border border-border rounded px-1.5 py-0.5 text-text-main max-w-[150px] truncate focus:outline-none focus:ring-1 focus:ring-brand-500/50"
                >
                  <option value="">Any account</option>
                  {#each group.connections as conn (conn.id)}
                    <option value={conn.id}>{formatEmailLabel(conn.label, $emailPrivacy)}</option>
                  {/each}
                </select>
              {/if}
            </div>
            <div class="flex flex-wrap gap-1.5">
              {#each group.models as model (model.value)}
                {@const effectiveValue = selectedConn
                  ? pinModelValueToConnection(model.value, selectedConn)
                  : model.value}
                <ModelPill
                  label={model.name}
                  value={effectiveValue}
                  isAdded={addedModelValues.includes(effectiveValue)}
                  vision={model.caps.vision}
                  reasoning={model.caps.reasoning}
                  deprecated={model.deprecated}
                  onToggle={handleToggle}
                />
              {/each}
            </div>
          </div>
        {/each}

        {#if filteredCombos.length === 0 && filteredGroups.length === 0}
          <div class="text-center py-4 text-text-muted">
            <Search class="w-6 h-6 mx-auto mb-1 opacity-50" />
            <p class="text-xs">No models found</p>
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}
