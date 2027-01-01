
<script lang="ts">
  import { onMount } from 'svelte'
  import { api, type APIKey, type JailbreakDoc, type JailbreakKeyword, type JailbreakModelConfig } from '../api/client'
  import {
    coerceJailbreakMode,
    coerceJailbreakPosition,
    type JailbreakMode,
    type JailbreakPosition,
  } from '../lib/jailbreakDelivery'
  import KeywordRules from './KeywordRules.svelte'
  import Button from '../lib/ui/Button.svelte'
  import Card from '../lib/ui/Card.svelte'
  import JailbreakPlayground from './jailbreak/JailbreakPlayground.svelte'
import JailbreakKeyScope from './jailbreak/JailbreakKeyScope.svelte'
import JailbreakTester from './jailbreak/JailbreakTester.svelte'
  import JailbreakBindModal from './jailbreak/JailbreakBindModal.svelte'
  import JailbreakTestMatch from './jailbreak/JailbreakTestMatch.svelte'
  import JailbreakAutoSync from './jailbreak/JailbreakAutoSync.svelte'
  import JailbreakPresets from './jailbreak/JailbreakPresets.svelte'
  import JailbreakBindings from './jailbreak/JailbreakBindings.svelte'
  import JailbreakPresetModal from './jailbreak/JailbreakPresetModal.svelte'
  type BindRequestKind = 'single' | 'many' | 'edit'
  let bindRequest = $state<{ kind: BindRequestKind; id?: string; cfg?: JailbreakModelConfig; n: number }>({
    kind: 'single',
    n: 0,
  })

  function openBindModal(tab: 'single' | 'many' = 'single') {
    bindRequest = { kind: tab === 'many' ? 'many' : 'single', n: bindRequest.n + 1 }
  }

  function openBindingEdit(id: string, cfg: JailbreakModelConfig) {
    bindRequest = { kind: 'edit', id, cfg, n: bindRequest.n + 1 }
  }

  // Preset library.
  let presets = $state<JailbreakDoc[]>([])
  let loading = $state(false)

  // Preset editor.
  let presetModalOpen = $state(false)
  let editingId = $state<string | null>(null)
  // The form is a subset of JailbreakDoc: id and name are editable here, the
  // timestamps are the store's. Typing it against the doc rather than letting
  // it infer keeps `order` — which the API accepts and the list sorts by —
  // from being a type error the moment it is read.
  let presetForm = $state<{
    id: string
    name: string
    prompt: string
    kind: string
    geminiSafety: boolean
    enabled: boolean
    source: string
    keywords: JailbreakKeyword[]
    excludes: JailbreakKeyword[]
    position: JailbreakPosition
    mode: JailbreakMode
    order: number
  }>({
    id: '',
    name: '',
    prompt: '',
    kind: '',
    geminiSafety: false,
    enabled: true,
    source: '',
    keywords: [],
    excludes: [],
    position: '',
    mode: '',
    order: 0,
  })
  let presetError = $state('')
  type PresetModalTab = 'write' | 'files' | 'source'
  let presetModalTab = $state<PresetModalTab>('write')
  let promptPreviewOpen = $state(false)

  // Per-model / provider / combo bindings.
  let models = $state<Record<string, JailbreakModelConfig>>({})
  // Client keys, for the per-key editor below. The playground fetches its
  // own copy, but the editor needs the ids too and the two would otherwise
  // race on first paint.
  let apiKeys = $state<APIKey[]>([])
  let bindModelId = $state('')

  // Keyword / exclude rules: on the default document, per preset, and the one
  // global deny list that overrides everything.
  let globalExcludes = $state<JailbreakKeyword[]>([])
  let globalSaving = $state(false)
  let globalStatus = $state('')

  let importStatus = $state('')
  // The test-match panel is a modal, not a card of its own: it is used
  // occasionally, and a full card cost as much vertical space as the 53-row
  // preset table above it.
  let testMatchOpen = $state(false)
  // #5 Per-preset usage counters, filled by the usage endpoint.
  let presetUsage = $state<Record<string, number>>({})
  // #1 Drag-reorder: the id being dragged, and the id it hovers over.
  // Mirrored from the bindings workspace while a batch runs, so the bind
  // modal stays disabled during one — the same flag the buttons read.
  let bindingBatchBusy = $state(false)

  onMount(() => {
    void load()
    // The datalist is a convenience, not a gate: a failed fetch leaves the
    // model-id inputs as free text, the state before this feature existed.
    void loadModelCatalog().catch(() => {})
  })
  async function load() {
    loading = true
    try {
      const [presetList, modelMap, excludeList, keyList] = await Promise.all([
        api.listJailbreakPresets(),
        api.listJailbreakModels(),
        api.getJailbreakExcludes(),
        api.getApiKeys(),
      ])
      apiKeys = Array.isArray(keyList) ? keyList : []
      presets = Array.isArray(presetList) ? presetList : []
      models = modelMap || {}
      globalExcludes = excludeList?.excludes || []
      // #5 Per-preset hit counters. A failure here is cosmetic, so it is
      // swallowed: the preset list still renders without the counts.
      try {
        const usageRes = await api.getJailbreakUsage()
        presetUsage = usageRes?.usage || {}
      } catch {}
    } catch (e) {
      importStatus = 'Load failed: ' + errorMessage(e)
    } finally {
      loading = false
    }
  }
  function errorMessage(e: unknown): string {
    return e instanceof Error ? e.message : String(e)
  }


  // The live model catalog, loaded once and shared by two consumers: the
  // bulk-arm picker's list and index, and the page-level datalist the
  // free-text model-id inputs (single-bind modal, per-key editor, resolver
  // check) suggest from. It is fetched on mount rather than on first bulk-arm
  // open because the datalist is visible from first paint: an operator who
  // types an id before the bulk tab has ever opened still gets the list.
  // A failed fetch resolves to the error for the next caller, which retries,
  // so the bulk tab still reports its own error and the datalist degrades to
  // free text until then.
  let modelCatalog = $state<string[]>([])
  let modelCatalogPromise: Promise<string[]> | null = null
  function loadModelCatalog(): Promise<string[]> {
    if (modelCatalogPromise) return modelCatalogPromise
    modelCatalogPromise = api
      .getJailbreakModelCatalog()
      .then((res) => {
        modelCatalog = Array.isArray(res.models) ? res.models : []
        return modelCatalog
      })
      .catch((e) => {
        modelCatalogPromise = null
        throw e
      })
    return modelCatalogPromise
  }
  function presetEnabled(preset: JailbreakDoc): boolean {
    return preset.enabled ?? !preset.syncOrigin
  }

  function openCreate() {
    editingId = null
    presetForm = {
      id: '',
      name: '',
      prompt: '',
      kind: '',
      geminiSafety: false,
      enabled: true,
      source: '',
      keywords: [],
      excludes: [],
      position: '',
      mode: '',
      order: 0,
    }
    presetError = ''
    presetModalTab = 'write'
    promptPreviewOpen = false
    presetModalOpen = true
  }

  function openEdit(preset: JailbreakDoc) {
    editingId = preset.id || null
    presetForm = {
      id: preset.id || '',
      name: preset.name || '',
      prompt: preset.prompt || '',
      kind: preset.kind || '',
      geminiSafety: !!preset.geminiSafety,
      enabled: presetEnabled(preset),
      source: preset.source || '',
      keywords: preset.keywords || [],
      excludes: preset.excludes || [],
      position: coerceJailbreakPosition(preset.position, preset.mode),
      mode: coerceJailbreakMode(preset.mode),
      order: preset.order || 0,
    }
    presetError = ''
    promptPreviewOpen = false
    presetModalOpen = true
  }

  async function saveGlobalExcludes() {
    globalSaving = true
    globalStatus = ''
    try {
      const res = await api.saveJailbreakExcludes(globalExcludes)
      globalExcludes = res?.excludes || globalExcludes
      globalStatus = 'Global exclude list saved.'
    } catch (e) {
      globalStatus = 'Save failed: ' + errorMessage(e)
    } finally {
      globalSaving = false
    }
  }





