<script lang="ts">
  import { api, type JailbreakDoc, type JailbreakModelConfig } from '../../api/client'
  import { matchesAnyJailbreakKeyword } from '../../lib/jailbreakKeywords'
  import { buildFuzzyIndex, filterFuzzyIndexed, type FuzzyIndexEntry } from '../../lib/fuzzyMatch'
  import Button from '../../lib/ui/Button.svelte'
  import Modal from '../../lib/ui/Modal.svelte'

  interface BindRequest {
    kind: 'single' | 'many' | 'edit'
    id?: string
    cfg?: JailbreakModelConfig
    n: number
  }

  interface Props {
    request: BindRequest
    presets: JailbreakDoc[]
    bindModelId?: string
    loadModelCatalog: () => Promise<string[]>
    onSaved: () => Promise<void>
    busy?: boolean
  }

  let {
    request,
    presets,
    bindModelId = $bindable(''),
    loadModelCatalog,
    onSaved,
    busy = false,
  }: Props = $props()

  function errorMessage(e: unknown): string {
    return e instanceof Error ? e.message : String(e)
  }

  let lastRequest = 0
  $effect(() => {
    const req = request
    if (req.n === lastRequest) return
    lastRequest = req.n
    if (req.kind === 'edit' && req.id && req.cfg) openBindingEdit(req.id, req.cfg)
    else openBindModal(req.kind === 'many' ? 'many' : 'single')
  })

  let bindPresetId = $state('')
  let bindError = $state('')
  // Add binding: one modal with two tabs — a single id typed by hand, or
  // many ids picked from the live catalog. The card no longer carries either
  // form inline, so the list below keeps its full height.
  let bindModalOpen = $state(false)
  let bindModalTab = $state<'single' | 'many'>('single')
  // #6 Bulk arm: pick several ids from the live catalog, bind them at once.
  let bulkArmSearch = $state('')
  let bulkArmModels = $state<string[]>([])
  // The catalog's comparison index, built once when the list loads. A
  // keystroke filters through this instead of re-lowercasing and re-stripping
  // every id on each pass (see buildFuzzyIndex), which is what keeps typing
  // responsive over a catalog of ~2,000 ids on the 1-vCPU box the gateway runs
  // on.
  let bulkArmIndex = $state<FuzzyIndexEntry[]>([])
  let bulkArmModelsLoading = $state(false)
  let bulkArmPicked = $state<Set<string>>(new Set())
  let bulkArmPresetId = $state('')
  let bulkArmPresetSearch = $state('')
  let bulkArmPresetDropdownOpen = $state(false)
  let bulkArmSaving = $state(false)
  let bulkArmStatus = $state('')
  // Opens the add-binding modal on the requested tab. The guard matters: this
  // was once wired straight to onclick, which hands the MouseEvent in as the
  // tab, leaving both tabs unselected and the panel defaulting to Bulk.
  function openBindModal(tab: 'single' | 'many' = 'single') {
    bindModalTab = tab === 'many' ? 'many' : 'single'
    bindModalOpen = true
    bindError = ''
    bindingEditId = ''
    // Reopening shows the current selection, not a stale search string.
    bindPresetSearch = ''
    bindPresetDropdownOpen = false
  }
  // #6 Bulk arm: load the live model catalog once, then bind the picked ids.
  // It no longer opens a modal of its own — the 'many' tab of the shared
  // add-binding modal renders it, and switching to that tab is what triggers
  // the load: the operator can reach Bulk from Single without reopening the
  // modal, so opening it is not a reliable trigger.
  async function openBulkArm() {
    bulkArmStatus = ''
    bulkArmPicked = new Set()
    if (bulkArmModels.length > 0 || bulkArmModelsLoading) return
    bulkArmModelsLoading = true
    try {
      bulkArmModels = await loadModelCatalog()
      bulkArmIndex = buildFuzzyIndex(bulkArmModels)
    } catch (e) {
      bulkArmStatus = 'Failed to load models: ' + errorMessage(e)
    } finally {
      bulkArmModelsLoading = false
    }
  }
  // The Bulk tab is reachable by clicking it from Single, so the load is tied
  // to the tab being visible rather than to the modal opening.
  $effect(() => {
    if (bindModalOpen && bindModalTab === 'many') void openBulkArm()
  })
  // Close the single-bind preset combobox on a click anywhere outside it —
  // modal padding, the title bar, the tab strip, the page behind the overlay.
  // A document listener rather than a wrapper onclick, because the wrapper
  // only sees clicks that bubble through the panel, and a click on the modal's
  // own padding or title never does. A blur handler is not an option: blur
  // fires before the option's click and would cancel the pick.
  $effect(() => {
    if (!bindPresetDropdownOpen) return
    const onDocClick = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null
      if (target?.closest('[data-preset-combobox]')) return
      bindPresetDropdownOpen = false
    }
    // capture: the overlay's own click-to-close handler runs on the same
    // event, and in the bubble phase it may already have unmounted this
    // component before the listener is removed.
    document.addEventListener('click', onDocClick, true)
    return () => document.removeEventListener('click', onDocClick, true)
  })
  // Single-bind preset combobox: a keyword search over name and id, so a
  // 50-preset library stays navigable without scrolling a <select>.
  let bindPresetSearch = $state('')
  let bindPresetDropdownOpen = $state(false)
  // Editing one existing binding reuses the Add modal's Single tab: the id
  // field is disabled and the on/off checkbox appears, which is the whole
  // difference. A second modal for the same two controls was the alternative,
  // and it duplicated the combobox, the outside-click handler, and the footer.
  let bindingEditId = $state('')
  let bindingEditEnabled = $state(true)
  function openBindingEdit(id: string, cfg: JailbreakModelConfig) {
    bindingEditId = id
    bindingEditEnabled = cfg.enabled
    bindModelId = id
    bindPresetId = cfg.presetId || ''
    bindPresetSearch = ''
    bindPresetDropdownOpen = false
    bindError = ''
    bindModalTab = 'single'
    bindModalOpen = true
  }
  let bindPresetOptions = $derived.by(() => {
    const q = bindPresetSearch.trim().toLowerCase()
    if (!q) return presets.slice(0, 50)
    return presets
      .filter((p) => (p.name || '').toLowerCase().includes(q) || (p.id || '').toLowerCase().includes(q))
      .slice(0, 50)
  })
  // The label of whatever is currently bound, so reopening the modal shows the
  // selection instead of an empty field.
  let bindPresetLabel = $derived.by(() => {
    if (!bindPresetId) return 'Default document'
    const p = presets.find((x) => x.id === bindPresetId)
    return p ? p.name || p.id || bindPresetId : bindPresetId
  })
  function toggleBulkArmPick(id: string) {
    const next = new Set(bulkArmPicked)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    bulkArmPicked = next
  }
  // Bulk-arm filter: plain substring by default, or an RE2 pattern when the
  // query starts with "/" — the same convention the keyword rules use, so an
  // operator who already writes `^deepseek` there does not relearn it here.
  // A pattern that fails to compile falls back to substring with a note, so a
  // half-typed regex never leaves the list empty and silent.
  let bulkArmPresetOptions = $derived.by(() => {
    const q = bulkArmPresetSearch.trim().toLowerCase()
    if (!q) return presets.slice(0, 50)
    return presets
      .filter((p) => (p.name || '').toLowerCase().includes(q) || (p.id || '').toLowerCase().includes(q))
      .slice(0, 50)
  })
  // The message shown under the search box. Derived rather than assigned, so
  // nothing writes to state while a value is being computed.
  let bulkArmRegexError = $derived.by(() => {
    const q = bulkArmSearch.trim()
    if (!q.startsWith('/') || bulkArmRegexValid) return ''
    try {
      new RegExp(q.slice(1), 'i')
      return ''
    } catch (e) {
      return `Regex invalid: ${e instanceof Error ? e.message : String(e)}`
    }
  })
  // The regex validity check runs as its own derived, and the filter reads it.
  // Writing bulkArmRegexError from inside bulkArmFiltered used to be the shape
  // here, and it silently broke the filter: a $derived.by that writes to
  // another $state is not re-tracked, so the list never recomputed — the input
  // accepted text, the count stayed at 200, and nothing filtered.
  let bulkArmRegexValid = $derived.by(() => {
    const q = bulkArmSearch.trim()
    if (!q.startsWith('/')) return true
    try {
      new RegExp(q.slice(1), 'i')
      return true
    } catch {
      return false
    }
  })
  let bulkArmFiltered = $derived.by(() => {
    const q = bulkArmSearch.trim()
    if (!q) return bulkArmModels.slice(0, 200)
    if (q.startsWith('/')) {
      if (!bulkArmRegexValid) return []
      const re = new RegExp(q.slice(1), 'i')
      return bulkArmModels.filter((m) => re.test(m)).slice(0, 200)
    }
    // Fuzzy for plain text only: an explicit regex stays authoritative, while a
    // typed id tolerates a stray space or a one or two character slip instead of
    // answering "no matches" and making the operator re-type. The index carries
    // each id's comparison forms, so a keystroke costs one pass over the index
    // rather than a lowercase and separator strip per id.
    return filterFuzzyIndexed(q, bulkArmIndex, 200)
  })
  // Select every id the current filter matches — the regex/substring query is
  // the selector, so "arm everything matching /^deepseek/" is one click.
  function selectAllBulkArmFiltered() {
    const next = new Set(bulkArmPicked)
    for (const id of bulkArmFiltered) next.add(id)
    bulkArmPicked = next
  }
  async function saveBulkArm() {
    const ids = Array.from(bulkArmPicked)
    if (ids.length === 0) {
      bulkArmStatus = 'Pick at least one model id.'
      return
    }
    bulkArmSaving = true
    bulkArmStatus = ''
    let ok = 0
    const failures: string[] = []
    for (const id of ids) {
      try {
        await api.setJailbreakModel(id, bulkArmPresetId || 'default', true)
        ok++
      } catch (e) {
        failures.push(id)
      }
    }
    bulkArmStatus =
      failures.length === 0
        ? `Armed ${ok} model(s).`
        : `Armed ${ok}, failed ${failures.length}: ${failures.slice(0, 3).join(', ')}`
    bulkArmSaving = false
    if (ok > 0) {
      bulkArmPicked = new Set()
      await onSaved()
      bindModalOpen = false
    }
  }
  async function bindModel() {
    const id = bindModelId.trim()
    if (!id) {
      bindError = 'Enter a model, provider, or combo id.'
      return
    }
    bindError = ''
    // Editing keeps the id and honours the on/off checkbox; creating a new
    // binding always switches it on.
    const enabled = bindingEditId ? bindingEditEnabled : true
    try {
      await api.setJailbreakModel(id, bindPresetId, enabled)
      bindModelId = ''
      bindPresetId = ''
      bindingEditId = ''
      await onSaved()
      // The list below is the proof the binding landed, so the modal closes on
      // success and stays open on failure with the reason in view.
      bindModalOpen = false
    } catch (e) {
      bindError = errorMessage(e)
    }
  }
  // A typed binding id that a preset keyword already covers needs no binding.
  let bindHint = $derived.by(() => {
    const id = bindModelId.trim()
    if (!id) return ''
    for (const preset of presets) {
      if (preset.keywords && matchesAnyJailbreakKeyword(id, preset.keywords)) {
        return `Keyword in "${preset.name || preset.id}" already covers this id — binding is optional.`
      }
    }
    return ''
  })
