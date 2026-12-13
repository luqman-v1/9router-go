<script lang="ts">
  import { api, type JailbreakDoc, type JailbreakModelConfig } from '../../api/client'
  import Button from '../../lib/ui/Button.svelte'
  import Card from '../../lib/ui/Card.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import Pagination from '../Pagination.svelte'

  interface Props {
    models: Record<string, JailbreakModelConfig>
    presets: JailbreakDoc[]
    onRefresh: () => void
    onBind: (tab?: 'single' | 'many') => void
    onEditBinding: (id: string, cfg: JailbreakModelConfig) => void
    onError: (message: string) => void
    onBusyChange?: (busy: boolean) => void
  }

  let { models, presets, onRefresh, onBind, onEditBinding, onError, onBusyChange }: Props = $props()

  function errorMessage(e: unknown): string {
    return e instanceof Error ? e.message : String(e)
  }

  // Batch selection for the model-binding list.
  let selectedBindingIds = $state<Set<string>>(new Set())
  let bindingBatchBusy = $state(false)
  let bindingBatchStatus = $state('')
  let bindingBatchPresetId = $state('')
  let bindingPage = $state(1)
  let bindingPageSize = $state(10)
  let bindingSearch = $state('')
  // Prefix filter: model ids arrive as `provider/model`, so the provider is
  // the leading segment. Picking one narrows the list to that provider without
  // the operator typing (or knowing) the exact prefix string.
  let bindingPrefix = $state('')

  // The distinct provider prefixes the armed bindings actually use, so the
  // filter offers only prefixes that would match something.
  let bindingPrefixOptions = $derived.by(() => {
    const seen = new Set<string>()
    for (const [id] of boundEntries) {
      const slash = id.indexOf('/')
      if (slash > 0) seen.add(id.slice(0, slash))
    }
    return [...seen].sort()
  })
  // Names whatever the two filters currently narrow to, so the empty state
  // says which one (or both) excluded everything rather than blaming the query.
  let filterDesc = $derived.by(() => {
    const parts: string[] = []
    if (bindingPrefix) parts.push(`prefix "${bindingPrefix}"`)
    if (bindingSearch.trim()) parts.push(`"${bindingSearch.trim()}"`)
    return parts.length ? ' ' + parts.join(' + ') : ''
  })
  // Pagination + batch selection over the model-binding list.
  let filteredBindings = $derived.by(() => {
    const q = bindingSearch.trim().toLowerCase()
    let rows = boundEntries
    if (bindingPrefix) {
      const head = bindingPrefix + '/'
      rows = rows.filter(([id]) => id === bindingPrefix || id.startsWith(head))
    }
    if (!q) return rows
    return rows.filter(
      ([id, cfg]) =>
        id.toLowerCase().includes(q) ||
        presetLabel(cfg.presetId).toLowerCase().includes(q),
    )
  })
  let bindingPageCount = $derived(Math.max(1, Math.ceil(filteredBindings.length / bindingPageSize)))
  let pagedBindings = $derived.by(() => {
    const start = (bindingPage - 1) * bindingPageSize
    return filteredBindings.slice(start, start + bindingPageSize)
  })
  $effect(() => {
    if (bindingPage > bindingPageCount) bindingPage = bindingPageCount
  })
  function toggleBindingSelect(id: string) {
    const next = new Set(selectedBindingIds)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    selectedBindingIds = next
  }
  function toggleSelectAllBindingsOnPage() {
    const ids = pagedBindings.map(([id]) => id)
    const allSelected = ids.length > 0 && ids.every((id) => selectedBindingIds.has(id))
    const next = new Set(selectedBindingIds)
    if (allSelected) ids.forEach((id) => next.delete(id))
    else ids.forEach((id) => next.add(id))
    selectedBindingIds = next
  }
  // Select all reaches every binding the filter matches, not just the page.
  function toggleSelectAllBindingsFiltered() {
    const ids = filteredBindings.map(([id]) => id)
    const allSelected = ids.length > 0 && ids.every((id) => selectedBindingIds.has(id))
    const next = new Set(selectedBindingIds)
    if (allSelected) ids.forEach((id) => next.delete(id))
    else ids.forEach((id) => next.add(id))
    selectedBindingIds = next
  }
  function clearBindingSelection() {
    selectedBindingIds = new Set()
  }
  // Batch menu for bindings: turn the picked ids on or off, rebind them to one
  // preset, or unbind them. Each step reports per-item failures so a partial
  // batch still tells the operator what happened.
  async function batchSetBindingsEnabled(enabled: boolean) {
    const ids = Array.from(selectedBindingIds)
    if (ids.length === 0) return
    bindingBatchBusy = true
    onBusyChange?.(true)
    bindingBatchStatus = ''
    let ok = 0
    const failures: string[] = []
    for (const id of ids) {
      const cfg = models[id]
      if (!cfg) continue
      try {
        await api.setJailbreakModel(id, cfg.presetId, enabled)
        ok++
      } catch {
        failures.push(id)
      }
    }
    bindingBatchStatus =
      failures.length === 0
        ? `${enabled ? 'Enabled' : 'Disabled'} ${ok} binding(s).`
        : `Updated ${ok}, failed ${failures.length}: ${failures.slice(0, 3).join(', ')}`
    selectedBindingIds = new Set()
    bindingBatchBusy = false
    onBusyChange?.(false)
    await onRefresh()
  }
  async function batchRebindPreset() {
    const ids = Array.from(selectedBindingIds)
    const preset = bindingBatchPresetId
    if (ids.length === 0 || !preset) {
      bindingBatchStatus = 'Pick ids and a preset first.'
      return
    }
    bindingBatchBusy = true
    onBusyChange?.(true)
    bindingBatchStatus = ''
    let ok = 0
    const failures: string[] = []
    for (const id of ids) {
      try {
        await api.setJailbreakModel(id, preset, true)
        ok++
      } catch {
        failures.push(id)
      }
    }
    bindingBatchStatus =
      failures.length === 0
        ? `Rebound ${ok} binding(s).`
        : `Rebound ${ok}, failed ${failures.length}: ${failures.slice(0, 3).join(', ')}`
    selectedBindingIds = new Set()
    bindingBatchBusy = false
    onBusyChange?.(false)
    await onRefresh()
  }
  async function batchUnbindModels() {
    const ids = Array.from(selectedBindingIds)
    if (ids.length === 0) return
    bindingBatchBusy = true
    onBusyChange?.(true)
    bindingBatchStatus = ''
    let ok = 0
    const failures: string[] = []
    for (const id of ids) {
      try {
        await api.deleteJailbreakModel(id)
        ok++
      } catch {
        failures.push(id)
      }
    }
    bindingBatchStatus =
      failures.length === 0
        ? `Unbound ${ok} model(s).`
        : `Unbound ${ok}, failed ${failures.length}: ${failures.slice(0, 3).join(', ')}`
    selectedBindingIds = new Set()
    bindingBatchBusy = false
    onBusyChange?.(false)
    await onRefresh()
  }

  async function toggleModel(id: string, cfg: JailbreakModelConfig) {
    try {
      await api.setJailbreakModel(id, cfg.presetId, !cfg.enabled)
      await onRefresh()
    } catch (e) {
      onError('Toggle failed: ' + errorMessage(e))
    }
  }

  async function unbindModel(id: string) {
    try {
      await api.deleteJailbreakModel(id)
      await onRefresh()
    } catch (e) {
      bindingBatchStatus = 'Unbind failed: ' + errorMessage(e)
    }
  }

  function presetLabel(id: string): string {
    if (id === 'off') return 'Off'
    const p = presets.find((x) => x.id === id)
    return p ? p.name || p.id || id : id
  }

  let boundEntries = $derived(Object.entries(models))