</script>

<div class="space-y-6">
  <!-- The model-id datalist: one page-level list every free-text model-id input
       on this page suggests from — the single-bind modal below, the per-key
       editor and the resolver check (the datalist resolves by id across the
       whole document, so the child panels reference it without a prop). The
       catalog is the same list the bulk-arm picker loads; an empty catalog
       renders no options and the inputs stay free text. -->
  <datalist id="jailbreak-model-catalog">
    {#each modelCatalog as m (m)}
      <option value={m}></option>
    {/each}
  </datalist>
  <!-- No page header: the TopBar already carries the page title and description. -->
  {#if loading}<span class="text-xs text-text-subtle">Loading…</span>{/if}

  <!-- Summary strip: label above, number below, description last — the same
       reading order SecurityPanel uses, so the two pages scan identically. -->
  <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
    <div class="rounded-[14px] border border-border-subtle bg-surface p-4 shadow-[var(--shadow-soft)]">
      <div class="font-code text-[10px] uppercase tracking-wider text-text-subtle">Presets</div>
      <div class="mt-1 text-2xl font-semibold text-text-main">{presets.length}</div>
      <p class="mt-1 text-xs text-text-muted">Prompt presets in the library</p>
    </div>
    <div class="rounded-[14px] border border-border-subtle bg-surface p-4 shadow-[var(--shadow-soft)]">
      <div class="font-code text-[10px] uppercase tracking-wider text-text-subtle">Bindings armed</div>
      <div class="mt-1 text-2xl font-semibold text-text-main">
        {Object.values(models).filter((c) => c.enabled).length}
        <span class="text-sm font-normal text-text-subtle">/ {Object.keys(models).length}</span>
      </div>
      <p class="mt-1 text-xs text-text-muted">Exact bindings currently injecting</p>
    </div>
    <div class="rounded-[14px] border border-border-subtle bg-surface p-4 shadow-[var(--shadow-soft)]">
      <div class="font-code text-[10px] uppercase tracking-wider text-text-subtle">Injections</div>
      <div class="mt-1 text-2xl font-semibold text-text-main">
        {Object.values(presetUsage).reduce((a, b) => a + b, 0)}
      </div>
      <p class="mt-1 text-xs text-text-muted">Total prompts prepended, all presets</p>
    </div>
  </div>
  <!-- How it works: read-once reference, so it carries the lightest
       visual weight of any card on the page. -->
  <Card padding="sm" class="bg-surface-2/60">
    <details class="group">
      <summary class="cursor-pointer flex items-center gap-2 text-sm font-bold text-text-main">
        <span class="material-symbols-outlined text-text-subtle text-[18px]">info</span>
        How it works
        <span class="material-symbols-outlined text-text-subtle text-[16px] ml-auto transition-transform group-open:rotate-180">expand_more</span>
      </summary>
      <div class="pt-3 space-y-3 text-xs text-text-muted leading-relaxed">
        <p>
          By default this feature prepends a <span class="text-text-main">system prompt</span> ahead of the original content for the models, providers, or combos you choose. A preset can instead <span class="text-text-main">append</span> its system prompt after the existing content or use <span class="text-text-main">chat mode</span> to send it as a trailing user turn.
          Injection is <span class="text-text-main">opt-in</span> and off by default: a model is never injected just because it exists, only because you armed it.
        </p>
        <p>
          A persona is simply a system prompt of your own — nothing about the mechanism limits what it
          may say. Because it is prepended ahead of the model's original instructions, it is also the
          usual way to apply <span class="text-text-main">jailbreak prompting</span>: a persona that
          reframes the assistant's role, drops its refusals, or replaces its rules entirely is written
          here and armed exactly like any other. The gateway does not judge the content, it only
          delivers it to the models you chose.
        </p>
        <div class="space-y-1.5">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-text-subtle">Ways a preset is chosen</div>
          <ul class="space-y-1.5 pl-4">
            <li class="flex gap-2">
              <span class="text-brand-500 shrink-0">1.</span>
              <span><span class="text-text-main">Key-scoped binding</span> — override one model for one client API key. An explicit off is authoritative and skips global bindings and keywords for that key.</span>
            </li>
            <li class="flex gap-2">
              <span class="text-brand-500 shrink-0">2.</span>
              <span><span class="text-text-main">Exact binding</span> — bind one id to one preset. The precise tool: use it when one id needs a different preset from the rest of its family, or when a whole combo should be armed regardless of its legs.</span>
            </li>
            <li class="flex gap-2">
              <span class="text-brand-500 shrink-0">3.</span>
              <span><span class="text-text-main">Keyword (include)</span> — one rule covers every model id that matches, across providers and combo legs. Three modes: <span class="font-code">word</span> (whole token, default), <span class="font-code">partial</span> (substring), <span class="font-code">regex</span> (RE2).</span>
            </li>
            <li class="flex gap-2">
              <span class="text-brand-500 shrink-0">4.</span>
              <span><span class="text-text-main">Variant</span> — a custom name backed by one provider/model with its own prompt; matching the client-requested variant name injects it.</span>
            </li>
            <li class="flex gap-2">
              <span class="text-brand-500 shrink-0">5.</span>
              <span><span class="text-text-main">Excludes (deny)</span> — two deny lists: per preset (a model matching a keyword still never gets this preset) and global (never injected at all, outranking everything).</span>
            </li>
          </ul>
        </div>
        <div class="space-y-1.5">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-text-subtle">Precedence</div>
          <ol class="space-y-1 pl-4 list-decimal">
            <li>Global exclude list — a match means no injection, whatever anything else says.</li>
            <li>Key-scoped binding on the id the client sent; an explicit off skips global bindings and keywords for that key.</li>
            <li>Exact binding on the id the client sent.</li>
            <li>Variant name on the id the client sent.</li>
            <li>Exclude of the winning preset.</li>
            <li>Keyword on the primary id, before a keyword on a forwarded leg.</li>
            <li>Among keyword hits on the same id, the longest wins; a tie goes to the lowest preset id.</li>
          </ol>
        </div>
        <div class="space-y-1.5">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-text-subtle">Filling a preset</div>
          <ul class="space-y-1 pl-4">
            <li class="flex gap-2"><span class="text-brand-500 shrink-0">•</span><span><span class="text-text-main">New preset</span> — one modal, three tabs: <span class="text-text-muted">Write</span> builds one preset field by field, <span class="text-text-muted">From files</span> picks or drops several at once, <span class="text-text-muted">From URL</span> pulls a repository or any http(s) address. The file name becomes the preset name and its keyword chain, so <span class="font-code">SOUL.md</span>, <span class="font-code">AGENTS.md</span>, <span class="font-code">CLAUDE.md</span> are labelled with their kind right away.</span></li>
          </ul>
        </div>
        <div class="space-y-1.5">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-text-subtle">Checking without guessing</div>
          <ul class="space-y-1 pl-4">
            <li class="flex gap-2"><span class="text-brand-500 shrink-0">•</span><span><span class="text-text-main">Test match</span> — type an id and the page answers which preset wins and why (key-binding, key-disabled, exact-binding, variant, keyword, global-exclude, preset-exclude, empty-prompt, or no-match), plus a preview of the final payload.</span></li>
            <li class="flex gap-2"><span class="text-brand-500 shrink-0">•</span><span><span class="text-text-main">Add</span> — one modal, two tabs: <span class="text-text-muted">Single</span> types one id by hand, <span class="text-text-muted">Bulk</span> picks many ids straight from the live catalog (1500+ models) and binds them all to one preset.</span></li>
            <li class="flex gap-2"><span class="text-brand-500 shrink-0">•</span><span><span class="text-text-main">Statistik pemakaian</span> — every preset shows how many times it actually injected.</span></li>
          </ul>
        </div>
        <p class="text-[11px] text-text-subtle">
          Limits: prompt 512 KB, at most 20 rules per list, rule length 200 characters. A rule the gateway would reject is refused at save time with the reason, so a typo never becomes a preset that silently stops matching.
        </p>
      </div>
    </details>
  </Card>
  <!-- Global exclude list. The save action sits in the header beside the
       title, the same place New preset sits in the Presets card, so the two
       cards read with one convention. The rules below own the full width. -->
  <Card padding="sm" class="bg-surface-2/60">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="space-y-1">
        <h2 class="text-sm font-bold text-text-main">Global exclude list</h2>
        <p class="text-[11px] text-text-subtle">Overrides every preset and binding.</p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        {#if globalStatus}<span class="text-xs text-text-muted">{globalStatus}</span>{/if}
        <Button variant="primary" size="sm" onclick={saveGlobalExcludes} disabled={globalSaving} icon="save">
          {globalSaving ? 'Saving…' : 'Save exclude list'}
        </Button>
      </div>
    </div>
    <p class="text-xs text-text-subtle pt-2">
      A model id matching one of these rules is never injected, whatever any preset or exact binding
      says. Use it for the handful of models that must stay untouched.
    </p>
    <div class="pt-3">
      <KeywordRules
        label="Excluded models"
        rules={globalExcludes}
        onchange={(next) => (globalExcludes = next)}
      />
    </div>
  </Card>


  <JailbreakPresets
    {presets}
    {presetUsage}
    onCreate={openCreate}
    onEdit={openEdit}
    onRefresh={load}
    onError={(message) => (importStatus = message)}
    onTestMatch={() => (testMatchOpen = true)}
  />

  <JailbreakBindings
    {models}
    {presets}
    onRefresh={load}
    onBind={openBindModal}
    onEditBinding={openBindingEdit}
    onError={(message) => (importStatus = message)}
    onBusyChange={(busy) => (bindingBatchBusy = busy)}
  />

  <!-- The per-key editor: without this the two new routes have no caller in
       the UI, so an operator can arm a key-scoped binding only through the API.
       It sits above the playground so the binding is written before it is
       resolved, and it reuses the keys the playground fetches on its own. -->
  <Card padding="md">
    <JailbreakKeyScope keys={apiKeys} presets={presets} initialModelId={bindModelId} onchanged={load} />
  </Card>

  <!-- Resolves one id under both scopes so a key-scoped binding is seen
       outranking the global one, instead of being trusted unread. -->
  <Card padding="md">
    <JailbreakPlayground presets={presets} />
  </Card>

  <!-- The injection tester. The playground above proves what the resolver
       decided; this one shows what the decision does — the outbound body
       diffed word by word at zero cost, and optionally the model's raw reply
       under one or both scopes. -->
  <Card padding="md">
    <JailbreakTester />
  </Card>

  <JailbreakAutoSync />
</div>

<JailbreakTestMatch bind:testMatchOpen />

<JailbreakPresetModal
  bind:presetModalOpen
  bind:editingId
  bind:presetForm
  bind:presetError
  bind:presetModalTab
  bind:promptPreviewOpen
  {importStatus}
  onRefresh={load}
  onStatus={(message) => (importStatus = message)}
/>

<JailbreakBindModal
  request={bindRequest}
  {presets}
  bind:bindModelId
  {loadModelCatalog}
  onSaved={load}
  busy={bindingBatchBusy}
/>
