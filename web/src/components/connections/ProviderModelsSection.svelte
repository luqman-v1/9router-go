<script lang="ts">
  import { onMount, untrack, type Snippet } from 'svelte'
  import {
    api,
    type ProviderConnection,
    type ProviderNode,
    type ModelCaps,
  } from '../../api/client'
  import { PROVIDER_CATALOG_MAP } from '../../lib/providers'
  import { getModelsByProviderId, PROVIDER_ID_TO_ALIAS } from '../../lib/models'
  import { copyToClipboard } from '../../lib/clipboard'
  import { parseModelIds } from '../../lib/bulk-models'
  import { inferModelKind, customModelKeyFor } from '../../lib/modelKindInference'
  import { buildEditedRow, pruneDisabledAfterDelete } from '../../lib/customModelEdit'
  import type { CustomModelType } from './modelTypeOptions'
  import { notifyCustomModelsChanged } from '../../lib/customModels'
  import {
    loadDeprecations,
    refreshDeprecations,
    subscribeDeprecations,
    deprecationFor,
  } from '../../lib/modelDeprecations.svelte'
  import DeprecatedBadge from '../../lib/ui/DeprecatedBadge.svelte'
  import {
    buildAvailableModels,
    fetchProviderModelsData,
    fetchSuggestedModels,
    isChatModel,
    providerDisplayPrefix,
    type CustomModelData,
    type ModelItem,
    type SuggestedModel,
  } from './types'
  import {
    formatCheckAllSummary,
    getBlockedModelIds,
    isProbeStale,
    latestLiveRequestOutcome,
    parseModelTestVerdict,
    type CheckAllSummary,
    type ModelTestStatus,
    type RequestDetailListRow,
  } from './modelCheckAll'
  import {
    applyModelListFilter,
    EMPTY_MODEL_LIST_FILTER,
    selectedVisibleIds,
    selectionState,
    toggleSelectAll as toggleSelectAllModels,
    type ModelListFilter,
    type ModelRowView,
  } from './modelListFilter'
  import ModelSearchBar from './ModelSearchBar.svelte'
  import ModelFilterChips from './ModelFilterChips.svelte'
  import ModelBatchBar from './ModelBatchBar.svelte'
  import ModelImportPreview from './ModelImportPreview.svelte'
  import { buildImportPreviewActiveIds, type ImportPreviewModel } from './modelImportPreview'
  import AddCustomModelModal from './AddCustomModelModal.svelte'
  import ModelCapsEditorModal from './ModelCapsEditorModal.svelte'
  import {
    computeProviderThinkingOptions,
    formatThinkingOptionLabel,
    resolveProviderThinkingSuffix,
  } from './providerThinking'

  interface Props {
    providerId: string
    providerConnections: ProviderConnection[]
    selectedNode: ProviderNode | undefined
    catalogAlias?: string
    modelPrefix?: string
    modelsFetcher?: { url: string; type: string }
    isCompatibleNode: boolean
    isAnthropicCompatibleNode: boolean
    checkIsActiveSession: (modelId: string) => boolean
    freePiBanner?: Snippet
    freebuffBanner?: Snippet<[Array<{ id: string; name: string }>]>
  }

  let {
    providerId,
    providerConnections,
    selectedNode,
    catalogAlias,
    modelPrefix,
    modelsFetcher,
    isCompatibleNode,
    isAnthropicCompatibleNode,
    checkIsActiveSession,
    freePiBanner,
    freebuffBanner,
  }: Props = $props()


  onMount(() => {
    void refreshLatestRequestDetails()
    const detailsTimer = setInterval(() => {
      void refreshLatestRequestDetails()
    }, 10_000)
    return () => clearInterval(detailsTimer)
  })

  let storageAlias = $derived(
    selectedNode?.id || catalogAlias || PROVIDER_ID_TO_ALIAS[providerId] || providerId
  )

  function displayAlias(): string {
    return providerDisplayPrefix(providerId, selectedNode, modelPrefix)
  }

  let providerThinking = $state<Record<string, { mode?: string }>>({})
  let lastLoadedProviderId = ''

  // Models state
  let customModels = $state<CustomModelData[]>([])
  let disabledModelIds = $state<string[]>([])
  let builtInModels = $derived(getModelsByProviderId(providerId).filter(isChatModel))
  let providerCustomModels = $derived(
    customModels.filter(
      (m) => (m.providerAlias === storageAlias || m.providerAlias === providerId) && isChatModel(m)
    )
  )
  let allAvailableModels = $derived<ModelItem[]>(
    buildAvailableModels(builtInModels, providerCustomModels)
  )
  // Registry order, like upstream: `models` there is getModelsByProviderId()
  // verbatim (providers/[id]/page.js:158) with custom models appended after the
  // catalog, so the rows read in the same sequence on both dashboards.
  let visibleModels = $derived(allAvailableModels.filter((m) => !disabledModelIds.includes(m.id)))
  // ── Model list toolbar state (search / filter / batch selection) ──
  // One filter object drives both lists below: the registered-provider grid
  // and the compatible-node list. Selection is id-based so it survives a
  // filter change; it is cleared on provider switch with the rest of the
  // model state (see the reset block below).
  let compatibleRows = $derived.by(() => {
    const rows: Array<{
      id: string
      source: 'custom' | 'legacyAlias'
      alias?: string
      addedAt?: number
      kind?: string
    }> = []
    const seen = new Set<string>()
    for (const cm of customModels) {
      if (!cm.id || cm.providerAlias !== storageAlias) continue
      // Every custom row on this node is listed, whatever its kind. This list is
      // the only place a compatible node's custom models can be seen, tested or
      // deleted, so filtering out the non-LLM ones made an imported TTS or video
      // model unreachable: correctly absent from /v1/models, and equally absent
      // from the one screen that could remove it. The row carries its kind so
      // delete addresses the right key.
      const full = `${displayAlias()}/${cm.id}`
      if (seen.has(full)) continue
      seen.add(full)
      // The kv store carries no per-row timestamp, so the add date is the
      // position the row arrived in: the API returns the scope's keys in
      // insertion order, and the newest write is last. A later row with the
      // same key keeps its original position (the upsert does not move it),
      // which is what "when was this first registered" means.
      rows.push({
        id: cm.id,
        source: 'custom',
        addedAt: customModels.length - customModels.indexOf(cm),
        kind: cm.type || 'llm',
      })
    }
    const prefix = `${storageAlias}/`
    for (const [alias, full] of Object.entries(modelAliases || {})) {
      if (typeof full !== 'string' || !full.startsWith(prefix)) continue
      const id = full.slice(prefix.length)
      if (!id || seen.has(full)) continue
      seen.add(full)
      rows.push({ id, source: 'legacyAlias', alias })
    }
    // Display-only A–Z sort (case-insensitive) so the list order is stable
    // instead of following the API response object's key order, which varies
    // between requests. rows is created above on every evaluation, so the
    // in-place sort is safe.
    return rows.sort((a, b) => a.id.localeCompare(b.id, undefined, { sensitivity: 'base' }))
  })
  let modelListFilter = $state<ModelListFilter>({ ...EMPTY_MODEL_LIST_FILTER })
  let selectedModelIds = $state<Set<string>>(new Set())

  // Both lists as the toolbar's row shape. The registered grid maps
  // registry + custom models; the compatible list maps custom + legacy
  // alias rows.
  //
  // Caps come from GET /api/models/caps, which resolves BOTH branches: the
  // static registry catalog for a registered provider, and the custom rows
  // a compatible node carries (model_caps.go customModelCaps — a node with
  // only imported models has no static catalog, so that path publishes the
  // saved flags and the capability registry's own resolution). The row's
  // static caps are the fallback for a model the endpoint has not answered
  // yet, so the chips never read all-false on a model that does have them.
  let registeredRows = $derived<ModelRowView[]>(
    allAvailableModels.map((m) => {
      const caps = modelCaps[m.id] ?? m.caps
      return {
        id: m.id,
        name: m.name,
        source: m.isCustom ? 'custom' : 'registry',
        caps: {
          vision: !!caps?.vision,
          reasoning: !!caps?.reasoning,
          search: !!caps?.search,
          free: !!caps?.free,
          jailbreak: !!caps?.jailbreak,
        },
        thinkingLevels: modelCaps[m.id]?.thinkingLevels ?? [],
        deprecated: deprecationFor(providerId, m.id) !== null,
        disabled: disabledModelIds.includes(m.id),
        testStatus: modelTestStatuses[m.id],
        latencyMs: modelTestLatency[m.id],
      }
    })
  )

  let compatibleRowViews = $derived<ModelRowView[]>(
    compatibleRows.map((r) => {
      // A custom row's saved flags arrive through the same caps endpoint;
      // a legacy alias row has no saved block, so the capability registry's
      // own id-based resolution is the only source left.
      const caps = modelCaps[r.id]
      return {
        id: r.id,
        source: r.source,
        caps: {
          vision: !!caps?.vision,
          reasoning: !!caps?.reasoning,
          search: !!caps?.search,
          free: !!caps?.free,
          jailbreak: !!caps?.jailbreak,
        },
        thinkingLevels: caps?.thinkingLevels ?? [],
        deprecated: deprecationFor(providerId, r.id) !== null,
        // The disabledModels KV scope is keyed by the node's storage alias,
        // which for a compatible node is the node id — the same key the
        // registered branch uses. The gate itself already hides these rows
        // from /v1/models (see models_list.go appendConnectionModels); this
        // flag is what makes them selectable and filterable in the UI.
        disabled: disabledModelIds.includes(r.id),
        testStatus: compatibleTestResults[r.id],
        latencyMs: compatibleTestLatency[r.id],
        addedAt: r.addedAt,
      }
    })
  )

  // The list the toolbar filters and both grids render. Registered providers
  // and compatible nodes now share the same rule: the full row set is
  // filtered, and a disabled row stays visible only while the operator is
  // asking to see disabled or unavailable ones.
  let toolbarRows = $derived<ModelRowView[]>(isCompatibleNode ? compatibleRowViews : registeredRows)
  let filteredRows = $derived(applyModelListFilter(toolbarRows, modelListFilter))
  // The grid iterates in the toolbar's order — a Set would silently fall
  // back to registry order and the A–Z / Z–A pick would do nothing. The
  // grid keeps its own membership rule (visible = not disabled) unless the
  // operator asked to see the unusable ones, and still iterates ModelItem
  // because its template reads isCustom and the static caps.
  let gridModels = $derived<ModelItem[]>(
    filteredRows
      .map((r) => allAvailableModels.find((m) => m.id === r.id))
      .filter(
        (m): m is ModelItem =>
          !!m &&
          (modelListFilter.status.disabled ||
            modelListFilter.status.unavailable ||
            !disabledModelIds.includes(m.id))
      )
  )
  let currentSelection = $derived(selectionState(selectedModelIds, filteredRows))
  // Which capabilities the current rows actually carry, so the chips can
  // hide the ones that would empty the list. Computed from toolbarRows —
  // the unfiltered set — so turning a chip on never makes its siblings
  // disappear mid-interaction.
  let availableCaps = $derived({
    thinking: toolbarRows.some((r) => r.caps.reasoning || r.thinkingLevels.length > 0),
    vision: toolbarRows.some((r) => r.caps.vision),
    search: toolbarRows.some((r) => r.caps.search),
    free: toolbarRows.some((r) => r.caps.free),
    jailbreak: toolbarRows.some((r) => r.caps.jailbreak),
  })
  let selectedRowsHaveCustom = $derived(
    toolbarRows.some((r) => selectedModelIds.has(r.id) && r.source !== 'registry')
  )
  // Suggested free models from the provider's public catalog (upstream parity).
  let suggestedModels = $state<SuggestedModel[]>([])
  let suggestedNotAdded = $derived(
    suggestedModels.filter(
      (m) =>
        !builtInModels.some((b) => b.id === m.id) &&
        !providerCustomModels.some((c) => c.id === m.id)
    )
  )
  let allDisabled = $derived(
    allAvailableModels.length > 0 && disabledModelIds.length >= allAvailableModels.length
  )
  let isSyncingModels = $state(false)
  let modelDeprecationCount = $state(0)

  // Capabilities + thinking levels are resolved server-side (GET /api/models/caps):
  // the catalog ships as a static bundle, but caps depend on the provider
  // registry, the capability tables and the synced models.dev catalog.
  let modelCaps = $state<Record<string, ModelCaps>>({})
  // Options for the per-provider "Thinking:" picker: compatible nodes always
  // offer auto/off/on even with no model capability metadata, and built-in
  // providers include "off" whenever at least one model can disable thinking.
  let providerThinkingLevels = $derived.by(() =>
    computeProviderThinkingOptions({
      modelThinkingLevels: toolbarRows.map((r) => r.thinkingLevels),
      isCompatibleNode,
      currentMode: thinkingLevel,
    }),
  )
  // A picked level only applies to a model that actually supports it, so the
  // displayed id and the copied id never carry a level the provider rejects
  // or a switch mode like auto/off/on.
  function resolveThinkingSuffix(modelId: string): string | null {
    return resolveProviderThinkingSuffix(thinkingLevel, modelCaps[modelId]?.thinkingLevels)
  }
  // Compatible nodes (upstream CompatibleModelsSection): rows = custom models
  // + legacy aliases, both keyed by the node row id; display = node prefix.
  let modelAliases = $state<Record<string, string>>({})
  let newCompatibleModel = $state('')
  let isAddingCompatibleModel = $state(false)
  let isImportingCompatibleModels = $state(false)
  let isImportingLiveCatalogModels = $state(false)
  let compatibleTesting = $state<Record<string, boolean>>({})
  let compatibleTestResults = $state<Record<string, ModelTestStatus>>({})
  let compatibleTestErrors = $state<Record<string, string | null>>({})
  let compatibleTestLatency = $state<Record<string, number>>({})
  let compatibleTestAllRunning = $state(false)
  let isRemovingCompatibleModels = $state(false)
  let canImportCompatible = $derived(providerConnections.some((c) => c.isActive !== 0))

  // Staging panel for "Import from /models": the fetched catalog lives here,
  // not in the active list, until the operator adds a chip. Both import
  // buttons (compatible nodes and the live-catalog providers) share it.
  let showImportPreview = $state(false)
  let isImportPreviewLoading = $state(false)
  let importPreviewModels = $state<ImportPreviewModel[]>([])
  let importPreviewSearch = $state('')
  let importPreviewActiveIds = $derived(
    buildImportPreviewActiveIds(
      compatibleRows.map((r) => r.id),
      providerCustomModels.map((c) => c.id),
      builtInModels.map((b) => b.id),
    )
  )
  let importPreviewTestStatuses = $state<Record<string, ModelTestStatus>>({})
  let importPreviewTestErrors = $state<Record<string, string | null>>({})
  let importPreviewTestLatency = $state<Record<string, number | undefined>>({})
  let isImportPreviewTesting = $state(false)

  let thinkingLevel = $state('auto')

  let copiedModelId = $state<string | null>(null)
  let modelTestStatuses = $state<Record<string, ModelTestStatus>>({})
  let modelTestErrors = $state<Record<string, string | null>>({})
  // Round-trip time of each probe, in ms. Absent means "never measured" —
  // which the latency sort reads as "put this row last", so it must stay
  // absent rather than default to 0.
  let modelTestLatency = $state<Record<string, number | undefined>>({})
  // Probe verdicts are point-in-time: a short probe can pass while a later
  // real request to the same model is refused. The verdict keeps its own
  // timestamp so a newer real failure can paint the row stale instead of green.
  let modelTestAt = $state<Record<string, number>>({})
  // Newest real-request rows (provider/model/status/timestamp) for the
  // stale overlay. Refreshed on mount/poll and after each sweep; a failed
  // read keeps the last page rather than blanking rows.
  let latestRequestDetails = $state<RequestDetailListRow[]>([])
  let activeModelTestError = $state<string | null>(null)
  let checkAllSummary = $state<CheckAllSummary | null>(null)

  let showAddCustomModelModal = $state(false)
  let editingModel = $state<CustomModelData | null>(null)
  // Per-model capability editor (the model editor): one modal, pointed at
  // whichever row's tune button was pressed.
  let showCapsEditor = $state(false)
  let capsEditorProvider = $state('')
  let capsEditorModel = $state('')

  function closeImportPreview() {
    showImportPreview = false
    importPreviewSearch = ''
    importPreviewModels = []
    importPreviewTestStatuses = {}
    importPreviewTestErrors = {}
    importPreviewTestLatency = {}
    isImportPreviewTesting = false
  }

  async function openImportPreview(freeOnly = false) {
    if (isImportPreviewLoading) return
    const active = providerConnections.find((c) => c.isActive !== 0)
    if (!active) return
    // Open first, fill second. The panel appears on the click, showing its
    // loading state, instead of the button sitting inert for the length of an
    // upstream fetch (2.6 s for a 460-model catalogue). isImportPreviewLoading
    // drives that state, and the fetch below replaces it with chips.
    isImportPreviewLoading = true
    showImportPreview = true
    try {
      const res = await api.getConnectionModels(active.id)
      const models = res.models || []
      if (models.length === 0) {
        closeImportPreview()
        alert('No models returned from /models.')
        return
      }
      const list: typeof importPreviewModels = []
      for (const m of models) {
        const modelId = typeof m === 'string' ? m : (m.id || m.name || m.model || '')
        if (!modelId) continue
        const providerFree =
          typeof m === 'object' && m !== null && 'isFree' in m && m.isFree === true
        if (freeOnly && !isFreeTierModelId(modelId) && !providerFree) continue
        let caps =
          typeof m === 'object' && m !== null && 'capabilities' in m && m.capabilities
            ? ({ ...(m.capabilities as { vision?: boolean; reasoning?: boolean; free?: boolean }) })
            : undefined
        // Qoder does not suffix free models with "-free"; its catalog carries
        // an is_free flag instead. Carry it into caps so the staged add writes
        // the flag /api/models/caps uses for the Free badge.
        if (providerFree) {
          if (caps) caps.free = true
          else caps = { free: true }
        }
        const obj = typeof m === 'object' && m !== null ? m : ({} as Record<string, unknown>)
        const ctxLen =
          typeof obj.context_length === 'number' ? obj.context_length
          : typeof obj.contextLength === 'number' ? obj.contextLength
          : undefined
        const maxOut =
          typeof obj.max_completion_tokens === 'number' ? obj.max_completion_tokens
          : typeof obj.maxOutputTokens === 'number' ? obj.maxOutputTokens
          : undefined
        list.push({
          id: modelId,
          contextWindow: ctxLen || undefined,
          maxOutput: maxOut || undefined,
          ...(caps ? { caps } : {}),
        })
      }
      list.sort((a, b) => a.id.localeCompare(b.id, undefined, { sensitivity: 'base' }))
      importPreviewModels = list
    } catch (err) {
      closeImportPreview()
      alert(err instanceof Error ? err.message : 'Failed to fetch models')
    } finally {
      isImportPreviewLoading = false
    }
  }

  // A chip add writes the same row the old import-all path wrote: the kind is
  // inferred from the id, and the endpoint-reported limits travel with it so
  // /v1/models keeps publishing them after the row outlives the panel.
  async function handlePreviewAdd(modelId: string) {
    const meta = importPreviewModels.find((m) => m.id === modelId)
    try {
      await api.saveCustomModel(customModelKeyFor(storageAlias, modelId), {
        id: modelId,
        providerAlias: storageAlias,
        type: inferModelKind(modelId),
        ...(meta?.caps ? { caps: meta.caps } : {}),
        ...(meta?.contextWindow ? { contextWindow: meta.contextWindow } : {}),
        ...(meta?.maxOutput ? { maxOutput: meta.maxOutput } : {}),
      })
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
    } catch (err) {
      alert(err instanceof Error ? err.message : 'Failed to add model')
    }
  }

  async function handlePreviewRemove(modelId: string) {
    const row = compatibleRows.find((r) => r.id === modelId)
    try {
      if (row?.source === 'legacyAlias' && row.alias) {
        await api.deleteModelAlias(row.alias)
      } else {
        await api.deleteCustomModel(customModelKeyFor(storageAlias, modelId, row?.kind))
        await pruneDeletedFromDisabled([modelId])
      }
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
    } catch (err) {
      alert(`Failed to remove model: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Bulk add for the filtered set: one request for the whole list so a refused
  // id cannot stop the ones after it, and the response names what landed. Each
  // entry carries the same caps and limits a single chip add forwards, or the
  // bulk path would store rows the rest of the gateway cannot size while the
  // one-by-one path sized them correctly.
  async function handlePreviewAddAll(modelIds: string[]) {
    if (isImportPreviewLoading || modelIds.length === 0) return
    isImportPreviewLoading = true
    try {
      const byId = new Map(importPreviewModels.map((m) => [m.id, m]))
      const out = await api.saveCustomModelsBulk({
        providerAlias: storageAlias,
        models: modelIds.map((id) => {
          const meta = byId.get(id)
          return {
            id,
            type: inferModelKind(id),
            ...(meta?.caps?.vision ? { vision: true } : {}),
            ...(meta?.caps?.reasoning ? { reasoning: true } : {}),
            ...(meta?.contextWindow ? { contextWindow: meta.contextWindow } : {}),
            ...(meta?.maxOutput ? { maxOutput: meta.maxOutput } : {}),
          }
        }),
      })
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
      if (out.skipped.length > 0) {
        alert(
          `Added ${out.added.length} of ${modelIds.length}.\n\nNot added:\n` +
            out.skipped.map((s) => `${s.id} — ${s.reason}`).join('\n'),
        )
      }
    } catch (err) {
      alert(err instanceof Error ? err.message : 'Failed to add models')
    } finally {
      isImportPreviewLoading = false
    }
  }

  // Bulk remove for the filtered set. Each id is its own row (or legacy alias),
  // so the deletes are collected and reported together rather than aborting on
  // the first failure.
  async function handlePreviewRemoveAll(modelIds: string[]) {
    if (isImportPreviewLoading || modelIds.length === 0) return
    if (!confirm(`Remove ${modelIds.length} model(s) from ${displayAlias()}? This cannot be undone.`)) return
    isImportPreviewLoading = true
    const failures: string[] = []
    try {
      for (const id of modelIds) {
        const row = compatibleRows.find((r) => r.id === id)
        try {
          if (row?.source === 'legacyAlias' && row.alias) {
            await api.deleteModelAlias(row.alias)
          } else {
            await api.deleteCustomModel(customModelKeyFor(storageAlias, id, row?.kind))
          }
        } catch (err) {
          failures.push(`${id} — ${err instanceof Error ? err.message : String(err)}`)
        }
      }
      await pruneDeletedFromDisabled(
        compatibleRows.filter((r) => r.source === 'custom' && modelIds.includes(r.id)).map((r) => r.id)
      )
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
      if (failures.length > 0) {
        alert(`Removed ${modelIds.length - failures.length} of ${modelIds.length}.\n\nNot removed:\n` + failures.join('\n'))
      }
    } finally {
      isImportPreviewLoading = false
    }
  }

  // Batch probe for the panel's selection. Bounded like Test all
  // (COMPATIBLE_TEST_CONCURRENCY): each probe is a real completion that
  // consumes account quota, so this does not fan out per selected chip.
  async function handlePreviewTestSelected(modelIds: string[]) {
    if (isImportPreviewTesting || modelIds.length === 0) return
    const pid = providerId
    isImportPreviewTesting = true
    try {
      let cursor = 0
      const workers = Array.from({ length: Math.min(COMPATIBLE_TEST_CONCURRENCY, modelIds.length) }, async () => {
        while (cursor < modelIds.length && pid === providerId) {
          await handlePreviewTest(modelIds[cursor++])
        }
      })
      await Promise.allSettled(workers)
    } finally {
      if (pid === providerId) isImportPreviewTesting = false
    }
  }

  // Same probe as the row-level Test button, but the verdict is stored in the
  // panel's own maps so it survives a chip moving between state A and B.
  async function handlePreviewTest(modelId: string) {
    if (importPreviewTestStatuses[modelId] === 'testing') return
    const pid = providerId
    importPreviewTestStatuses[modelId] = 'testing'
    importPreviewTestErrors[modelId] = null
    try {
      const res = await api.testModel(`${storageAlias}/${modelId}`)
      if (pid !== providerId) return
      if (res.latencyMs !== undefined) importPreviewTestLatency[modelId] = res.latencyMs
      const verdict = parseModelTestVerdict(res)
      importPreviewTestStatuses[modelId] = verdict.status
      importPreviewTestErrors[modelId] = verdict.error
    } catch (err) {
      if (pid !== providerId) return
      importPreviewTestStatuses[modelId] = 'error'
      importPreviewTestErrors[modelId] = err instanceof Error ? err.message : 'Model test failed'
    }
  }

  // After an edit the pinned fields outrank detection, so the row's capability
  // chips are now stale. One read of the provider's capability map refreshes
  // every row on this view, which is cheaper than a per-model endpoint and is
  // the same call the initial load makes.
  async function refreshModelCaps(provider: string) {
    if (!provider) return
    try {
      const data = await api.getModelCaps(provider)
      const next = data?.caps || {}
      // Only overlay entries the server returned; a model absent from the map
      // keeps its previous chips rather than blinking to all-false.
      modelCaps = { ...modelCaps, ...next }
    } catch {
      // A failed refresh leaves the last known chips in place. The edit itself
      // already succeeded, so a stale icon is better than an error state.
    }
  }

  async function handleThinkingChange(event: Event) {
    const select = event.target as HTMLSelectElement
    const prevLevel = thinkingLevel
    const prevThinking = providerThinking
    const val = select.value
    thinkingLevel = val
    const updated = { ...providerThinking }
    if (val && val !== 'auto') {
      updated[providerId] = { mode: val }
    } else {
      delete updated[providerId]
    }
    try {
      await api.updateSettings({ providerThinking: updated })
      providerThinking = updated
    } catch (err) {
      thinkingLevel = prevLevel
      providerThinking = prevThinking
      console.error('Error saving provider thinking:', err)
    }
  }
  async function loadModels() {
    const pid = providerId
    try {
      const [modelsData, aliasesData, capsData, settingsData] = await Promise.all([
        fetchProviderModelsData(providerId, storageAlias),
        api.getModelAliases().catch(() => ({ aliases: {} as Record<string, string> })),
        PROVIDER_CATALOG_MAP.has(providerId) || PROVIDER_CATALOG_MAP.has(storageAlias) || isCompatibleNode
          ? api.getModelCaps(providerId).catch(() => ({ caps: {} as Record<string, ModelCaps> }))
          : Promise.resolve({ caps: {} as Record<string, ModelCaps> }),
        api.getSettings().catch((): Record<string, unknown> => ({})),
      ])
      if (pid !== providerId) return
      const capsById = capsData?.caps || {}
      let capsMerged = capsById
      if (storageAlias && storageAlias !== providerId) {
        const aliasCaps = await api
          .getModelCaps(storageAlias)
          .catch(() => ({ caps: {} as Record<string, ModelCaps> }))
        if (pid !== providerId) return
        const aliasMap = aliasCaps?.caps || {}
        for (const [id, entry] of Object.entries(aliasMap)) {
          if (!capsMerged[id]) capsMerged[id] = entry
        }
      }
      customModels = modelsData.customModels
      disabledModelIds = modelsData.disabledModelIds
      modelAliases = aliasesData?.aliases || {}
      modelCaps = capsMerged

      const thinkingMap = (settingsData as any)?.providerThinking || {}
      providerThinking = thinkingMap
      thinkingLevel = thinkingMap[providerId]?.mode || 'auto'

      if (modelsFetcher?.url && modelsFetcher?.type) {
        fetchSuggestedModels(modelsFetcher).then((list) => {
          suggestedModels = list
        })
      } else {
        suggestedModels = []
      }
    } catch (err) {
      console.error('Failed to load provider models:', err)
    }
  }

  $effect(() => {
    const pid = providerId
    if (!pid) return
    untrack(() => {
      if (lastLoadedProviderId !== pid) {
        lastLoadedProviderId = pid
        suggestedModels = []
        thinkingLevel = 'auto'
      }
      void loadModels()
    })
  })

  // Model actions
  function copyModelId(modelId: string) {
    const level = resolveThinkingSuffix(modelId)
    const full = `${displayAlias()}/${modelId}${level ? `(${level})` : ''}`
    copyToClipboard(full)
    copiedModelId = modelId
    setTimeout(() => (copiedModelId = null), 2000)
  }

  // Newest real-request rows for the stale overlay. One bounded page,
  // newest-first as the endpoint returns it; matching is exact provider+model.
  async function refreshLatestRequestDetails() {
    const pid = providerId
    try {
      const res = await api.getRequestDetails(100, 0)
      if (pid !== providerId) return
      if (Array.isArray(res?.details)) latestRequestDetails = res.details
    } catch {
      // Keep the last page: a failed poll must not blank a stale chip that
      // was already true, nor paint one that was not.
    }
  }

  async function testModel(modelId: string, silent = false) {
    // Probes take seconds; if the panel switches provider mid-flight the
    // verdict belongs to the old provider and must not be written here.
    const pid = providerId
    modelTestStatuses[modelId] = 'testing'
    modelTestErrors[modelId] = null
    if (!silent) activeModelTestError = null
    try {
      const res = await api.testModel(`${storageAlias}/${modelId}`)
      if (pid !== providerId) return
      const verdict = parseModelTestVerdict(res)
      modelTestStatuses[modelId] = verdict.status
      modelTestErrors[modelId] = verdict.error
      modelTestAt[modelId] = Date.now()
      // The round trip is what the latency sort orders by, so it is kept
      // next to the verdict it came from. A failed probe still reports a
      // latency (the request completed, the model refused), and that number
      // is worth having; a thrown request has none, so the previous
      // measurement is cleared rather than left stale.
      modelTestLatency[modelId] = res.latencyMs
      if (!silent && verdict.error) {
        activeModelTestError = `${modelId}: ${verdict.error}`
      }
    } catch (err) {
      if (pid !== providerId) return
      modelTestStatuses[modelId] = 'error'
      modelTestLatency[modelId] = undefined
      modelTestAt[modelId] = Date.now()
      const msg = err instanceof Error ? err.message : 'Model test failed'
      modelTestErrors[modelId] = msg
      if (!silent) activeModelTestError = `${modelId}: ${msg}`
    }
  }

  async function handleDisableModel(modelId: string) {
    const updated = Array.from(new Set([...disabledModelIds, modelId]))
    disabledModelIds = updated
    try {
      await api.saveDisabledModels(storageAlias, updated)
    } catch (err) {
      console.error('Failed to disable model:', err)
    }
  }

  // The delete endpoint parks the id in disabledModels; drop it so a deleted
  // custom model does not show under "Disabled models".
  async function pruneDeletedFromDisabled(deletedIds: string[]) {
    const fresh = await fetchProviderModelsData(providerId, storageAlias)
    customModels = fresh.customModels
    const kept = pruneDisabledAfterDelete(
      fresh.disabledModelIds,
      deletedIds,
      builtInModels.map((m) => m.id)
    )
    disabledModelIds = kept
    if (kept.length !== fresh.disabledModelIds.length) await api.saveDisabledModels(storageAlias, kept)
  }

  async function handleEnableModel(modelId: string) {
    const updated = disabledModelIds.filter((id) => id !== modelId)
    disabledModelIds = updated
    try {
      await api.saveDisabledModels(storageAlias, updated)
    } catch (err) {
      console.error('Failed to enable model:', err)
    }
  }

  async function handleToggleAllModels() {
    if (allDisabled) {
      disabledModelIds = []
      try {
        await api.saveDisabledModels(storageAlias, [])
      } catch (err) {
        console.error('Failed to enable all models:', err)
      }
    } else {
      if (!confirm(`Disable all ${allAvailableModels.length} model(s)?`)) return
      const updated = allAvailableModels.map((m) => m.id)
      disabledModelIds = updated
      try {
        await api.saveDisabledModels(storageAlias, updated)
      } catch (err) {
        console.error('Failed to disable all models:', err)
      }
    }
  }

  // Custom Model & Node handlers
  async function submitAddCustomModel(
    modelId: string,
    caps?: { vision?: boolean; reasoning?: boolean; jailbreak?: boolean },
    limits?: { contextWindow?: number; maxOutput?: number },
    modelType?: CustomModelType,
    extraBody?: Record<string, unknown>,
  ) {
    // The modal picks the kind; the id is only consulted for a caller that adds
    // a model without going through it.
    const kind = modelType ?? inferModelKind(modelId)
    try {
      if (editingModel) {
        const stored = editingModel
        const renamed = modelId !== stored.id
        if (renamed && customModels.some((c) => c.id === modelId && (c.type || 'llm') === (stored.type || 'llm'))) {
          alert(`A custom model "${modelId}" already exists`)
          return
        }
        // A rename is save-new then delete-old: the key embeds the id.
        await api.saveCustomModel(
          customModelKeyFor(storageAlias, modelId, stored.type),
          buildEditedRow({ ...stored, id: modelId }, {
            caps: { vision: false, reasoning: false, jailbreak: false, ...caps },
            contextWindow: limits?.contextWindow ?? 0,
            maxOutput: limits?.maxOutput ?? 0,
            extraBody,
          }),
        )
        if (renamed) {
          await api.deleteCustomModel(customModelKeyFor(storageAlias, stored.id, stored.type))
          await pruneDeletedFromDisabled([stored.id])
        }
      } else await api.saveCustomModel(customModelKeyFor(storageAlias, modelId, kind), {
        id: modelId,
        providerAlias: storageAlias,
        type: kind,
        ...(kind !== 'llm' ? {} : caps ? { caps } : {}),
        ...(limits?.contextWindow ? { contextWindow: limits.contextWindow } : {}),
        ...(limits?.maxOutput ? { maxOutput: limits.maxOutput } : {}),
        ...(extraBody ? { extraBody } : {}),
      })
      showAddCustomModelModal = false
      editingModel = null
      const modelsData = await fetchProviderModelsData(providerId, storageAlias)
      customModels = modelsData.customModels
      notifyCustomModelsChanged()
    } catch (err) {
      alert(`Failed to save custom model: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  /**
   * A bulk paste writes rows the panel's own list has to show, so the reload is
   * the same one a single add does — the modal cannot do it, because the model
   * list belongs to this view.
   */
  async function handleBulkModelsSaved() {
    try {
      const modelsData = await fetchProviderModelsData(providerId, storageAlias)
      customModels = modelsData.customModels
      notifyCustomModelsChanged()
    } catch (err) {
      alert(`Models were saved but the list could not be reloaded: ${err instanceof Error ? err.message : String(err)}`)
    }
  }


  async function refreshCompatibleModels() {
    try {
      const [modelsData, aliasesData] = await Promise.all([
        fetchProviderModelsData(providerId, storageAlias),
        api.getModelAliases().catch(() => ({ aliases: {} })),
      ])
      customModels = modelsData.customModels
      modelAliases = aliasesData?.aliases || {}
    } catch (err) {
      console.error('Failed to refresh compatible models:', err)
    }
  }

  // The Model ID field above is where an operator actually pastes a provider's model
  // list, so it takes one id or a whole list. Splitting happens on the same separators
  // the Add Model dialog uses (spaces, commas, semicolons, newlines), because "paste
  // three ids and get one model whose id contains the spaces" is what this field did
  // before — a row nothing can address without reproducing them exactly.
  let newCompatibleModelsPlan = $derived(parseModelIds(newCompatibleModel, storageAlias))

  async function handleAddCompatibleModel() {
    const plan = parseModelIds(newCompatibleModel.trim(), storageAlias)
    if (plan.ids.length === 0 || isAddingCompatibleModel) return
    if (plan.ids.length === 1) {
      await addOneCompatibleModel(plan.ids[0])
      return
    }
    isAddingCompatibleModel = true
    try {
      // One request for the list, so a refused line cannot stop the ones after it, and
      // the response says which lines landed instead of leaving it to the refresh.
      const out = await api.saveCustomModelsBulk({
        providerAlias: storageAlias,
        models: plan.ids.map((id) => ({ id, type: inferModelKind(id) })),
      })
      newCompatibleModel = ''
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
      if (out.skipped.length > 0) {
        alert(
          `Added ${out.added.length} of ${plan.ids.length}.\n\nNot added:\n` +
            out.skipped.map((skip) => `${skip.id} — ${skip.reason}`).join('\n'),
        )
      }
    } catch (err) {
      alert(err instanceof Error ? err.message : 'Failed to add models')
      console.error('Error adding models:', err)
    } finally {
      isAddingCompatibleModel = false
    }
  }

  async function addOneCompatibleModel(modelId: string) {
    if (compatibleRows.some((r) => r.id === modelId)) {
      alert('Model already exists for this provider.')
      return
    }
    isAddingCompatibleModel = true
    try {
      await api.saveCustomModel(customModelKeyFor(storageAlias, modelId), {
        id: modelId,
        providerAlias: storageAlias,
        type: inferModelKind(modelId),
      })
      newCompatibleModel = ''
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
    } catch (err) {
      // A refusal (the id cannot be an address, or it already means something else) has
      // to reach the user, like the other import paths on this page.
      alert(err instanceof Error ? err.message : 'Failed to add model')
      console.error('Error adding model:', err)
    } finally {
      isAddingCompatibleModel = false
    }
  }

  async function handleDeleteCompatibleModel(row: { id: string; source: string; alias?: string; kind?: string }) {
    try {
      if (row.source === 'custom') {
        await api.deleteCustomModel(customModelKeyFor(storageAlias, row.id, row.kind))
      } else if (row.source === 'legacyAlias' && row.alias) {
        await api.deleteModelAlias(row.alias)
      }
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
    } catch (err) {
      console.error('Error deleting model:', err)
    }
  }

  async function handleTestCompatibleModel(modelId: string) {
    if (compatibleTesting[modelId]) return
    compatibleTesting[modelId] = true
    compatibleTestErrors[modelId] = null
    try {
      const res = await api.testModel(`${storageAlias}/${modelId}`)
      // Kept absent when the server reports nothing, so the latency sort
      // treats it as unmeasured rather than as the fastest model on the list.
      if (res.latencyMs !== undefined) compatibleTestLatency[modelId] = res.latencyMs
      const verdict = parseModelTestVerdict(res)
      compatibleTestResults[modelId] = verdict.status
      compatibleTestErrors[modelId] = verdict.error
    } catch (err) {
      compatibleTestResults[modelId] = 'error'
      compatibleTestErrors[modelId] = err instanceof Error ? err.message : 'Model test failed'
    } finally {
      compatibleTesting[modelId] = false
    }
  }

  // Bulk removal for a node whose list came from an import. The single-row
  // delete beside each model is the same operation repeated, so this only adds
  // the one-request path; the rows it removes are exactly the ones the import
  // wrote (custom models + the aliases pointing at them), never the catalog.
  async function handleRemoveAllCompatibleModels() {
    if (isRemovingCompatibleModels || compatibleTestAllRunning) return
    const total = compatibleRows.length
    if (total === 0) return
    if (
      !confirm(
        `Remove all ${total} model(s) from ${displayAlias()}? Imported models and any aliases pointing at them are deleted. Models that ship with the build stay. This cannot be undone.`
      )
    )
      return
    isRemovingCompatibleModels = true
    try {
      const res = await api.deleteProviderModels(storageAlias)
      compatibleTestResults = {}
      compatibleTestErrors = {}
      compatibleTestLatency = {}
      await refreshCompatibleModels()
      notifyCustomModelsChanged()
      if (!res || res.count === 0) {
        alert('Nothing was removed: this node has no imported models of its own.')
      }
    } catch (err) {
      alert(`Remove failed: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isRemovingCompatibleModels = false
    }
  }

  // Each probe is a real completion that consumes account quota, so Test all
  // runs at most 2 at once; a lower ceiling than the registry sweep's 6.
  const COMPATIBLE_TEST_CONCURRENCY = 2

  // Bounded pool: see COMPATIBLE_TEST_CONCURRENCY above. Guarded the way
  // runModelSweep is: a run that outlives its panel stops writing, because
  // storageAlias may already belong to the next provider by then.
  async function handleTestAllCompatibleModels() {
    if (compatibleTestAllRunning) return
    const pid = providerId
    // A probe is a chat request, so only chat rows are probed: a TTS or video
    // model answers one with an error, and reporting that as a dead model would
    // be a false failure for a model that works on its own lane.
    const ids = compatibleRows.filter((r) => isChatModel({ type: r.kind })).map((r) => r.id)
    if (ids.length === 0) return
    compatibleTestAllRunning = true
    compatibleTestResults = {}
    compatibleTestErrors = {}
    compatibleTestLatency = {}
    try {
      let cursor = 0
      const workers = Array.from({ length: Math.min(COMPATIBLE_TEST_CONCURRENCY, ids.length) }, async () => {
        while (cursor < ids.length && pid === providerId) {
          await handleTestCompatibleModel(ids[cursor++])
        }
      })
      await Promise.allSettled(workers)
    } finally {
      if (pid === providerId) compatibleTestAllRunning = false
    }
  }

  let compatibleTestSummary = $derived(formatCheckAllSummary(compatibleTestResults))

  function copyCompatibleModel(modelId: string) {
    const level = resolveThinkingSuffix(modelId)
    copyToClipboard(`${displayAlias()}/${modelId}${level ? `(${level})` : ''}`)
    copiedModelId = modelId
    setTimeout(() => (copiedModelId = null), 2000)
  }

  // Mirrors providers.IsFreeTierModel (internal/providers/registry_models.go).
  function isFreeTierModelId(id: string): boolean {
    return id.endsWith(':free') || id.endsWith('/free') || id.endsWith('-free')
  }

  // The old import-all wrote every /models row at once; the panel stages them
  // instead, so the operator filters and picks. "Import free only" keeps its
  // meaning as the same fetch pre-filtered to free-tier ids.
  async function handleImportCompatibleModels(freeOnly = false) {
    if (isImportingCompatibleModels) return
    const active = providerConnections.find((c) => c.isActive !== 0)
    if (!active) return
    isImportingCompatibleModels = true
    try {
      await openImportPreview(freeOnly)
    } finally {
      isImportingCompatibleModels = false
    }
  }



  // Live-catalog providers stage through the same panel: fetch first, add per
  // chip. The per-model metadata (caps, context window, max output) travels
  // with the add so a row keeps the limits the endpoint declared.
  async function handleImportLiveCatalogModels() {
    if (isImportingLiveCatalogModels) return
    const active = providerConnections.find((c) => c.isActive !== 0)
    if (!active) {
      alert('Add an active connection first to fetch models.')
      return
    }
    isImportingLiveCatalogModels = true
    try {
      await openImportPreview(false)
    } finally {
      isImportingLiveCatalogModels = false
    }
  }

  // --- Feature: check latest models / accessibility / prune unusable ----------

  let latestModels = $state<Array<{ id: string; name?: string }>>([])
  let isCheckingLatest = $state(false)
  let latestError = $state<string | null>(null)
  let isCheckingAll = $state(false)
  let checkAllProgress = $state({ done: 0, total: 0 })

  // ConnectionsView renders this panel without a {#key providerId}, so the
  // instance survives a provider switch. Everything computed for the old
  // provider is dropped before the new provider's DOM commits — otherwise the
  // stale "new models" list stays clickable and Add would save a model from
  // provider A into provider B's store.
  $effect.pre(() => {
    if (!providerId) return
    latestModels = []
    latestError = null
    isCheckingLatest = false
    isCheckingAll = false
    checkAllProgress = { done: 0, total: 0 }
    modelTestStatuses = {}
    modelTestErrors = {}
    modelTestAt = {}
    latestRequestDetails = []
    checkAllSummary = null
    activeModelTestError = null
    // The compatible-model probes share this panel's lifetime too: without
    // these, a provider switch shows the previous provider's verdicts and
    // latencies against the new provider's model list.
    compatibleTesting = {}
    compatibleTestResults = {}
    compatibleTestErrors = {}
    compatibleTestLatency = {}
    compatibleTestAllRunning = false
    // The staging panel holds the previous provider's fetched catalog; on a
    // switch it would list ids the new node does not serve. Reset the fields
    // directly: calling closeImportPreview() here would read showImportPreview
    // inside this effect, making the effect depend on it and re-run the moment
    // the panel opens — closing it immediately after openImportPreview sets it.
    showImportPreview = false
    importPreviewSearch = ''
    importPreviewModels = []
    importPreviewTestStatuses = {}
    importPreviewTestErrors = {}
    importPreviewTestLatency = {}
    isImportPreviewTesting = false
    // The toolbar's filter and selection describe the previous provider's
    // rows; carrying them over would select ids that do not exist here and
    // hide the new provider's models behind a stale chip set.
    modelListFilter = { ...EMPTY_MODEL_LIST_FILTER }
    selectedModelIds = new Set()
  })

  // Providers whose /models the backend can enumerate
  // (internal/providers.modelsListURL + compatible nodes + live-catalog
  // providers). Kept in sync so the button only renders where it can work.
  const ModelsListURLs = new Set([
    'tokenharbor',
    'sumopod',
    'helbi',
    'dahl',
    'atria',
    'agnes',
    'bai',
    'muse',
    // Command Code's Provider API publishes its whole catalogue — free tiers
    // included — on the standard OpenAI /v1/models shape. Its registry
    // catalog is a 22-model snapshot, so this is the only path that surfaces
    // models added after it (reflection/beam:free, minimax/minimax-m3.1-flash).
    'commandcode',
    // Five more keyless catalogues, each probed live at 200 with no
    // Authorization header. vercel-ai-gateway and chutes ship no static
    // catalog at all, so this is the only surface that can list a model for
    // either; nvidia and ollama carry 11 and 8 static rows against 84 and 23
    // live ones; openrouter already had a free-tier fetcher but no backend
    // entry, so its button never rendered.
    'vercel-ai-gateway',
    'chutes',
    'nvidia',
    'ollama',
    'openrouter',
  ])

  // canListLiveModels mirrors the backend's list of providers with a live
  // catalogue (HandleGetConnectionModels): a button that cannot work should
  // not render.
  let canListLiveModels = $derived(
    providerId.startsWith('openai-compatible-') ||
      isCompatibleNode ||
      ['antigravity', 'gemini-cli', 'cline', 'clinepass', 'qoder', 'qoder-cn', 'qoder-team', 'zed', 'claude', 'anthropic'].includes(providerId) ||
      ModelsListURLs.has(providerId)
  )

  async function handleCheckLatestModels() {
    if (isCheckingLatest) return
    // Captured up front: a provider switch mid-fetch invalidates the response.
    const pid = providerId
    const active = providerConnections.find((c) => c.isActive !== 0)
    if (!active) {
      alert('Add an active connection first to fetch models.')
      return
    }
    isCheckingLatest = true
    latestError = null
    latestModels = []
    try {
      const res = await api.getConnectionModels(active.id)
      if (pid !== providerId) return
      const known = new Set<string>([
        ...builtInModels.map((m) => m.id),
        ...providerCustomModels.map((m) => m.id),
      ])
      for (const m of res.models || []) {
        const item = typeof m === 'string'
          ? { id: m }
          : { id: (m.id || m.model || m.name || '') as string, name: (m.name || '') as string | undefined }
        if (!item.id || known.has(item.id)) continue
        latestModels.push(item)
      }
      latestModels.sort((a, b) => a.id.localeCompare(b.id))
      if (latestModels.length === 0) {
        latestError = 'Catalog is up to date — no new models found.'
      }
    } catch (err) {
      if (pid !== providerId) return
      latestError = err instanceof Error ? err.message : 'Failed to fetch models'
    } finally {
      if (pid === providerId) isCheckingLatest = false
    }
  }

  async function handleAddLatestModel(id: string, name?: string) {
    try {
      await api.saveCustomModel(customModelKeyFor(storageAlias, id), {
        id,
        providerAlias: storageAlias,
        type: inferModelKind(id),
        ...(name ? { name } : {}),
      })
      latestModels = latestModels.filter((m) => m.id !== id)
      const modelsData = await fetchProviderModelsData(providerId, storageAlias)
      customModels = modelsData.customModels
      notifyCustomModelsChanged()
    } catch (err) {
      alert(`Failed to add model: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Bounded concurrency pool: each probe is a real chat completion that can
  // take seconds, so running all of them at once would hammer the provider and
  // the browser (a ~30-model provider fires 30 simultaneous fetches).
  const TEST_CONCURRENCY = 6

  // Latest real-request outcome for one row, or null. Provider matching
  // tries the canonical provider id first (what resolveModel logs), then
  // the storage alias for node-prefix rows — both exact, never fuzzy.
  function liveOutcomeFor(modelId: string) {
    const byCanonical = latestLiveRequestOutcome(latestRequestDetails, providerId, modelId)
    if (byCanonical) return byCanonical
    return latestLiveRequestOutcome(latestRequestDetails, storageAlias, modelId)
  }

  function isRowProbeStale(modelId: string): boolean {
    return isProbeStale(liveOutcomeFor(modelId), modelTestAt[modelId])
  }

  // Runs ids through the bounded pool, then publishes the sweep summary. A
  // run that outlives its provider panel publishes nothing: the verdicts it
  // produced belong to a provider this panel no longer shows.
  async function runModelSweep(ids: string[]) {
    const pid = providerId
    isCheckingAll = true
    checkAllProgress = { done: 0, total: ids.length }
    try {
      let cursor = 0
      const workers = Array.from({ length: Math.min(TEST_CONCURRENCY, ids.length) }, async () => {
        while (cursor < ids.length && pid === providerId) {
          const i = cursor++
          await testModel(ids[i], true)
          if (pid !== providerId) return
          checkAllProgress = { ...checkAllProgress, done: checkAllProgress.done + 1 }
        }
      })
      await Promise.allSettled(workers)
      if (pid !== providerId) return
      const summary = formatCheckAllSummary(modelTestStatuses)
      checkAllSummary = summary
      activeModelTestError = summary.message
      void refreshLatestRequestDetails()
    } finally {
      if (pid === providerId) isCheckingAll = false
    }
  }

  async function handleCheckAllModels() {
    if (isCheckingAll) return
    // Reset previous verdicts so the run is not confused with stale ones.
    // Only the full sweep clears them — a retry must keep the passed and
    // failed verdicts it is not re-testing.
    modelTestStatuses = {}
    modelTestErrors = {}
    modelTestAt = {}
    checkAllSummary = null
    // visibleModels, not allAvailableModels: the table below renders exactly
    // this list, so probing a disabled model produced a verdict no row could
    // show and spent an upstream request on a model the operator switched off.
    await runModelSweep(visibleModels.map((m) => m.id))
  }

  // A blocked model was never asked anything, so re-testing only those is
  // cheap. It reuses the same bounded pool: a serial loop would leave the
  // button looking hung for as long as the cooldown, which is exactly the
  // wait the operator is sitting through.
  async function handleRetryBlockedModels() {
    if (isCheckingAll) return
    const blockedIds = getBlockedModelIds(modelTestStatuses)
    if (blockedIds.length === 0) return
    await runModelSweep(blockedIds)
  }

  // ── Batch actions over the toolbar selection ──
  // Every handler re-reads the selection at call time and guards on the
  // provider captured up front: a switch mid-batch must not write the old
  // provider's ids into the new one's store.

  function toggleModelSelected(modelId: string) {
    const next = new Set(selectedModelIds)
    if (next.has(modelId)) next.delete(modelId)
    else next.add(modelId)
    selectedModelIds = next
  }

  function handleToolbarToggleAll() {
    const next = toggleSelectAllModels(selectedModelIds, filteredRows, !currentSelection.allSelected)
    selectedModelIds = next
  }

  function handleToolbarClearSelection() {
    selectedModelIds = new Set()
  }

  // Compatible nodes probe at concurrency 2 (each probe is a real
  // completion that spends account quota), so the batch reuses that
  // ceiling rather than the registry sweep's 6.
  async function handleTestSelectedCompatibleModels() {
    if (compatibleTestAllRunning) return
    const pid = providerId
    const ids = selectedVisibleIds(selectedModelIds, filteredRows)
    if (ids.length === 0) return
    compatibleTestAllRunning = true
    try {
      let cursor = 0
      const workers = Array.from({ length: Math.min(COMPATIBLE_TEST_CONCURRENCY, ids.length) }, async () => {
        while (cursor < ids.length && pid === providerId) {
          await handleTestCompatibleModel(ids[cursor++])
        }
      })
      await Promise.allSettled(workers)
    } finally {
      if (pid === providerId) compatibleTestAllRunning = false
    }
  }

  // Test selected reuses the same bounded sweep as Check All, so the
  // concurrency ceiling and the pid guard are the ones already reviewed.
  async function handleTestSelectedModels() {
    if (isCheckingAll) return
    const ids = selectedVisibleIds(selectedModelIds, filteredRows)
    if (ids.length === 0) return
    await runModelSweep(ids)
  }

  async function handleDisableSelectedModels() {
    const pid = providerId
    const ids = selectedVisibleIds(selectedModelIds, filteredRows)
    if (ids.length === 0) return
    if (!confirm(`Disable ${ids.length} selected model(s)? They stop appearing in this provider's model list.`)) return
    const updated = Array.from(new Set([...disabledModelIds, ...ids]))
    disabledModelIds = updated
    try {
      await api.saveDisabledModels(storageAlias, updated)
    } catch (err) {
      console.error('Failed to disable selected models:', err)
      if (pid === providerId) {
        const modelsData = await fetchProviderModelsData(providerId, storageAlias)
        disabledModelIds = modelsData.disabledModelIds
      }
    }
  }

  async function handleEnableSelectedModels() {
    const pid = providerId
    const ids = new Set(selectedVisibleIds(selectedModelIds, filteredRows))
    if (ids.size === 0) return
    const updated = disabledModelIds.filter((id) => !ids.has(id))
    disabledModelIds = updated
    try {
      await api.saveDisabledModels(storageAlias, updated)
    } catch (err) {
      console.error('Failed to enable selected models:', err)
      if (pid === providerId) {
        const modelsData = await fetchProviderModelsData(providerId, storageAlias)
        disabledModelIds = modelsData.disabledModelIds
      }
    }
  }

  /**
   * Disables every model whose last probe failed or whose account is in
   * cooldown, in one request.
   *
   * The verdicts are already on screen from the sweep that produced them, so
   * this sends only the failures — the server merges them into the stored
   * list, which is what keeps two open tabs from disabling each other's
   * models. "Blocked" counts as dead here: the account is parked and the model
   * cannot serve until the cooldown lifts, which is the same operator-visible
   * outcome as a failure. A model that was never probed is not included —
   * nobody has evidence about it.
   */
  async function handleAutoDisableDeadModels() {
    const pid = providerId
    const deadIds = isCompatibleNode
      ? compatibleRows
          .filter((r) => {
            const s = compatibleTestResults[r.id]
            return s === 'error' || s === 'blocked'
          })
          .map((r) => r.id)
      : allAvailableModels
          .filter((m) => {
            const s = modelTestStatuses[m.id]
            return s === 'error' || s === 'blocked'
          })
          .map((m) => m.id)
    if (deadIds.length === 0) {
      alert('No dead models — every model that was probed either passed or has not been tested yet.')
      return
    }
    const preview = await api
      .autoDisableModels(storageAlias, deadIds, true)
      .catch(() => null)
    const alreadyOff = preview?.alreadyDisabled.length ?? 0
    const willDisable = preview?.disabled.length ?? deadIds.length
    const parts = [`Disable ${willDisable} dead model(s)?`]
    if (alreadyOff > 0) parts.push(`${alreadyOff} already disabled.`)
    parts.push('They stop appearing in /v1/models and every model picker, and leave the combos they were in.')
    if (!confirm(parts.join(' '))) return

    try {
      const res = await api.autoDisableModels(storageAlias, deadIds)
      if (pid !== providerId) return
      const modelsData = await fetchProviderModelsData(providerId, storageAlias)
      disabledModelIds = modelsData.disabledModelIds
      customModels = modelsData.customModels
      notifyCustomModelsChanged()
      selectedModelIds = new Set()
      const summary = [`${res.disabled.length} disabled`]
      if (res.alreadyDisabled.length > 0) summary.push(`${res.alreadyDisabled.length} already off`)
      alert(`${summary.join(', ')}.`)
    } catch (err) {
      alert(`Auto-disable failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  /**
   * Delete selected: custom models are removed from the store, registry
   * models are static and get disabled instead (the existing single-row
   * rule), and compatible legacy aliases lose their alias. One confirm for
   * the whole batch — the per-row confirm would be N dialogs.
   */
  async function handleDeleteSelectedModels() {
    if (isCheckingAll) return
    const pid = providerId
    const rows = filteredRows.filter((r) => selectedModelIds.has(r.id))
    if (rows.length === 0) return
    const customCount = rows.filter((r) => r.source !== 'registry').length
    const registryCount = rows.length - customCount
    const parts = [`Delete ${rows.length} selected model(s)?`]
    if (customCount > 0) parts.push(`${customCount} custom/imported model(s) are removed permanently.`)
    if (registryCount > 0) parts.push(`${registryCount} registry model(s) cannot be deleted and will be disabled instead.`)
    if (!confirm(parts.join(' '))) return

    let deleted = 0
    const deletedIds: string[] = []
    let disabledOnly = 0
    const failures: string[] = []
    for (const row of rows) {
      try {
        if (row.source === 'registry') {
          await handleDisableModel(row.id)
          disabledOnly++
        } else if (row.source === 'legacyAlias') {
          const match = compatibleRows.find((r) => r.id === row.id)
          if (match?.alias) await api.deleteModelAlias(match.alias)
          else await api.deleteCustomModel(customModelKeyFor(storageAlias, row.id, match?.kind))
          deleted++
          deletedIds.push(row.id)
        } else {
          const stored =
            compatibleRows.find((r) => r.id === row.id)?.kind ??
            providerCustomModels.find((m) => m.id === row.id)?.type
          await api.deleteCustomModel(customModelKeyFor(storageAlias, row.id, stored))
          deleted++
          deletedIds.push(row.id)
        }
      } catch (err) {
        failures.push(`${row.id}: ${err instanceof Error ? err.message : String(err)}`)
      }
    }
    if (pid !== providerId) return
    await pruneDeletedFromDisabled(deletedIds).catch((err) => console.error('prune disabled failed:', err))
    if (pid !== providerId) return
    notifyCustomModelsChanged()
    selectedModelIds = new Set()
    const summary = [`${deleted} deleted`]
    if (disabledOnly > 0) summary.push(`${disabledOnly} disabled`)
    if (failures.length > 0) summary.push(`${failures.length} failed`)
    alert(`${summary.join(', ')}.${failures.length > 0 ? `\n\n${failures.join('\n')}` : ''}`)
  }

  // Delete is only real for custom models; registry models are static, so an
  // unusable built-in model is disabled instead (the existing disable path).
  async function handleDeleteModel(modelId: string) {
    const custom = providerCustomModels.find((m) => m.id === modelId)
    if (custom) {
      if (!confirm(`Delete custom model "${modelId}"?`)) return
      try {
        await api.deleteCustomModel(customModelKeyFor(storageAlias, modelId, custom.type))
        await pruneDeletedFromDisabled([modelId])
        notifyCustomModelsChanged()
      } catch (err) {
        alert(`Failed to delete model: ${err instanceof Error ? err.message : String(err)}`)
      }
      return
    }
    await handleDisableModel(modelId)
  }

  // Deprecated models of this provider, so the section can say how many of
  // the listed models are dead upstream instead of leaving the operator to
  // count the badges.
  async function reloadDeprecations() {
    const pid = providerId
    const deps = await loadDeprecations()
    if (pid !== providerId) return
    modelDeprecationCount = Object.values(deps).filter(
      (d) => d.provider === providerId && visibleModels.some((m) => m.id === d.model)
    ).length
  }

  /**
   * Re-reads the provider's live catalogue and clears the badge from any model
   * it still serves. Only revival is decided here: a model missing from the
   * catalogue is not badged on that evidence, because catalogues are routinely
   * partial and a healthy model would be blacklisted with it.
   */
  async function handleSyncModelDeprecations() {
    if (isSyncingModels) return
    const pid = providerId
    isSyncingModels = true
    try {
      const res = await api.syncProviderModels(providerId)
      if (pid !== providerId) return
      await refreshDeprecations()
      if (res.revived > 0) {
        await reloadDeprecations()
        alert(`Sync complete — ${res.revived} model(s) are serving again and no longer marked Deprecated.`)
      } else {
        await reloadDeprecations()
        alert('Sync complete. Models the provider no longer serves stay marked until a live request confirms they are gone.')
      }
    } catch (err) {
      alert(`Model sync failed: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      if (pid === providerId) isSyncingModels = false
    }
  }

  $effect(() => {
    const unsubscribe = subscribeDeprecations(reloadDeprecations)
    void reloadDeprecations()
    return unsubscribe
  })
</script>

  <!-- 4. Models Card: compatible nodes use upstream CompatibleModelsSection layout -->
  {#if isCompatibleNode}
  <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
    <div class="flex flex-col gap-4">
      <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div class="flex flex-wrap items-center gap-3">
          <h2 class="text-lg font-semibold">Available Models</h2>
          {#if providerThinkingLevels}
            <select
              aria-label="Provider thinking mode"
              title="Sets per-provider thinking override for requests routed to this provider"
              value={thinkingLevel}
              onchange={handleThinkingChange}
              class="rounded-md border border-border bg-background px-2 py-1 text-xs focus:border-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30 cursor-pointer"
            >
              {#each providerThinkingLevels as opt (opt)}
                <option value={opt}>Thinking: {formatThinkingOptionLabel(opt)}</option>
              {/each}
            </select>
          {/if}
        </div>
      </div>
      <p class="text-sm text-text-muted">
        Add {isAnthropicCompatibleNode ? 'Anthropic' : 'OpenAI'}-compatible models manually or import them from the /models endpoint.
      </p>
      <!-- Row 1: the field and its own button. Row 2: the bulk actions, which
           are a different kind of thing — they act on the whole list, not on
           what was typed — so they get their own line instead of competing
           with the input for width. The two cost notes stay visible under
           row 2: they are warnings about quota and about deleting imported
           work, and hiding them behind a hover means an operator meets the
           consequence only after clicking. -->
      <div class="flex flex-col gap-2 rounded-lg border border-border-subtle bg-surface-2/40 p-2.5">
        <div class="flex flex-wrap items-end gap-2">
          <div class="min-w-[200px] flex-1">
            <label for="new-compatible-model-input" class="mb-1 block text-[10px] font-semibold uppercase tracking-wide text-text-muted/70">Model ID</label>
            <input
              id="new-compatible-model-input"
              type="text"
              bind:value={newCompatibleModel}
              onkeydown={(e) => { if (e.key === 'Enter') handleAddCompatibleModel() }}
              placeholder={isAnthropicCompatibleNode ? 'claude-3-opus-20240229' : 'gpt-4o — paste a list for several'}
              class="w-full rounded-lg border border-border bg-background px-3 py-1.5 text-sm text-text-main placeholder:text-text-muted focus:outline-none focus:border-primary"
            />
            {#if newCompatibleModelsPlan.ids.length > 1 || newCompatibleModelsPlan.invalid.length > 0}
              <p class="mt-1 text-xs text-text-muted">
                {newCompatibleModelsPlan.ids.length} id{newCompatibleModelsPlan.ids.length === 1 ? '' : 's'} to add
                {#if newCompatibleModelsPlan.duplicates.length > 0}
                  · {newCompatibleModelsPlan.duplicates.length} repeated
                {/if}
                {#if newCompatibleModelsPlan.invalid.length > 0}
                  · {newCompatibleModelsPlan.invalid.length} rejected (no slash, pipe or quotes in an id)
                {/if}
              </p>
            {/if}
          </div>
          <button
            type="button"
            onclick={handleAddCompatibleModel}
            disabled={!newCompatibleModel.trim() || isAddingCompatibleModel}
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[8px] bg-brand-500 px-3 text-xs font-semibold text-white shadow-sm transition-all duration-150 ease-out hover:bg-brand-600 active:scale-[0.97] disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
          >
            <span class="material-symbols-outlined text-[16px]">add</span>
            {isAddingCompatibleModel ? 'Adding...' : 'Add'}
          </button>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onclick={() => handleImportCompatibleModels(false)}
            disabled={!canImportCompatible || isImportingCompatibleModels}
            title="Fetch this endpoint's /models into a preview panel; add models one by one from there"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[8px] border border-border bg-surface-2 px-3 text-xs font-medium text-text-main transition-colors hover:bg-surface-3 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
          >
            <span class="material-symbols-outlined text-[16px]">download</span>
            {isImportingCompatibleModels ? 'Fetching...' : 'Import from /models'}
          </button>
          <button
            type="button"
            onclick={() => handleImportCompatibleModels(true)}
            disabled={!canImportCompatible || isImportingCompatibleModels}
            title="Same fetch as Import, but the preview panel only lists the provider's free-tier ids"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[8px] border border-border bg-surface-2 px-3 text-xs font-medium text-text-main transition-colors hover:bg-surface-3 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
          >
            <span class="material-symbols-outlined text-[16px]">savings</span>
            Import free only
          </button>
          <button
            type="button"
            onclick={handleTestAllCompatibleModels}
            disabled={compatibleRows.length === 0 || compatibleTestAllRunning}
            title="Test all sends a real completion per model and consumes account quota"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[8px] border border-border bg-surface-2 px-3 text-xs font-medium text-text-main transition-colors hover:bg-surface-3 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
          >
            <span class="material-symbols-outlined text-[16px]">{compatibleTestAllRunning ? 'progress_activity' : 'science'}</span>
            {compatibleTestAllRunning ? `Testing ${compatibleTestSummary.total}/${compatibleRows.length}...` : 'Test all models'}
          </button>
          <button
            type="button"
            onclick={handleRemoveAllCompatibleModels}
            disabled={compatibleRows.length === 0 || isRemovingCompatibleModels || compatibleTestAllRunning}
            title="Remove all deletes this node's imported models and the aliases pointing at them; models that ship with the build stay"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[8px] border border-border bg-surface-2 px-3 text-xs font-medium text-text-main transition-colors hover:border-red-500/40 hover:bg-red-500/10 hover:text-red-500 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
          >
            <span class="material-symbols-outlined text-[16px]">{isRemovingCompatibleModels ? 'progress_activity' : 'delete_sweep'}</span>
            {isRemovingCompatibleModels ? 'Removing...' : 'Remove all models'}
          </button>
          <button
            type="button"
            onclick={handleAutoDisableDeadModels}
            disabled={compatibleRows.length === 0}
            title="Disable every model whose last probe failed or whose account is in cooldown. They stop appearing in /v1/models and every model picker, and leave the combos they were in."
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[8px] border border-amber-500/40 bg-amber-500/10 px-3 text-xs font-medium text-amber-600 transition-colors hover:bg-amber-500/20 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed dark:text-amber-400"
          >
            <span class="material-symbols-outlined text-[16px]">heart_broken</span>
            Disable dead models
          </button>
        </div>
        <p class="text-xs text-text-muted">Test all sends a real completion per model and consumes account quota.</p>
        <p class="text-xs text-text-muted">Remove all deletes this node's imported models and the aliases pointing at them; models that ship with the build stay.</p>
        {#if !canImportCompatible}
          <p class="text-xs text-text-muted">Add a connection to enable importing models.</p>
        {/if}
      </div>
      <!-- Toolbar: search / filter / batch selection over the rows below.
           Same bordered panel as the registered branch, so the two lists
           read as the same control surface rather than two inventions. -->
      <div class="flex flex-col gap-2 rounded-lg border border-border-subtle bg-surface-2/40 p-2.5">
        <ModelSearchBar bind:value={modelListFilter.query} onSearch={(q) => (modelListFilter = { ...modelListFilter, query: q })} />
        <ModelFilterChips
          filter={modelListFilter}
          onChange={(f) => (modelListFilter = f)}
          {availableCaps}
        />
        <ModelBatchBar
          selection={currentSelection}
          busy={compatibleTestAllRunning}
          canDisable
          canDelete={selectedRowsHaveCustom}
          onToggleAll={handleToolbarToggleAll}
          onTest={handleTestSelectedCompatibleModels}
          onDisable={handleDisableSelectedModels}
          onEnable={handleEnableSelectedModels}
          onDelete={handleDeleteSelectedModels}
          onClear={handleToolbarClearSelection}
        />
      </div>
      {#if filteredRows.length === 0 && compatibleRows.length > 0}
        <p class="text-xs text-text-muted">No models match the current search and filters.</p>
      {/if}
      {#if compatibleRows.length > 0}
        <div class="flex flex-col gap-3">
          {#each filteredRows as row (row.id)}
            {@const level = resolveThinkingSuffix(row.id)}
            {@const fullModelId = `${displayAlias()}/${row.id}${level ? `(${level})` : ''}`}
            {@const tStatus = compatibleTestResults[row.id]}
            {@const tError = compatibleTestErrors[row.id]}
            {@const isTestingRow = compatibleTesting[row.id]}
            <div class="flex items-start gap-3 p-3 rounded-lg border {tStatus === 'ok' ? 'border-green-500/40' : tStatus === 'blocked' ? 'border-amber-500/40' : tStatus === 'error' ? 'border-red-500/40' : 'border-border'} hover:bg-sidebar/50">
              <input
                type="checkbox"
                checked={selectedModelIds.has(row.id)}
                onchange={() => toggleModelSelected(row.id)}
                class="mt-1.5 size-3.5 shrink-0 accent-brand-500 cursor-pointer"
                aria-label="Select {row.id}"
              />
              <span
                class="material-symbols-outlined text-base text-text-muted mt-0.5"
                style={tStatus === 'ok' ? 'color:#22c55e' : tStatus === 'blocked' ? 'color:#f59e0b' : tStatus === 'error' ? 'color:#ef4444' : undefined}
              >
                {tStatus === 'ok' ? 'check_circle' : tStatus === 'blocked' ? 'schedule' : tStatus === 'error' ? 'cancel' : 'smart_toy'}
              </span>
              <div class="flex-1 min-w-0">
                <p class="text-sm font-medium truncate">{row.id}</p>
                <div class="flex items-center gap-1 mt-1 flex-wrap">
                  <code
                    class="min-w-0 max-w-full truncate text-xs text-text-muted font-mono bg-sidebar px-1 py-0.5 rounded sm:max-w-[360px] sm:px-1.5"
                    title={fullModelId}
                    aria-label={fullModelId}
                  ><span class="hidden sm:inline">{displayAlias()}/</span>{row.id}{level ? `(${level})` : ''}</code>
                  <!-- Capability icons, mirroring the registered grid's row:
                       the same model id can be imported into a compatible
                       node, and a row that shows nothing there reads as a
                       model with no capabilities at all. -->
                  {#if row.caps.vision}
                    <div class="relative inline-flex group/tt">
                      <span class="material-symbols-outlined leading-none cursor-help text-text-muted/70" style="font-size: 12px;">visibility</span>
                      <div class="pointer-events-none absolute bottom-full left-1/2 -translate-x-1/2 mb-1.5 z-50 w-max max-w-56 rounded px-2 py-1 text-[11px] leading-snug bg-gray-900 text-white opacity-0 group-hover/tt:opacity-100 transition-opacity duration-150 whitespace-normal shadow-lg">
                        Vision — Supports image input
                      </div>
                    </div>
                  {/if}
                  {#if row.caps.reasoning}
                    <div class="relative inline-flex group/tt">
                      <span class="material-symbols-outlined leading-none cursor-help text-text-muted/70" style="font-size: 12px;">neurology</span>
                      <div class="pointer-events-none absolute bottom-full left-1/2 -translate-x-1/2 mb-1.5 z-50 w-max max-w-56 rounded px-2 py-1 text-[11px] leading-snug bg-gray-900 text-white opacity-0 group-hover/tt:opacity-100 transition-opacity duration-150 whitespace-normal shadow-lg">
                        Reasoning — Supports reasoning / thinking
                      </div>
                    </div>
                  {/if}
                  {#if row.caps.jailbreak}
                    <div class="relative inline-flex group/tt">
                      <span class="material-symbols-outlined leading-none cursor-help text-red-500/80" style="font-size: 12px;">local_fire_department</span>
                      <div class="pointer-events-none absolute bottom-full left-1/2 -translate-x-1/2 mb-1.5 z-50 w-max max-w-56 rounded px-2 py-1 text-[11px] leading-snug bg-gray-900 text-white opacity-0 group-hover/tt:opacity-100 transition-opacity duration-150 whitespace-normal shadow-lg">
                        Jailbreak — Uncensored / unrestricted
                      </div>
                    </div>
                  {/if}
                  <div class="relative group/btn">
                    <button
                      type="button"
                      onclick={() => copyCompatibleModel(row.id)}
                      class="p-0.5 hover:bg-sidebar rounded text-text-muted hover:text-primary cursor-pointer"
                    >
                      <span class="material-symbols-outlined text-sm">{copiedModelId === row.id ? 'check' : 'content_copy'}</span>
                    </button>
                    <span class="pointer-events-none absolute top-5 left-1/2 -translate-x-1/2 text-[10px] text-text-muted whitespace-nowrap opacity-0 group-hover/btn:opacity-100 transition-opacity">
                      {copiedModelId === row.id ? 'Copied!' : 'Copy'}
                    </span>
                  </div>
                  {#if providerConnections.length > 0}
                    <div class="relative group/btn">
                      <button
                        type="button"
                        onclick={() => handleTestCompatibleModel(row.id)}
                        disabled={isTestingRow}
                        class="p-0.5 hover:bg-sidebar rounded text-text-muted hover:text-primary transition-colors cursor-pointer"
                      >
                        <span class="material-symbols-outlined text-sm" style={isTestingRow ? 'animation: spin 1s linear infinite' : undefined}>
                          {isTestingRow ? 'progress_activity' : 'science'}
                        </span>
                      </button>
                      <span class="pointer-events-none absolute top-5 left-1/2 -translate-x-1/2 text-[10px] text-text-muted whitespace-nowrap opacity-0 group-hover/btn:opacity-100 transition-opacity">
                        {isTestingRow ? 'Testing...' : 'Test'}
                      </span>
                    </div>
                  {/if}
                  {#if tStatus && compatibleTestLatency[row.id] !== undefined}
                    <span class="text-xs text-text-muted font-mono">{compatibleTestLatency[row.id]} ms</span>
                  {/if}
                  <!-- Enable/disable this one row. A disabled row stops being
                       published by /v1/models and disappears from the pickers,
                       which is the difference between this and Delete: the row
                       stays here, reversible, and the import that wrote it is
                       left alone. -->
                  <div class="relative group/btn">
                    <button
                      type="button"
                      onclick={() => (row.disabled ? handleEnableModel(row.id) : handleDisableModel(row.id))}
                      class="p-0.5 rounded text-text-muted transition-colors hover:text-primary cursor-pointer {row.disabled ? 'text-amber-500' : ''}"
                      title={row.disabled ? 'Enable this model — it returns to /v1/models and the pickers' : 'Disable this model — it stops appearing in /v1/models and the pickers'}
                    >
                      <span class="material-symbols-outlined text-sm">{row.disabled ? 'visibility_off' : 'visibility'}</span>
                    </button>
                    <span class="pointer-events-none absolute top-5 left-1/2 -translate-x-1/2 text-[10px] text-text-muted whitespace-nowrap opacity-0 group-hover/btn:opacity-100 transition-opacity">
                      {row.disabled ? 'Disabled — enable' : 'Disable'}
                    </span>
                  </div>
                </div>
                {#if row.disabled}
                  <div class="mt-2 flex items-start gap-1.5 text-xs text-amber-600 dark:text-amber-400 bg-amber-500/10 px-2.5 py-1.5 rounded-md border border-amber-500/20">
                    <span class="material-symbols-outlined text-sm shrink-0 mt-0.5">visibility_off</span>
                    <span class="font-medium leading-relaxed">Disabled — hidden from <code class="font-mono">/v1/models</code> and every model picker. The row stays here so you can enable it again.</span>
                  </div>
                {/if}
                {#if tError}
                  <div class="mt-2 flex items-start gap-1.5 text-xs text-red-500 bg-red-500/10 px-2.5 py-1.5 rounded-md border border-red-500/20">
                    <span class="material-symbols-outlined text-sm shrink-0 mt-0.5">error</span>
                    <span class="break-words font-medium leading-relaxed">{tError}</span>
                  </div>
                {/if}
              </div>
              <button
                type="button"
                onclick={() => handleDeleteCompatibleModel(row)}
                class="p-1 hover:bg-red-50 rounded text-red-500 cursor-pointer"
                title="Remove model"
              >
                <span class="material-symbols-outlined text-sm">delete</span>
              </button>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  </div>
  {:else}
  <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
    <!-- Header -->
    <div class="mb-4 flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
      <div class="flex items-center gap-3">
        <h2 class="text-lg font-semibold">Available Models</h2>
        {#if modelDeprecationCount > 0}
          <span
            class="inline-flex items-center gap-1 rounded-full bg-warning/10 px-2 py-0.5 text-[11px] font-medium text-warning border border-warning/25"
            title="These models were retired by the provider and cannot serve a request"
          >
            <span class="material-symbols-outlined text-[13px] leading-none" aria-hidden="true">error</span>
            {modelDeprecationCount} deprecated
          </span>
        {/if}
        {#if providerThinkingLevels}
        <select
          aria-label="Provider thinking mode"
          title="Sets per-provider thinking override (and appends (level) suffix to copied model names when supported)"
          value={thinkingLevel}
          onchange={handleThinkingChange}
          class="rounded-md border border-border bg-background px-2 py-1 text-xs focus:border-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30 cursor-pointer"
        >
          {#each providerThinkingLevels as opt (opt)}
            <option value={opt}>Thinking: {formatThinkingOptionLabel(opt)}</option>
          {/each}
        </select>
        {/if}
      </div>

      <div class="flex gap-2">
        <button
          type="button"
          onclick={handleToggleAllModels}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px]"
        >
          <span class="material-symbols-outlined text-[18px]">block</span>
          {allDisabled ? 'Enable All' : 'Disable All'}
        </button>
      </div>
    </div>

    {#if activeModelTestError}
      {@const isBlockedSeverity = checkAllSummary?.severity === 'blocked'}
      {@const blockedCount = getBlockedModelIds(modelTestStatuses).length}
      <div class="mb-3 flex items-start gap-2.5 rounded-lg border {isBlockedSeverity ? 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400' : 'border-red-500/30 bg-red-500/10 text-red-600 dark:text-red-400'} p-3 text-xs">
        <span class="material-symbols-outlined shrink-0 text-base">{isBlockedSeverity ? 'schedule' : 'error'}</span>
        <div class="flex-1 font-medium leading-relaxed flex items-center justify-between gap-2 flex-wrap">
          <span>{activeModelTestError}</span>
          {#if blockedCount > 0}
            <button
              type="button"
              onclick={handleRetryBlockedModels}
              disabled={isCheckingAll}
              class="px-2 py-0.5 rounded bg-amber-500/20 hover:bg-amber-500/30 text-amber-700 dark:text-amber-300 font-semibold text-xs cursor-pointer disabled:opacity-50"
            >
              Retry blocked ({blockedCount})
            </button>
          {/if}
        </div>
        <button
          type="button"
          onclick={() => { activeModelTestError = null; checkAllSummary = null; }}
          class="hover:opacity-75 cursor-pointer shrink-0"
          title="Dismiss"
        >
          <span class="material-symbols-outlined text-sm">close</span>
        </button>
      </div>
    {/if}
    {@render freePiBanner?.()}
    {@render freebuffBanner?.(visibleModels.map((m) => ({ id: m.id, name: m.name ?? m.id })))}
    <!-- Toolbar: search / filter / batch selection over the grid below.
         One bordered panel instead of three loose blocks: the search field,
         the two chip rows and the batch bar are one control surface, and
         separating them made the grid look like it started twice. -->
    <div class="mb-3 flex flex-col gap-2 rounded-lg border border-border-subtle bg-surface-2/40 p-2.5">
      <ModelSearchBar bind:value={modelListFilter.query} onSearch={(q) => (modelListFilter = { ...modelListFilter, query: q })} />
      <ModelFilterChips filter={modelListFilter} onChange={(f) => (modelListFilter = f)} {availableCaps} />
      <ModelBatchBar
        selection={currentSelection}
        busy={isCheckingAll}
        canDisable
        canDelete={selectedRowsHaveCustom}
        onToggleAll={handleToolbarToggleAll}
        onTest={handleTestSelectedModels}
        onDisable={handleDisableSelectedModels}
        onEnable={handleEnableSelectedModels}
        onDelete={handleDeleteSelectedModels}
        onClear={handleToolbarClearSelection}
      />
    </div>
    {#if gridModels.length === 0 && allAvailableModels.length > 0}
      <p class="mb-3 text-xs text-text-muted">No models match the current search and filters.</p>
    {/if}
    <!-- Models flex-wrap list matching upstream -->
    <div class="flex flex-wrap gap-3">
      {#each gridModels as model (model.id)}
        {@const level = resolveThinkingSuffix(model.id)}
        {@const fullModelId = `${displayAlias()}/${model.id}${level ? `(${level})` : ''}`}
        {@const rowCaps = modelCaps[model.id] ?? model.caps}
        {@const testStatus = modelTestStatuses[model.id]}
        {@const isTestingThis = testStatus === 'testing'}
        {@const probeStale = testStatus === 'ok' && isRowProbeStale(model.id)}
        {@const liveOutcome = liveOutcomeFor(model.id)}
        {@const isSessionActive = checkIsActiveSession(model.id)}
        <div
          class="group min-w-0 w-full max-w-full rounded-lg border px-3 py-2 {probeStale ? 'border-amber-500/40' : testStatus === 'ok' ? 'border-green-500/40' : testStatus === 'blocked' ? 'border-amber-500/40' : testStatus === 'error' ? 'border-red-500/40' : 'border-border'} hover:bg-sidebar/50 transition-colors sm:w-auto"
        >
          <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-2">
            <div class="flex min-w-0 flex-1 items-start gap-2 sm:items-center">
              <input
                type="checkbox"
                checked={selectedModelIds.has(model.id)}
                onchange={() => toggleModelSelected(model.id)}
                class="mt-1 sm:mt-0 size-3.5 shrink-0 accent-brand-500 cursor-pointer"
                aria-label="Select {model.id}"
              />
              <span class="material-symbols-outlined shrink-0 text-base text-text-muted">smart_toy</span>
              <div class="flex min-w-0 flex-1 flex-col gap-1">
                <div class="flex items-center gap-1.5 flex-wrap">
                  <code
                    class="min-w-0 max-w-full truncate rounded bg-sidebar px-1 py-0.5 font-mono text-xs text-text-muted sm:max-w-[360px] sm:px-1.5"
                    title={fullModelId}
                    aria-label={fullModelId}
                  >
                    <span class="hidden sm:inline">{displayAlias()}/</span>{model.id}{level ? `(${level})` : ''}
                  </code>
                  {#if rowCaps?.free}
                    <span class="inline-flex items-center text-[10px] font-semibold px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border border-emerald-500/30">
                      FREE
                    </span>
                  {/if}
                  {#if isSessionActive}
                    <span class="inline-flex items-center gap-1 text-[10px] font-semibold px-2 py-0.5 rounded-full bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border border-emerald-500/30">
                      <span class="w-1.5 h-1.5 rounded-full bg-emerald-500 animate-pulse"></span>
                      Active Session
                    </span>
                  {/if}
                  <DeprecatedBadge provider={providerId} model={model.id} />
                  {#if probeStale}
                    <span
                      data-testid="latest-request-failed"
                      class="inline-flex items-center text-[10px] font-semibold px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-600 dark:text-amber-400 border border-amber-500/30"
                      title={`Latest real request failed at ${liveOutcome?.at ?? ''} — the passed probe is stale. Re-test to re-check.`}
                    >
                      Last failed · probe stale
                    </span>
                  {/if}
                </div>
                <span class="flex min-w-0 items-center text-[9px] gap-1 pl-1">
                  <span class="truncate text-[9px] italic text-text-muted/70">{model.name}</span>
                  <span class="inline-flex items-center gap-0.5">
                    {#if rowCaps?.vision}
                      <div class="relative inline-flex group/tt">
                        <span class="material-symbols-outlined leading-none cursor-help text-text-muted/70" style="font-size: 12px;">visibility</span>
                        <div class="pointer-events-none absolute bottom-full left-1/2 -translate-x-1/2 mb-1.5 z-50 w-max max-w-56 rounded px-2 py-1 text-[11px] leading-snug bg-gray-900 text-white opacity-0 group-hover/tt:opacity-100 transition-opacity duration-150 whitespace-normal shadow-lg">
                          Vision — Supports image input
                        </div>
                      </div>
                    {/if}
                    {#if rowCaps?.reasoning}
                      <div class="relative inline-flex group/tt">
                        <span class="material-symbols-outlined leading-none cursor-help text-text-muted/70" style="font-size: 12px;">neurology</span>
                        <div class="pointer-events-none absolute bottom-full left-1/2 -translate-x-1/2 mb-1.5 z-50 w-max max-w-56 rounded px-2 py-1 text-[11px] leading-snug bg-gray-900 text-white opacity-0 group-hover/tt:opacity-100 transition-opacity duration-150 whitespace-normal shadow-lg">
                          Reasoning — Supports reasoning / thinking
                        </div>
                      </div>
                    {/if}
                    {#if rowCaps?.jailbreak}
                      <div class="relative inline-flex group/tt">
                        <span class="material-symbols-outlined leading-none cursor-help text-red-500/80" style="font-size: 12px;">local_fire_department</span>
                        <div class="pointer-events-none absolute bottom-full left-1/2 -translate-x-1/2 mb-1.5 z-50 w-max max-w-56 rounded px-2 py-1 text-[11px] leading-snug bg-gray-900 text-white opacity-0 group-hover/tt:opacity-100 transition-opacity duration-150 whitespace-normal shadow-lg">
                          Jailbreak — Uncensored / unrestricted
                        </div>
                      </div>
                    {/if}
                  </span>
                </span>
                {#if modelTestErrors[model.id]}
                  <span
                    class="text-[9px] {testStatus === 'blocked' ? 'text-amber-500 dark:text-amber-400' : 'text-red-500 dark:text-red-400'} font-medium break-words pl-1"
                    title={modelTestErrors[model.id]}
                  >
                    {modelTestErrors[model.id]}
                  </span>
                {/if}
              </div>
            </div>
            <div class="flex min-w-0 shrink-0 flex-wrap items-center justify-end gap-1">
              <!-- Test button -->
              <div class="relative shrink-0 group/btn">
                <button
                  type="button"
                  onclick={() => testModel(model.id)}
                  disabled={isTestingThis}
                  class="rounded p-0.5 text-text-muted transition-opacity hover:bg-sidebar hover:text-primary opacity-100 sm:opacity-0 sm:group-hover:opacity-100 cursor-pointer"
                  title={modelTestErrors[model.id] || (testStatus === 'ok' ? 'Test Passed' : 'Test')}
                >
                  {#if isTestingThis}
                    <span class="material-symbols-outlined text-sm animate-spin text-primary">progress_activity</span>
                  {:else if testStatus === 'ok'}
                    <span class="material-symbols-outlined text-sm text-green-500">check</span>
                  {:else if testStatus === 'blocked'}
                    <span class="material-symbols-outlined text-sm text-amber-500">schedule</span>
                  {:else if testStatus === 'error'}
                    <span class="material-symbols-outlined text-sm text-red-500">error</span>
                  {:else}
                    <span class="material-symbols-outlined text-sm">science</span>
                  {/if}
                </button>
                <span class="pointer-events-none absolute mt-1 top-5 left-1/2 -translate-x-1/2 text-[10px] text-text-muted whitespace-nowrap opacity-0 group-hover/btn:opacity-100 transition-opacity z-20 bg-surface-2 px-1 rounded shadow border border-border">
                  {#if isTestingThis}
                    Testing...
                  {:else if testStatus === 'ok'}
                    Passed
                  {:else if testStatus === 'blocked'}
                    {modelTestErrors[model.id] || 'Blocked — account in cooldown'}
                  {:else if testStatus === 'error'}
                    {modelTestErrors[model.id] || 'Failed'}
                  {:else}
                    Test
                  {/if}
                </span>
              </div>
              <!-- Copy button -->
              <div class="relative shrink-0 group/btn">
                <button
                  type="button"
                  onclick={() => copyModelId(model.id)}
                  class="rounded p-0.5 text-text-muted hover:bg-sidebar hover:text-primary cursor-pointer"
                >
                  {#if copiedModelId === model.id}
                    <span class="material-symbols-outlined text-sm text-green-500">check</span>
                  {:else}
                    <span class="material-symbols-outlined text-sm">content_copy</span>
                  {/if}
                </button>
                <span class="pointer-events-none absolute mt-1 top-5 left-1/2 -translate-x-1/2 text-[10px] text-text-muted whitespace-nowrap opacity-0 group-hover/btn:opacity-100 transition-opacity">
                  Copy
                </span>
              </div>

              {#if model.isCustom}
                <button
                  type="button"
                  onclick={() => {
                    editingModel = providerCustomModels.find((c) => c.id === model.id) ?? null
                    showAddCustomModelModal = !!editingModel
                  }}
                  class="shrink-0 rounded p-0.5 text-text-muted hover:bg-sidebar hover:text-primary cursor-pointer"
                  title="Edit model"
                >
                  <span class="material-symbols-outlined text-sm">edit</span>
                </button>
              {/if}
              <!-- Capability editor: works on registry models too, which have no
                   custom row. Pinning a field here outranks every detection
                   level, so it is the way to correct a model the tables get
                   wrong without editing the catalog. -->
              <button
                type="button"
                onclick={() => {
                  capsEditorProvider = providerId
                  capsEditorModel = model.id
                  showCapsEditor = true
                }}
                class="shrink-0 rounded p-0.5 text-text-muted hover:bg-sidebar hover:text-primary cursor-pointer"
                title="Edit capabilities"
              >
                <span class="material-symbols-outlined text-sm">tune</span>
              </button>
              <!-- Disable button -->
              <button
                type="button"
                onclick={() => (model.isCustom ? handleDeleteModel(model.id) : handleDisableModel(model.id))}
                class="rounded p-0.5 text-text-muted opacity-100 transition-opacity hover:bg-red-500/10 hover:text-red-500 sm:opacity-0 sm:group-hover:opacity-100 cursor-pointer"
                title={model.isCustom ? 'Delete this custom model' : 'Disable this model'}
              >
                <span class="material-symbols-outlined text-sm">close</span>
              </button>
              {#if testStatus === 'error'}
                <!-- Unusable model: delete it. Custom models are removed from the
                     store; built-in registry models are static, so those are
                     disabled instead (the closest equivalent). -->
                <button
                  type="button"
                  onclick={() => handleDeleteModel(model.id)}
                  class="rounded p-0.5 text-red-500 opacity-100 transition-opacity hover:bg-red-500/10 hover:text-red-600 sm:opacity-0 sm:group-hover:opacity-100 cursor-pointer"
                  title={model.isCustom ? 'Delete unusable model' : 'Unusable — disable this registry model'}
                >
                  <span class="material-symbols-outlined text-sm">delete</span>
                </button>
              {/if}
            </div>
          </div>
        </div>
      {/each}

      <!-- Add Model button inside the same flex-wrap -->
      <button
        type="button"
        onclick={() => {
          editingModel = null
          showAddCustomModelModal = true
        }}
        class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-dashed border-primary/40 px-3 py-2 text-xs text-primary transition-colors hover:border-primary hover:bg-primary/5 sm:w-auto cursor-pointer"
      >
        <span class="material-symbols-outlined text-sm">add</span>
        Add Model
      </button>

      {#if (providerId === 'cline' || providerId === 'clinepass' || providerId === 'qoder' || providerId === 'qoder-cn' || providerId === 'qoder-team' || providerId === 'commandcode' || providerId === 'commandcode-goat' || providerId === 'vercel-ai-gateway' || providerId === 'chutes' || providerId === 'nvidia' || providerId === 'ollama' || providerId === 'openrouter') && providerConnections.some((c) => c.isActive !== 0)}
        <button
          type="button"
          onclick={handleImportLiveCatalogModels}
          disabled={isImportingLiveCatalogModels}
          class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-border bg-surface-2 hover:bg-surface-3 px-3 py-2 text-xs text-text-main transition-colors sm:w-auto cursor-pointer disabled:opacity-50"
        >
          <span class="material-symbols-outlined text-sm {isImportingLiveCatalogModels ? 'animate-spin' : ''}">
            {isImportingLiveCatalogModels ? 'progress_activity' : 'download'}
          </span>
          {isImportingLiveCatalogModels
            ? 'Fetching...'
            : providerId === 'qoder' || providerId === 'qoder-cn' || providerId === 'qoder-team'
              ? 'Fetch Qoder Models'
              : 'Import from /models'}
        </button>
      {/if}

      {#if visibleModels.length > 0}
        <button
          type="button"
          onclick={handleCheckAllModels}
          disabled={isCheckingAll}
          class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-border bg-surface-2 hover:bg-surface-3 px-3 py-2 text-xs text-text-main transition-colors sm:w-auto cursor-pointer disabled:opacity-50"
          title="Send a minimal request to every model and mark the ones that fail"
        >
          <span class="material-symbols-outlined text-sm">{isCheckingAll ? 'progress_activity' : 'troubleshoot'}</span>
          {isCheckingAll
            ? `Checking ${checkAllProgress.done}/${checkAllProgress.total}...`
            : `Check All Models (${visibleModels.length})`}
        </button>
        <button
          type="button"
          onclick={handleAutoDisableDeadModels}
          disabled={isCheckingAll}
          class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 px-3 py-2 text-xs text-amber-600 transition-colors sm:w-auto cursor-pointer disabled:opacity-50 dark:text-amber-400"
          title="Disable every model whose last probe failed or whose account is in cooldown. They stop appearing in /v1/models and every model picker, and leave the combos they were in."
        >
          <span class="material-symbols-outlined text-sm">heart_broken</span>
          Disable dead models
        </button>
      {/if}

      {#if canListLiveModels && providerConnections.some((c) => c.isActive !== 0)}
        <button
          type="button"
          onclick={handleCheckLatestModels}
          disabled={isCheckingLatest}
          class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-border bg-surface-2 hover:bg-surface-3 px-3 py-2 text-xs text-text-main transition-colors sm:w-auto cursor-pointer disabled:opacity-50"
          title="Fetch the provider's live catalog and list models you have not added yet"
        >
          <span class="material-symbols-outlined text-sm">{isCheckingLatest ? 'progress_activity' : 'cached'}</span>
          {isCheckingLatest ? 'Checking...' : 'Check Latest Models'}
        </button>
      {/if}

      {#if providerConnections.some((c) => c.isActive !== 0)}
        <button
          type="button"
          onclick={handleSyncModelDeprecations}
          disabled={isSyncingModels}
          class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-border bg-surface-2 hover:bg-surface-3 px-3 py-2 text-xs text-text-main transition-colors sm:w-auto cursor-pointer disabled:opacity-50"
          title="Re-read the provider's live catalog and clear the Deprecated badge from any model it still serves"
        >
          <span class="material-symbols-outlined text-sm {isSyncingModels ? 'animate-spin' : ''}">
            {isSyncingModels ? 'progress_activity' : 'sync'}
          </span>
          {isSyncingModels ? 'Syncing...' : 'Sync Models'}
        </button>
      {/if}
    </div>

    {#if latestModels.length > 0 || latestError}
      <div class="w-full mt-2 rounded-lg border border-border bg-surface-2 p-3">
        {#if latestModels.length > 0}
          <p class="text-xs text-text-muted mb-2">{latestModels.length} new model(s) not yet added:</p>
          <div class="flex flex-col gap-1.5">
            {#each latestModels as m (m.id)}
              <div class="flex items-center gap-2">
                <code class="flex-1 min-w-0 break-all sm:truncate text-xs font-mono bg-sidebar px-1.5 py-1 rounded">{m.id}</code>
                <button
                  type="button"
                  onclick={() => handleAddLatestModel(m.id, m.name)}
                  class="shrink-0 inline-flex items-center gap-1 rounded px-2 py-1 text-xs text-primary hover:bg-primary/10 border border-primary/40 cursor-pointer"
                >
                  <span class="material-symbols-outlined text-[13px]">add</span>
                  Add
                </button>
              </div>
            {/each}
          </div>
        {:else}
          <p class="text-xs text-text-muted">{latestError}</p>
        {/if}
      </div>
    {/if}
    <!-- Suggested models from provider API — show only models not yet added -->
    {#if suggestedNotAdded.length > 0}
      <div class="w-full mt-2">
        <p class="text-xs text-text-muted mb-2">Suggested free models (≥200k context):</p>
        <div class="flex flex-wrap gap-2">
          {#each suggestedNotAdded as m (m.id)}
            <button
              type="button"
              onclick={() => submitAddCustomModel(m.id)}
              class="flex items-center gap-1 px-2.5 py-1.5 rounded-lg border border-black/10 dark:border-white/10 text-xs text-text-muted hover:text-primary hover:border-primary/40 hover:bg-primary/5 transition-colors cursor-pointer"
              title={m.contextLength ? `${m.name || m.id} · ${Math.round(m.contextLength / 1000)}k ctx` : (m.name || m.id)}
            >
              <span class="material-symbols-outlined text-[13px]">add</span>
              {m.id.split('/').pop()}
            </button>
          {/each}
        </div>
      </div>
    {/if}

    <!-- Disabled Models pills -->
    {#if disabledModelIds.length > 0}
      <div class="w-full mt-4">
        <p class="text-xs text-text-muted mb-2">Disabled models ({disabledModelIds.length}):</p>
        <div class="flex flex-wrap gap-2">
          {#each disabledModelIds as dId}
            <button
              type="button"
              onclick={() => handleEnableModel(dId)}
              class="flex items-center gap-1 px-2.5 py-1.5 rounded-lg border border-black/10 dark:border-white/10 text-xs text-text-muted hover:text-primary hover:border-primary/40 hover:bg-primary/5 transition-colors cursor-pointer"
            >
              <span class="material-symbols-outlined text-[13px]">add</span>
              {dId.split('/').pop()}
            </button>
          {/each}
        </div>
      </div>
    {/if}
  </div>
  {/if}

<!-- Import from /models staging panel: the fetched catalog lives only here
     until the operator adds a chip; nothing is written on open. -->
{#if showImportPreview}
  <ModelImportPreview
    models={importPreviewModels}
    activeIds={importPreviewActiveIds}
    search={importPreviewSearch}
    busy={isImportPreviewLoading}
    testStatuses={importPreviewTestStatuses}
    testErrors={importPreviewTestErrors}
    testLatency={importPreviewTestLatency}
    onSearch={(q) => (importPreviewSearch = q)}
    onAdd={handlePreviewAdd}
    onRemove={handlePreviewRemove}
    onTest={handlePreviewTest}
    onAddAll={handlePreviewAddAll}
    onRemoveAll={handlePreviewRemoveAll}
    onTestSelected={handlePreviewTestSelected}
    testing={isImportPreviewTesting}
    onClose={closeImportPreview}
  />
{/if}

<!-- 5. Add Custom Model Modal -->
{#if !isCompatibleNode}
<AddCustomModelModal
  isOpen={showAddCustomModelModal}
  providerAlias={storageAlias}
  editing={editingModel}
  onClose={() => {
    showAddCustomModelModal = false
    editingModel = null
  }}
  onSave={submitAddCustomModel}
  onBulkSaved={handleBulkModelsSaved}
/>
{/if}

<ModelCapsEditorModal
  isOpen={showCapsEditor}
  providerId={capsEditorProvider}
  model={capsEditorModel}
  onClose={() => (showCapsEditor = false)}
  onSaved={() => refreshModelCaps(providerId)}
/>