</script>

  <!-- Model bindings: the second workspace, same table treatment as presets. -->
  <Card padding="md" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-sm font-bold text-text-main">
        Model bindings <span class="text-text-subtle font-normal">({filteredBindings.length})</span>
      </h2>
      <Button variant="primary" size="sm" onclick={() => onBind('single')} icon="add">
        Add
      </Button>
    </div>
    <p class="text-xs text-text-subtle pt-2">
      Bind a model, provider, or combo id to a preset. The id is matched exactly as the client sends it.
      A keyword on a preset already covers every id it matches, so a binding is only needed to pick a
      different preset for one specific id.
    </p>
    {#if bindingBatchStatus}<p class="text-xs text-text-muted pt-2">{bindingBatchStatus}</p>{/if}
    {#if boundEntries.length === 0}
      <p class="text-xs text-text-subtle">No models armed.</p>
    {:else}
      <!-- The filter row lives outside the match/no-match branch: when a query
           matches nothing, the field has to stay on screen or the operator
           cannot clear what they typed. -->
      <div class="flex flex-wrap items-center gap-2 pt-4">
        <select
          bind:value={bindingPrefix}
          aria-label="Filter by provider prefix"
          title="Narrow the list to one provider's model ids"
          class="px-2 py-1.5 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-xs outline-none"
        >
          <option value="">All providers</option>
          {#each bindingPrefixOptions as prefix (prefix)}
            <option value={prefix}>{prefix} ({boundEntries.filter(([id]) => id === prefix || id.startsWith(prefix + '/')).length})</option>
          {/each}
        </select>
        <input
          type="text"
          bind:value={bindingSearch}
          placeholder="Filter bindings…"
          aria-label="Filter bindings"
          class="min-w-[240px] flex-1 px-3 py-1.5 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-xs placeholder:text-text-subtle"
        />
        <select
          bind:value={bindingPageSize}
          aria-label="Rows per page"
          class="px-2 py-1.5 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-xs outline-none"
        >
          <option value={10}>10 / page</option>
          <option value={20}>20 / page</option>
          <option value={50}>50 / page</option>
          <option value={100}>100 / page</option>
        </select>
      </div>
      {#if filteredBindings.length === 0}
        <p class="text-xs text-text-subtle pt-3 border-t border-border-subtle">
          No binding matches{filterDesc}
        </p>
      {:else}
      <!-- Two rows: the select-all checkboxes and the selected count stay on the
           first line, and every action that applies to the selection moves to
           its own line below. One line held both, so the actions pushed the
           count sideways and wrapped unpredictably as the selection grew. -->
      <div class="flex flex-wrap items-center gap-2 pt-3 border-t border-border-subtle">
        <label class="flex items-center gap-2 text-xs text-text-subtle cursor-pointer select-none" title="Select the bindings on this page only">
          <input
            type="checkbox"
            checked={pagedBindings.length > 0 && pagedBindings.every(([id]) => selectedBindingIds.has(id))}
            onchange={toggleSelectAllBindingsOnPage}
            class="w-4 h-4 accent-brand-500"
          />
          Select page
        </label>
        <label class="flex items-center gap-2 text-xs text-text-subtle cursor-pointer select-none" title="Select every binding the current filter matches, across all pages">
          <input
            type="checkbox"
            checked={filteredBindings.length > 0 && filteredBindings.every(([id]) => selectedBindingIds.has(id))}
            onchange={toggleSelectAllBindingsFiltered}
            class="w-4 h-4 accent-brand-500"
          />
          Select all ({filteredBindings.length})
        </label>
        {#if selectedBindingIds.size > 0}
          <span class="inline-flex items-center rounded-[6px] bg-brand-500/10 border border-brand-500/30 px-1.5 py-0.5 text-[11px] font-semibold text-brand-500">{selectedBindingIds.size} selected</span>
        {/if}
      </div>
      {#if selectedBindingIds.size > 0}
        <div class="flex flex-wrap items-center gap-2 pt-2">
          <select
            bind:value={bindingBatchPresetId}
            aria-label="Preset for the selected bindings"
            class="px-2 py-1 rounded-[8px] bg-surface-2 border border-border-subtle text-text-main text-xs outline-none"
          >
            <option value="">Choose preset…</option>
            {#each presets as preset (preset.id ?? preset.name)}
              <option value={preset.id ?? ''}>{preset.name || preset.id}</option>
            {/each}
          </select>
          <button
            type="button"
            onclick={batchRebindPreset}
            disabled={bindingBatchBusy || !bindingBatchPresetId}
            class="px-2.5 py-1 rounded-[8px] bg-brand-500 text-white text-xs font-medium disabled:opacity-50 hover:bg-primary-hover"
          >
            Rebind
          </button>
          <button
            type="button"
            onclick={() => batchSetBindingsEnabled(true)}
            disabled={bindingBatchBusy}
            class="px-2.5 py-1 rounded-[8px] border border-border-subtle text-text-main text-xs hover:bg-surface-2"
          >
            Turn on
          </button>
          <button
            type="button"
            onclick={() => batchSetBindingsEnabled(false)}
            disabled={bindingBatchBusy}
            class="px-2.5 py-1 rounded-[8px] border border-border-subtle text-text-main text-xs hover:bg-surface-2"
          >
            Turn off
          </button>
          <Button variant="danger" size="sm" onclick={batchUnbindModels} disabled={bindingBatchBusy}>
            {bindingBatchBusy ? 'Working…' : 'Unbind'}
          </Button>
          <button type="button" onclick={clearBindingSelection} class="text-xs text-text-subtle hover:underline">
            Clear
          </button>
          </div>
      {/if}

      <div class="-mx-5 mt-4 border-t border-border-subtle">
        <ul class="divide-y divide-border-subtle">
        {#each pagedBindings as [id, cfg] (id)}
          {@const slash = id.indexOf('/')}
          {@const provider = slash > 0 ? id.slice(0, slash) : ''}
          {@const model = slash > 0 ? id.slice(slash + 1) : id}
          <li class="flex items-center gap-3 px-5 py-2.5">
            <input
              type="checkbox"
              checked={selectedBindingIds.has(id)}
              onchange={() => toggleBindingSelect(id)}
              aria-label={`Select ${id}`}
              class="w-4 h-4 accent-brand-500 shrink-0"
            />
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2 min-w-0">
                {#if provider}
                  <span
                    class="shrink-0 rounded-[6px] border border-border-subtle bg-surface-3 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-text-muted"
                    title={`Provider prefix: ${provider}`}>{provider}</span
                  >
                {/if}
                <span class="text-sm text-text-main font-code truncate">{model}</span>
              </div>
              <div class="text-[11px] text-text-subtle truncate">
                {presetLabel(cfg.presetId)}{cfg.enabled ? '' : ' · injection off'}
              </div>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <button
                type="button"
                onclick={() => onEditBinding(id, cfg)}
                aria-label={`Edit ${id}`}
                title="Edit"
                class="text-text-subtle hover:text-brand-500 leading-none"
              >
                <span class="material-symbols-outlined text-[16px]">edit</span>
              </button>
              <!-- Toggle: the binding stays listed either way, only injection
                   is switched on or off. -->
              <Toggle
                checked={cfg.enabled}
                label={`${cfg.enabled ? 'Disable' : 'Enable'} ${id}`}
                title={cfg.enabled ? 'On — click to disable' : 'Off — click to enable'}
                onChange={() => toggleModel(id, cfg)}
              />
              <button
                type="button"
                onclick={() => unbindModel(id)}
                aria-label={`Unbind ${id}`}
                title="Unbind"
                class="text-text-subtle hover:text-error leading-none"
              >
                <span class="material-symbols-outlined text-[16px]">delete</span>
              </button>
            </div>
          </li>
        {/each}
      </ul>
      </div>

      <Pagination
        page={bindingPage}
        pageCount={bindingPageCount}
        total={filteredBindings.length}
        noun="binding"
        onPage={(p) => (bindingPage = p)}
      />
    {/if}
      {/if}
  </Card>