</script>

{#if bindModalOpen}
  <Modal
    isOpen={bindModalOpen}
    onClose={() => (bindModalOpen = false)}
    title={bindingEditId ? 'Edit model binding' : 'Add model bindings'}
    size="xl"
    icon={bindingEditId ? 'edit' : 'link'}
  >
    {#if !bindingEditId}
    <!-- Two tabs: type one id by hand, or pick many from the live catalog.
         Single opens first — it is the common case. Editing an existing
         binding always lands on Single, so the strip is hidden then.
         The segmented treatment is the one the Proxy Pools Bulk Add dialog
         uses, so the two "one by hand vs many at once" dialogs match. -->
    <div class="flex gap-1 rounded-lg border border-border/50 bg-surface-2 p-1 mb-5" role="tablist" aria-label="Binding mode">
      <button
        type="button"
        role="tab"
        aria-selected={bindModalTab === 'single'}
        onclick={() => (bindModalTab = 'single')}
        class="flex-1 rounded-md px-3 py-1.5 text-xs font-medium transition-colors {bindModalTab === 'single'
          ? 'bg-brand-500 text-white shadow-sm'
          : 'text-text-muted hover:text-text-main'}"
      >
        Single
      </button>
      <button
        type="button"
        role="tab"
        aria-selected={bindModalTab === 'many'}
        onclick={() => (bindModalTab = 'many')}
        class="flex-1 rounded-md px-3 py-1.5 text-xs font-medium transition-colors {bindModalTab === 'many'
          ? 'bg-brand-500 text-white shadow-sm'
          : 'text-text-muted hover:text-text-main'}"
      >
        Bulk
      </button>
    </div>
    {/if}

    {#if bindModalTab === 'single'}
      <div class="space-y-4">
        <p class="text-xs text-text-subtle">
          {bindingEditId
            ? 'The id is what the client sends, so it cannot change here. Unbind and re-add to bind a different id.'
            : 'Type one model, provider, or combo id exactly as the client sends it, then pick the preset it resolves to.'}
        </p>
        <label class="block space-y-1.5">
          <span class="text-xs text-text-muted">Model / provider / combo id</span>
          <input
            type="text"
            bind:value={bindModelId}
            list="jailbreak-model-catalog"
            disabled={!!bindingEditId}
            placeholder="deepseek-v4-flash"
            class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm font-code outline-none focus:border-brand-500 disabled:opacity-50"
          />
        </label>
        <label class="block space-y-1.5">
          <span class="text-xs text-text-muted">Preset</span>
          <div class="relative" data-preset-combobox>
            <input
              type="text"
              value={bindPresetDropdownOpen ? bindPresetSearch : bindPresetLabel}
              onfocus={() => {
                bindPresetSearch = ''
                bindPresetDropdownOpen = true
              }}
              oninput={(e) => {
                bindPresetSearch = e.currentTarget.value
                bindPresetDropdownOpen = true
              }}
              placeholder="Search presets…"
              aria-label="Search presets"
              class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm placeholder:text-text-subtle outline-none focus:border-brand-500"
            />
            {#if bindPresetDropdownOpen}
              <ul
                class="absolute z-10 mt-1 w-full max-h-48 overflow-y-auto rounded-[10px] border border-border-subtle bg-surface shadow-lg divide-y divide-border"
              >
                <li>
                  <button
                    type="button"
                    onclick={() => {
                      bindPresetId = ''
                      bindPresetSearch = ''
                      bindPresetDropdownOpen = false
                    }}
                    class="w-full text-left px-3 py-2 text-sm text-text-main hover:bg-surface-2 {bindPresetId === ''
                      ? 'text-brand-500 font-medium'
                      : ''}"
                  >
                    Default document
                  </button>
                </li>
                {#each bindPresetOptions as preset (preset.id ?? preset.name)}
                  <li>
                    <button
                      type="button"
                      onclick={() => {
                        bindPresetId = preset.id ?? ''
                        bindPresetSearch = ''
                        bindPresetDropdownOpen = false
                      }}
                      class="w-full text-left px-3 py-2 text-sm text-text-main hover:bg-surface-2 truncate {bindPresetId ===
                      (preset.id ?? '')
                        ? 'text-brand-500 font-medium'
                        : ''}"
                    >
                      {preset.name || preset.id}
                      {#if preset.kind}<span class="ml-1.5 text-[10px] text-text-subtle uppercase">{preset.kind}</span>{/if}
                    </button>
                  </li>
                {/each}
                {#if bindPresetOptions.length === 0}
                  <li class="px-3 py-2 text-xs text-text-subtle">No preset matches.</li>
                {/if}
              </ul>
            {/if}
          </div>
        </label>
        {#if bindError}<p class="text-xs text-error">{bindError}</p>{/if}
        {#if bindHint}<p class="text-xs text-text-muted">{bindHint}</p>{/if}
        {#if bindingEditId}
          <label class="flex items-center gap-2 cursor-pointer select-none">
            <input type="checkbox" bind:checked={bindingEditEnabled} class="w-4 h-4 accent-brand-500" />
            <span class="text-sm text-text-main">Inject this preset for the id above</span>
          </label>
        {/if}
        <div class="flex justify-end gap-2 pt-4 border-t border-border-subtle">
          <Button variant="secondary" size="md" onclick={() => (bindModalOpen = false)}>Cancel</Button>
          <Button variant="primary" size="md" onclick={bindModel} disabled={busy}>
            {bindingEditId ? 'Save' : 'Bind'}
          </Button>
        </div>
      </div>
    {:else}
      <div class="space-y-4">
      <p class="text-xs text-text-subtle">
        Pick model ids from the live catalog, then choose the preset below. Every picked id is bound to it.
      </p>

      <!-- Search: plain substring, or an RE2 pattern when the query starts with "/" -->
      <div class="space-y-1.5">
        <input
          type="text"
          bind:value={bulkArmSearch}
          placeholder="Filter models…  (/^deepseek for regex)"
          aria-label="Filter models"
          class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-sm text-text-main font-code placeholder:text-text-subtle"
        />
        <p class="text-[11px] text-text-subtle">
          Fuzzy by default: spacing and a one or two character slip still match, so
          <span class="font-code text-text-muted">deepseek chat</span> finds
          <span class="font-code text-text-muted">deepseek/chat-v3</span>. Start with
          <span class="font-code text-text-muted">/</span> for an exact RE2 regex, matched
          case-insensitively — e.g. <span class="font-code text-text-muted">/^deepseek</span> or
          <span class="font-code text-text-muted">/(kimi|glm)-\d</span>.
        </p>
        {#if bulkArmRegexError}
          <p class="text-[11px] text-error">{bulkArmRegexError}</p>
        {/if}
      </div>

      {#if bulkArmModelsLoading}
        <p class="text-xs text-text-muted">Loading catalog…</p>
      {:else if bulkArmModels.length === 0}
        <div class="space-y-2">
          <p class="text-xs text-text-subtle">
            {bulkArmStatus
              ? 'The live catalog could not be loaded, so there is nothing to pick from yet.'
              : 'No models available.'}
          </p>
          <Button variant="secondary" size="sm" onclick={openBulkArm}>
            {bulkArmStatus ? 'Retry' : 'Reload catalog'}
          </Button>
        </div>
      {:else}
        <!-- Separator closes the search block, so the result count and Select
             all read as the header of the list below rather than part of the
             search hint. -->
        <div class="flex items-center justify-between gap-2 pt-3 border-t border-border-subtle">
          <span class="text-[11px] text-text-subtle">
            {bulkArmFiltered.length} match{bulkArmFiltered.length === 1 ? '' : 'es'}
            {#if bulkArmModels.length > 200} (first 200 shown){/if}
          </span>
          <button
            type="button"
            onclick={selectAllBulkArmFiltered}
            disabled={bulkArmFiltered.length === 0}
            class="text-xs text-brand-500 hover:underline disabled:opacity-40"
          >
            Select all matches
          </button>
        </div>
        <ul class="divide-y divide-border rounded-[10px] border border-border-subtle overflow-y-auto max-h-[40vh]">
          {#each bulkArmFiltered as id (id)}
            <li>
              <label class="flex items-center gap-2 px-3 py-2 cursor-pointer hover:bg-surface-2">
                <input
                  type="checkbox"
                  checked={bulkArmPicked.has(id)}
                  onchange={() => toggleBulkArmPick(id)}
                  class="w-4 h-4 accent-brand-500"
                />
                <span class="text-sm text-text-main font-code truncate">{id}</span>
              </label>
            </li>
          {/each}
        </ul>
      {/if}

      <!-- Preset picker sits below the results: the operator picks the models
           first, then decides what they become. It is a searchable combobox so
           a 50-preset library stays navigable. -->
      <div class="pt-4 border-t border-border-subtle space-y-2">
        <span class="text-xs text-text-muted">Bind the picked ids to…</span>
        <div class="relative">
          <input
            type="text"
            bind:value={bulkArmPresetSearch}
            placeholder="Search presets…"
            aria-label="Search presets"
            onfocus={() => (bulkArmPresetDropdownOpen = true)}
            class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-sm text-text-main placeholder:text-text-subtle outline-none focus:border-brand-500"
          />
          {#if bulkArmPresetDropdownOpen}
            <ul class="absolute z-10 mt-1 w-full max-h-48 overflow-y-auto rounded-[10px] border border-border-subtle bg-surface shadow-lg divide-y divide-border">
              <li>
                <button
                  type="button"
                  onclick={() => {
                    bulkArmPresetId = ''
                    bulkArmPresetSearch = 'Default document'
                    bulkArmPresetDropdownOpen = false
                  }}
                  class="w-full text-left px-3 py-2 text-sm text-text-main hover:bg-surface-2"
                >
                  Default document
                </button>
              </li>
              {#each bulkArmPresetOptions as preset (preset.id ?? preset.name)}
                <li>
                  <button
                    type="button"
                    onclick={() => {
                      bulkArmPresetId = preset.id ?? ''
                      bulkArmPresetSearch = preset.name || preset.id || ''
                      bulkArmPresetDropdownOpen = false
                    }}
                    class="w-full text-left px-3 py-2 text-sm text-text-main hover:bg-surface-2 truncate"
                  >
                    {preset.name || preset.id}
                    {#if preset.kind}<span class="ml-1.5 text-[10px] text-text-subtle uppercase">{preset.kind}</span>{/if}
                  </button>
                </li>
              {/each}
              {#if bulkArmPresetOptions.length === 0}
                <li class="px-3 py-2 text-xs text-text-subtle">No preset matches.</li>
              {/if}
            </ul>
          {/if}
        </div>
      </div>

      {#if bulkArmStatus}<p class="text-xs text-text-muted">{bulkArmStatus}</p>{/if}
      <div class="flex items-center justify-between gap-2 pt-4 border-t border-border-subtle">
        <span class="text-xs text-text-subtle">{bulkArmPicked.size} picked</span>
        <div class="flex gap-2">
          <Button variant="secondary" size="md" onclick={() => (bindModalOpen = false)}>Cancel</Button>
          <Button variant="primary" size="md" onclick={saveBulkArm} disabled={bulkArmSaving || bulkArmPicked.size === 0}>
            {bulkArmSaving ? 'Binding…' : 'Bulk Bind'}
          </Button>
        </div>
      </div>
      </div>
    {/if}
  </Modal>
{/if}
