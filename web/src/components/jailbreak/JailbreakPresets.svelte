<script lang="ts">
  import { api, type JailbreakDoc } from '../../api/client'
  import Button from '../../lib/ui/Button.svelte'
  import Card from '../../lib/ui/Card.svelte'
  import Pagination from '../Pagination.svelte'

  interface Props {
    presets: JailbreakDoc[]
    presetUsage: Record<string, number>
    onCreate: () => void
    onEdit: (preset: JailbreakDoc) => void
    onRefresh: () => void
    onError: (message: string) => void
    onTestMatch?: () => void
  }

  let {
    presets,
    presetUsage,
    onCreate,
    onEdit,
    onRefresh,
    onError,
    onTestMatch,
  }: Props = $props()

  let confirmDeleteId = $state<string | null>(null)

  function errorMessage(e: unknown): string {
    return e instanceof Error ? e.message : String(e)
  }

  // #1 Drag-reorder: the id being dragged, and the id it hovers over.
  // Pagination + batch selection for the preset list.
  let presetPage = $state(1)
  let presetPageSize = $state(10)
  let presetSearch = $state('')
  let selectedPresetIds = $state<Set<string>>(new Set())
  let batchBusy = $state(false)
  let batchStatus = $state('')

  // Pagination + batch selection over the preset list.
  let filteredPresets = $derived.by(() => {
    const q = presetSearch.trim().toLowerCase()
    if (!q) return sortedPresets
    return sortedPresets.filter(
      (p) =>
        (p.name || '').toLowerCase().includes(q) ||
        (p.id || '').toLowerCase().includes(q) ||
        (p.kind || '').toLowerCase().includes(q),
    )
  })
  let presetPageCount = $derived(Math.max(1, Math.ceil(filteredPresets.length / presetPageSize)))
  let pagedPresets = $derived.by(() => {
    const start = (presetPage - 1) * presetPageSize
    return filteredPresets.slice(start, start + presetPageSize)
  })
  // Keep the page in range when the list shrinks (a batch delete, or a filter
  // that matches fewer rows than the current page holds).
  $effect(() => {
    if (presetPage > presetPageCount) presetPage = presetPageCount
  })
  function togglePresetSelect(id: string) {
    const next = new Set(selectedPresetIds)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    selectedPresetIds = next
  }
  function toggleSelectAllOnPage() {
    const ids = pagedPresets.map((p) => p.id ?? p.name ?? '').filter(Boolean)
    const allSelected = ids.every((id) => selectedPresetIds.has(id))
    const next = new Set(selectedPresetIds)
    if (allSelected) ids.forEach((id) => next.delete(id))
    else ids.forEach((id) => next.add(id))
    selectedPresetIds = next
  }
  // Select all reaches every preset the current filter matches, not just the
  // visible page — the two controls sit side by side so the difference is
  // obvious: "in page" is scoped, "all" is the whole filtered set.
  function toggleSelectAllFiltered() {
    const ids = filteredPresets.map((p) => p.id ?? p.name ?? '').filter(Boolean)
    const allSelected = ids.length > 0 && ids.every((id) => selectedPresetIds.has(id))
    const next = new Set(selectedPresetIds)
    if (allSelected) ids.forEach((id) => next.delete(id))
    else ids.forEach((id) => next.add(id))
    selectedPresetIds = next
  }
  function clearPresetSelection() {
    selectedPresetIds = new Set()
  }
  // Batch menu: delete, or arm every model each selected preset's keywords
  // already cover. Both report per-item failures rather than stopping at the
  // first one, so a partial batch still tells the operator what happened.
  async function batchDeletePresets() {
    const ids = Array.from(selectedPresetIds)
    if (ids.length === 0) return
    batchBusy = true
    batchStatus = ''
    let ok = 0
    const failures: string[] = []
    for (const id of ids) {
      try {
        await api.deleteJailbreakPreset(id)
        ok++
      } catch (e) {
        failures.push(id)
      }
    }
    batchStatus =
      failures.length === 0
        ? `Deleted ${ok} preset(s).`
        : `Deleted ${ok}, failed ${failures.length}: ${failures.slice(0, 3).join(', ')}`
    selectedPresetIds = new Set()
    batchBusy = false
    await onRefresh()
  }
  async function batchExportPresets() {
    const ids = Array.from(selectedPresetIds)
    if (ids.length === 0) return
    const chosen = presets.filter((p) => ids.includes(p.id ?? p.name ?? ''))
    const blob = new Blob([JSON.stringify(chosen, null, 2)], { type: 'application/json' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `jailbreak-presets-${chosen.length}.json`
    a.click()
    URL.revokeObjectURL(url)
    batchStatus = `Exported ${chosen.length} preset(s).`
  }

  // Sorting for the preset list. The default is name A→Z; the other modes are
  // what an operator reaches for in a long library — newest first to find what
  // was just added, recently updated to find what was just edited, most-used to
  // see what actually earns its keep, and kind to group the instruction files.
  let presetSort = $state<'name-asc' | 'name-desc' | 'newest' | 'updated' | 'usage' | 'kind'>('name-asc')
  let sortedPresets = $derived.by(() => {
    const list = [...presets]
    const byName = (a: JailbreakDoc, b: JailbreakDoc) =>
      (a.name || a.id || '').localeCompare(b.name || b.id || '')
    if (presetSort === 'name-desc') return list.sort((a, b) => byName(b, a))
    if (presetSort === 'newest') {
      return list.sort((a, b) => Date.parse(b.createdAt || '0') - Date.parse(a.createdAt || '0') || byName(a, b))
    }
    if (presetSort === 'updated') {
      return list.sort((a, b) => Date.parse(b.updatedAt || '0') - Date.parse(a.updatedAt || '0') || byName(a, b))
    }
    if (presetSort === 'usage') {
      return list.sort((a, b) => (presetUsage[b.id ?? ''] ?? 0) - (presetUsage[a.id ?? ''] ?? 0) || byName(a, b))
    }
    if (presetSort === 'kind') {
      return list.sort((a, b) => (a.kind || 'zzz').localeCompare(b.kind || 'zzz') || byName(a, b))
    }
    return list.sort(byName)
  })
  // #4 Duplicate a preset with its rules.
  async function duplicatePreset(id: string) {
    try {
      await api.duplicateJailbreakPreset(id)
      await onRefresh()
    } catch (e) {
      onError('Duplicate failed: ' + errorMessage(e))
    }
  }

  function presetEnabled(preset: JailbreakDoc): boolean {
    return preset.enabled ?? !preset.syncOrigin
  }

  async function removePreset(id: string) {
    if (confirmDeleteId !== id) {
      confirmDeleteId = id
      return
    }
    confirmDeleteId = null
    try {
      await api.deleteJailbreakPreset(id)
      await onRefresh()
    } catch (e) {
      onError('Delete failed: ' + errorMessage(e))
    }
  }
</script>

  <!-- Presets: the primary workspace. It gets the heaviest card on the page —
       full padding, no muted background, and the list itself is flush to the
       card edges so a 53-row table reads as one surface rather than rows
       floating inside a box. -->
  <Card padding="md" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-sm font-bold text-text-main">
        Presets <span class="text-text-subtle font-normal">({filteredPresets.length})</span>
      </h2>
      <div class="flex flex-wrap items-center gap-2">
        <Button variant="outline" size="sm" onclick={() => onTestMatch?.()} icon="troubleshoot">
          Test match
        </Button>
        <Button variant="primary" size="sm" onclick={onCreate} icon="note_add">
          New preset
        </Button>
      </div>
    </div>
    {#if batchStatus}<p class="text-xs text-text-muted pt-2">{batchStatus}</p>{/if}
    {#if presets.length === 0}
      <p class="text-xs text-text-subtle">No presets yet.</p>
    {:else}
      <!-- The filter row lives outside the match/no-match branch: when a query
           matches nothing, the field has to stay on screen or the operator
           cannot clear what they typed. -->
      <div class="flex flex-wrap items-center gap-2 pt-4">
        <input
          type="text"
          bind:value={presetSearch}
          placeholder="Filter presets…"
          aria-label="Filter presets"
          class="min-w-[240px] flex-1 px-3 py-1.5 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-xs placeholder:text-text-subtle"
        />
        <select
          bind:value={presetSort}
          aria-label="Sort presets"
          class="px-2 py-1.5 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-xs outline-none"
        >
          <option value="name-asc">Name A→Z</option>
          <option value="name-desc">Name Z→A</option>
          <option value="newest">Newest first</option>
          <option value="updated">Recently updated</option>
          <option value="usage">Most used</option>
          <option value="kind">By kind</option>
        </select>
        <select
          bind:value={presetPageSize}
          aria-label="Rows per page"
          class="px-2 py-1.5 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-xs outline-none"
        >
          <option value={10}>10 / page</option>
          <option value={20}>20 / page</option>
          <option value={50}>50 / page</option>
          <option value={100}>100 / page</option>
        </select>
      </div>
      {#if filteredPresets.length === 0}
        <p class="text-xs text-text-subtle pt-3 border-t border-border-subtle">
          No preset matches "{presetSearch}".
        </p>
      {:else}
      <!-- Two rows: the select-all checkboxes and the selected count stay on the
           first line, and every action that applies to the selection moves to
           its own line below. One line held both, so the actions pushed the
           count sideways and wrapped unpredictably as the selection grew. -->
      <div class="flex flex-wrap items-center gap-2 pt-3 border-t border-border-subtle">
        <label class="flex items-center gap-2 text-xs text-text-subtle cursor-pointer select-none" title="Select the presets on this page only">
          <input
            type="checkbox"
            checked={pagedPresets.length > 0 && pagedPresets.every((p) => selectedPresetIds.has(p.id ?? p.name ?? ''))}
            onchange={toggleSelectAllOnPage}
            class="w-4 h-4 accent-brand-500"
          />
          Select page
        </label>
        <label class="flex items-center gap-2 text-xs text-text-subtle cursor-pointer select-none" title="Select every preset the current filter matches, across all pages">
          <input
            type="checkbox"
            checked={filteredPresets.length > 0 && filteredPresets.every((p) => selectedPresetIds.has(p.id ?? p.name ?? ''))}
            onchange={toggleSelectAllFiltered}
            class="w-4 h-4 accent-brand-500"
          />
          Select all ({filteredPresets.length})
        </label>
        {#if selectedPresetIds.size > 0}
          <span class="inline-flex items-center rounded-[6px] bg-brand-500/10 border border-brand-500/30 px-1.5 py-0.5 text-[11px] font-semibold text-brand-500">{selectedPresetIds.size} selected</span>
        {/if}
      </div>
      {#if selectedPresetIds.size > 0}
        <div class="flex flex-wrap items-center gap-2 pt-2">
          <Button variant="outline" size="sm" onclick={batchExportPresets}>
            Export JSON
          </Button>
          <Button variant="danger" size="sm" onclick={batchDeletePresets} disabled={batchBusy}>
            {batchBusy ? 'Deleting…' : 'Delete'}
          </Button>
          <button type="button" onclick={clearPresetSelection} class="text-xs text-text-subtle hover:underline">
            Clear
          </button>
        </div>
      {/if}
      <!-- The list is flush to the card edges: the toolbar keeps the card's
           padding, the rows themselves span full width, and the pagination
           footer returns to the padded inset. That is what makes a 53-row
           table read as one surface. -->
      <div class="-mx-5 mt-4 border-t border-border-subtle">
      <ul class="divide-y divide-border-subtle">
        {#each pagedPresets as preset (preset.id ?? preset.name)}
          {@const presetKey = preset.id ?? preset.name ?? ''}
          <li class="flex items-center gap-3 px-5 py-2.5">
            <input
              type="checkbox"
              checked={selectedPresetIds.has(presetKey)}
              onchange={() => togglePresetSelect(presetKey)}
              aria-label={`Select ${preset.name || presetKey}`}
              class="w-4 h-4 accent-brand-500 shrink-0"
            />
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2 min-w-0">
                <span class="text-sm text-text-main truncate">{preset.name || preset.id || 'Untitled'}</span>
                {#if preset.kind}
                  <span
                    class="px-1.5 py-0.5 rounded-[6px] bg-surface-3 border border-border-subtle text-[10px] font-semibold uppercase text-text-main shrink-0"
                    >{preset.kind}</span
                  >
                {/if}
              </div>
              <div class="text-[11px] text-text-subtle truncate">
                {preset.id}{preset.geminiSafety ? ' · safety' : ''}{presetEnabled(preset) ? '' : ' · off'}{preset.source ? ' · ' + preset.source : ''}{preset.keywords?.length
                  ? ' · ' + preset.keywords.length + ' keyword' + (preset.keywords.length > 1 ? 's' : '')
                  : ''}{preset.excludes?.length ? ' · ' + preset.excludes.length + ' excluded' : ''}
                {#if presetUsage[preset.id ?? ''] !== undefined}
                  · <span class="text-text-muted">{presetUsage[preset.id ?? '']} hit{presetUsage[preset.id ?? ''] === 1 ? '' : 's'}</span>
                {/if}
              </div>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <button
                type="button"
                onclick={() => onEdit(preset)}
                aria-label={`Edit ${preset.name || presetKey}`}
                title="Edit"
                class="text-text-subtle hover:text-brand-500 leading-none"
              >
                <span class="material-symbols-outlined text-[16px]">edit</span>
              </button>
              <button
                type="button"
                onclick={() => duplicatePreset(preset.id ?? '')}
                aria-label={`Duplicate ${preset.name || presetKey}`}
                title="Duplicate"
                class="text-text-subtle hover:text-brand-500 leading-none"
              >
                <span class="material-symbols-outlined text-[16px]">content_copy</span>
              </button>
              {#if confirmDeleteId === presetKey}
                <button type="button" onclick={() => removePreset(presetKey)} class="text-xs text-error font-medium hover:underline">Confirm</button>
                <button type="button" onclick={() => (confirmDeleteId = null)} class="text-xs text-text-subtle hover:underline">Cancel</button>
              {:else}
                <button
                  type="button"
                  onclick={() => removePreset(presetKey)}
                  aria-label={`Delete ${preset.name || presetKey}`}
                  title="Delete"
                  class="text-text-subtle hover:text-error leading-none"
                >
                  <span class="material-symbols-outlined text-[16px]">delete</span>
                </button>
              {/if}
            </div>
          </li>
        {/each}
      </ul>
      </div>

      <Pagination
        page={presetPage}
        pageCount={presetPageCount}
        total={filteredPresets.length}
        noun="preset"
        onPage={(p) => (presetPage = p)}
      />
    {/if}
    {/if}
  </Card>

