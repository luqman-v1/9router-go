<script lang="ts">
  import { onMount, tick, untrack } from 'svelte'
  import {
    api,
    normalizeLastError,
    type ConnectionUsageResponse,
    type CreateConnectionPayload,
    type FreebuffSessionStatusResponse,
    type ProviderConnection,
    type ProviderNode,
    type ModelCaps,
    type ProxyPool,
    type Settings
  } from '../../api/client'
  import { PROVIDER_CATALOG, PROVIDER_CATALOG_MAP, type ProviderCatalogItem } from '../../lib/providers'
  import ClaudeCacheTtl from '../quota/ClaudeCacheTtl.svelte'
  import {
    clearCallback,
    CODEX_REDIRECT_URI,
    clearPending,
    dashboardCallbackURL,
    loadPendings,
    matchPending,
    OAUTH_CALLBACK_KEY,
    OAUTH_CHANNEL,
    readCallback,
    savePending,
    oauthLoopbackCallbackURL,
    writeCallback,
  } from '../../lib/oauth-handoff'
  import { runAutoclawCaptcha, type AutoclawCaptchaConfig } from '../../lib/autoclawCaptcha'
  import { getModelsByProviderId, PROVIDER_ID_TO_ALIAS } from '../../lib/models'
  import { copyToClipboard } from '../../lib/clipboard'
  import { parseModelIds } from '../../lib/bulk-models'
  import { inferModelKind, customModelKeyFor } from '../../lib/modelKindInference'
  import type { CustomModelType } from './modelTypeOptions'
  import {
    notifyCustomModelsChanged,
  } from '../../lib/customModels'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import { loadDeprecations, refreshDeprecations, subscribeDeprecations, deprecationFor } from '../../lib/modelDeprecations.svelte'
  import DeprecatedBadge from '../../lib/ui/DeprecatedBadge.svelte'
  import Menu from '../../lib/ui/Menu.svelte'
  import MenuItem from '../../lib/ui/MenuItem.svelte'
  import {
    buildAvailableModels,
    fetchProviderModelsData,
    fetchSuggestedModels,
    isChatModel,
    isConnectionError,
    providerDisplayPrefix,
    type CustomModelData,
    type ModelItem,
    type SuggestedModel
  } from './types'
  import { isBannedConnection, appealUrl } from '../../lib/ban'
  import { planLabel } from '../../lib/planBadge'
  import { proxyBadgeInfo } from './proxyBadge'
  import {
    formatCheckAllSummary,
    getBlockedModelIds,
    parseModelTestVerdict,
    type CheckAllSummary,
    type ModelTestStatus,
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
  import {
    badgeFor,
    canProbeRow,
    probeOutcomeFrom,
    probeOutcomeFromError,
    testingStatus,
    type ProbeStatus
  } from './connectionProbe'
  import EditConnectionModal, { type ConnectionUpdate } from './EditConnectionModal.svelte'
  import ModelImportPreview from './ModelImportPreview.svelte'
  import { buildImportPreviewActiveIds, type ImportPreviewModel } from './modelImportPreview'
  import AddConnectionModal from './AddConnectionModal.svelte'
  import { buildEditedRow, pruneDisabledAfterDelete } from '../../lib/customModelEdit'
  import AddCustomModelModal from './AddCustomModelModal.svelte'
  import { nodeLimitsDraftOf, nodeLimitsSummary, nodeLimitsUsageSummary } from '../../lib/node-limits'
  import type { ProviderNodeLimitsPatch } from '../../api/client'
  import Badge from '../../lib/ui/Badge.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import { PauseCircle } from 'lucide-svelte'
  import ProviderHeaderOverridesModal from './ProviderHeaderOverridesModal.svelte'
  import ModelCapsEditorModal from './ModelCapsEditorModal.svelte'
  import FreePiConnectModal from './FreePiConnectModal.svelte'
  import FreePiAdBanner from './FreePiAdBanner.svelte'
  import EditCompatibleNodeModal from './EditCompatibleNodeModal.svelte'
  import ExportKeysModal from './ExportKeysModal.svelte'
  import ShareProviderModal from './ShareProviderModal.svelte'
  import FreebuffSessionBanner from './FreebuffSessionBanner.svelte'
  import FreebuffAdBanner from './FreebuffAdBanner.svelte'
  import ProviderIcon from './ProviderIcon.svelte'
  import {
    computeProviderThinkingOptions,
    formatThinkingOptionLabel,
    resolveProviderThinkingSuffix,
  } from './providerThinking'

  interface Props {
    providerId: string
    connections: ProviderConnection[]
    providerNodes: ProviderNode[]
    onBack: () => void
    onRefresh: () => void
    /** Called with the new id after a URL-suffix rename moves this node. */
    onSelectProvider?: (id: string) => void
  }

  let {
    providerId,
    connections = [],
    providerNodes = [],
    onBack,
    onRefresh,
    onSelectProvider
  }: Props = $props()

  // Catalog & Node resolution
  let selectedCatalogItem = $derived<ProviderCatalogItem | undefined>(
    PROVIDER_CATALOG.find((p) => p.id === providerId)
  )
  let selectedNode = $derived<ProviderNode | undefined>(
    providerNodes.find((n) => n.id === providerId)
  )
  let providerName = $derived(selectedNode?.name || selectedCatalogItem?.name || providerId)
  let providerColor = $derived(selectedCatalogItem?.color || '#f59e0b')
  let providerWebsite = $derived(
    selectedCatalogItem?.notice?.apiKeyUrl ||
      selectedCatalogItem?.notice?.signupUrl ||
      selectedCatalogItem?.website ||
      (providerId === 'antigravity' ? 'https://antigravity.google' : '')
  )
  // Upstream parity: "Get API Key" when the notice links straight to a key
  // page, otherwise "Sign up / Learn more".
  let providerWebsiteLabel = $derived(
    selectedCatalogItem?.notice?.apiKeyUrl ? 'Get API Key' : 'Sign up / Learn more'
  )
  let providerNoticeText = $derived(selectedCatalogItem?.notice?.text || '')
  let providerNoticeApiKeyUrl = $derived(selectedCatalogItem?.notice?.apiKeyUrl || '')
  let isOAuth = $derived(selectedCatalogItem?.category === 'oauth')
  let isClineOAuth = $derived(providerId === 'cline' || providerId === 'clinepass')
  let isPKCEOAuth = $derived(providerId === 'claude' || providerId === 'codex' || providerId === 'xai' || providerId === 'gitlab')
  let isAuthCodeOAuth = $derived(providerId === 'gemini-cli' || providerId === 'iflow' || providerId === 'autoclaw')
  let isCustomOAuth = $derived(providerId === 'trae' || providerId === 'windsurf' || providerId === 'zed')
  // Upstream parity: providers with authModes ["apikey","oauth"] offer both an
  // OAuth login and a manual API Key button (data-driven, category-independent
  // so freeTier kimchi is covered too — mirrors upstream hasDualAuthModes).
  let authModes = $derived(selectedCatalogItem?.authModes || [])
  let hasDualAuthModes = $derived(
    !selectedNode && authModes.includes('oauth') && authModes.includes('apikey')
  )
  // Upstream per-provider button labels ([id]/page.js).
  let oauthButtonLabel = $derived(
    providerId === 'xai' ? 'Grok Build OAuth' : providerId === 'kimi' ? 'Kimi Coding OAuth' : 'OAuth'
  )
  let apiKeyButtonLabel = $derived(
    providerId === 'xai'
      ? 'xAI API Key'
      : providerId === 'kimi'
        ? 'Kimi API Key'
        : providerId === 'qoder'
          ? 'PAT'
          : 'API Key'
  )
  let isDeviceOAuth = $derived(
    providerId === 'qoder' || providerId === 'qoder-cn' || providerId === 'qoder-team' || providerId === 'kilocode' || providerId === 'grok-cli' ||
    providerId === 'github' || providerId === 'kiro' || providerId === 'kimi' ||
    providerId === 'kimi-coding' || providerId === 'codebuddy-cn' || providerId === 'codebuddy-intl' ||
    providerId === 'minimax-code' || providerId === 'minimax-code-global' || providerId === 'muse' ||
    providerId === 'nous' || providerId === 'glm' ||
    providerId === 'zcode'
  )
  // Upstream parity: only the explicit noAuth flag hides the Connections card
  // ([id]/page.js isFreeNoAuth = !!FREE_PROVIDERS[id]?.noAuth). Category "free"
  // is NOT equivalent — kiro/gemini-cli are free with noAuth:false and still
  // need their Connect/OAuth + API Key buttons.
  let isNoAuth = $derived(selectedCatalogItem?.noAuth === true)

  // Filtered connections for this provider, sorted by priority ASC
  let providerConnections = $derived(
    connections
      .filter((c) => c.provider === providerId)
      .sort((a, b) => (a.priority ?? 999999) - (b.priority ?? 999999))
  )
  let isProviderAllDisabled = $derived(
    providerConnections.length > 0 && providerConnections.every((c) => c.isActive === 0)
  )
  let isProviderActive = $derived(providerConnections.some((c) => c.isActive === 1))

  // Connection tab partition: every connection appears in exactly one tab.
  let connTab = $state<'active' | 'error' | 'banned'>('active')
  let bannedConnections = $derived(providerConnections.filter(isBannedConnection))
  let errorConnections = $derived(
    providerConnections.filter((c) => !isBannedConnection(c) && isConnectionError(c))
  )
  let activeConnections = $derived(
    providerConnections.filter((c) => !isBannedConnection(c) && !isConnectionError(c))
  )
  let tabConnections = $derived(
    connTab === 'banned'
      ? bannedConnections
      : connTab === 'error'
        ? errorConnections
        : activeConnections
  )
  let tabCounts = $derived({
    active: activeConnections.length,
    error: errorConnections.length,
    banned: bannedConnections.length,
  })
  function tabMatches(c: ProviderConnection): boolean {
    if (connTab === 'banned') return isBannedConnection(c)
    if (connTab === 'error') return !isBannedConnection(c) && isConnectionError(c)
    return !isBannedConnection(c) && !isConnectionError(c)
  }

  // Risk notice is driven by the connection's auth type (OAuth / subscription
  // providers) and the upstream registry notice text — never by a hardcoded
  // provider id such as `antigravity`.
  let hasRiskNotice = $derived(
    providerConnections.some((c) => c.authType === 'oauth') ||
    Boolean(selectedCatalogItem?.notice?.text?.includes('RISK_NOTICE'))
  )

  // MiniMax Code lease auth: the connection borrows the desktop app's sign-in
  // over its local broker, so there is no browser login and no stored refresh
  // token. Only the two MiniMax Code lanes have that broker.
  let isLeaseProvider = $derived(providerId === 'minimax-code' || providerId === 'minimax-code-global')
  let isLeaseConnecting = $state(false)
  let leaseError = $state('')

  // Free provider proxy & rotation state
  let freeProxyPoolId = $state('none')
  let freeRotateStrategy = $state<'none' | 'round-robin' | 'random'>('none')
  let isSavingFreeProxy = $state(false)
  let savedFreeProxy = $state(false)
  // Quota & Cooldown tracking state
  let connectionQuotas = $state<Record<string, ConnectionUsageResponse>>({})
  let currentTime = $state(Date.now())

  onMount(() => {
    const timer = setInterval(() => {
      currentTime = Date.now()
    }, 1000)
    return () => {
      clearInterval(timer)
      if (freebuffPollTimer) {
        clearInterval(freebuffPollTimer)
        freebuffPollTimer = null
      }
    }
  })

  // Storage alias
  let storageAlias = $derived(
    selectedNode?.id || selectedCatalogItem?.alias || PROVIDER_ID_TO_ALIAS[providerId] || providerId
  )

  function openAppeal(url: string) {
    window.open(url, '_blank', 'noopener,noreferrer')
  }

  async function handleToggleProvider(targetActive: boolean) {
    try {
      await Promise.allSettled(
        providerConnections.map((c) => api.updateConnection(c.id, { isActive: targetActive ? 1 : 0 }))
      )
      onRefresh()
    } catch (err) {
      alert(`Toggle provider failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }
  // Upstream parity: compatible-node detection drives the details card,
  // bottom Add button, models section, and edit-node modal.
  let isOpenAICompatibleNode = $derived(!!selectedNode && selectedNode.type === 'openai-compatible')
  let isAnthropicCompatibleNode = $derived(!!selectedNode && selectedNode.type === 'anthropic-compatible')
  let isCompatibleNode = $derived(isOpenAICompatibleNode || isAnthropicCompatibleNode)
  let isResponsesNode = $derived(selectedNode?.apiType === 'responses')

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

  // Settings & Strategies
  let settings = $state<Settings | null>(null)
  let isRoundRobin = $state(false)
  let stickyLimit = $state('1')
  let thinkingLevel = $state('auto')

  // Proxy Pools
  let proxyPools = $state<ProxyPool[]>([])
  let activeProxyPools = $derived(proxyPools.filter((p) => p.isActive))

  // Selection state
  let selectedConnIds = $state<string[]>([])
  let isAllSelected = $derived(
    providerConnections.length > 0 && selectedConnIds.length === providerConnections.length
  )

  // One-by-One Health Check state
  // ONE_BY_ONE_DELAY_MS mirrors upstream: a pause between connections so a
  // provider is not hit with back-to-back probes.
  const ONE_BY_ONE_DELAY_MS = 1000
  let isTestingOneByOne = $state(false)
  let isStoppingOneByOne = $state(false)
  let isStopTesting = $state(false)
  let oneByOneCurrentId = $state<string | null>(null)
  let oneByOneSummary = $state<
    { total: number; completed: number; passed: number; failed: number; stopped: boolean } | null
  >(null)
  // Written by both the sweep and the per-row refresh (PR #196); the shared
  // ProbeStatus keeps those two writers from drifting apart.
  let oneByOneStatuses = $state<Record<string, ProbeStatus>>({})

  // Row UI state
  let activeProxyDropdownId = $state<string | null>(null)
  let dropdownPos = $state<{ top: number; right: number }>({ top: 0, right: 0 })
  let updatingProxyConnId = $state<string | null>(null)
  let copiedModelId = $state<string | null>(null)
  let modelTestStatuses = $state<Record<string, ModelTestStatus>>({})
  let modelTestErrors = $state<Record<string, string | null>>({})
  // Round-trip time of each probe, in ms. Absent means "never measured" —
  // which the latency sort reads as "put this row last", so it must stay
  // absent rather than default to 0.
  let modelTestLatency = $state<Record<string, number | undefined>>({})
  let activeModelTestError = $state<string | null>(null)
  let checkAllSummary = $state<CheckAllSummary | null>(null)

  // Modals state
  let showRiskNoticeModal = $state(false)
  let showOAuthModal = $state(false)
  let oauthAuthUrl = $state('')
  let copiedAuthUrl = $state(false)
  let callbackInput = $state('')
  let oauthError = $state<string | null>(null)
  let isConnecting = $state(false)
  let clineCodeVerifier = $state('')
  let clineRedirectUri = $state('')
  let pkceCodeVerifier = $state('')
  let pkceState = $state('')
  let pkceRedirectUri = $state('')
  let autoclawDeviceId = $state('')
  let autoclawCaptchaHost = $state<HTMLElement | null>(null)
  let autoclawCaptchaBusy = $state(false)
  let gitlabBaseUrl = $state('')
  let gitlabClientId = $state('')
  let gitlabClientSecret = $state('')
  let customState = $state('')
  let customVerifier = $state('')
  let customSystemId = $state('')
  let deviceUserCode = $state('')
  let deviceCode = $state('')
  let deviceSession: Record<string, unknown> = $state({})
  let deviceInterval = $state(5)
  let devicePollTimer: ReturnType<typeof setInterval> | null = $state(null)
  // Kiro method selection (upstream KiroAuthModal/KiroOAuthWrapper parity):
  // builder-id | idc | api-key | import | import-cli-proxy | social-google | social-github
  let kiroMethod = $state<string | null>(null)
  let kiroIdcStartUrl = $state('')
  let kiroIdcRegion = $state('us-east-1')
  let kiroApiKey = $state('')
  let kiroApiKeyRegion = $state('us-east-1')
  let kiroRefreshToken = $state('')
  let kiroCliProxyJson = $state('')
  let kiroSocialAuthUrl = $state('')
  let kiroSocialCallback = $state('')
  let kiroSocialCodeVerifier = $state('')
  // OAuth auto-handoff: callback tab writes to storage + BroadcastChannel,
  // this modal restores the pending session and auto-submits.
  let autoSubmitted = $state(false)
  // Codex completes its login on a server-owned loopback listener, so the
  // modal watches the server instead of the browser callback page.
  let codexPollTimer: ReturnType<typeof setInterval> | null = $state(null)

  function dashboardCallback(): string {
    return dashboardCallbackURL(dashboardOrigin())
  }

  function loopbackCallback(): string {
    if (typeof window === 'undefined') return 'http://localhost:8080/callback'
    return oauthLoopbackCallbackURL(window.location.port, window.location.protocol === 'https:')
  }

  function rememberPending(p: { state: string; verifier?: string; redirectUri?: string; extra?: Record<string, string> }) {
    if (typeof window === 'undefined') return
    try {
      savePending(window.localStorage, { provider: providerId, ...p })
    } catch {
      /* storage blocked — degrade to manual paste */
    }
  }

  function consumeOAuthCallback(): boolean {
    if (typeof window === 'undefined' || autoSubmitted || isConnecting || !showOAuthModal) return false
    let cb
    try {
      cb = readCallback(window.localStorage)
    } catch {
      return false
    }
    if (!cb || (!cb.raw && !cb.error)) return false
    if (cb.error) {
      oauthError = `Login failed: ${cb.error}${cb.errorDesc ? ` — ${cb.errorDesc}` : ''}`
      try {
        clearCallback(window.localStorage)
      } catch {
        /* noop */
      }
      return true
    }
    let pendings
    try {
      pendings = loadPendings(window.localStorage)
    } catch {
      return false
    }
    const pending = matchPending(pendings, providerId, cb.state)
    if (!pending || pending.provider !== providerId) return false
    // Restore session values saved at authorize time.
    if (pending.verifier) {
      if (isClineOAuth) clineCodeVerifier = pending.verifier
      else if (isPKCEOAuth) pkceCodeVerifier = pending.verifier
      else customVerifier = pending.verifier
    }
    if (pending.redirectUri) {
      if (isClineOAuth) clineRedirectUri = pending.redirectUri
      else pkceRedirectUri = pending.redirectUri
    }
    const extra = pending.extra || {}
    if (extra.state) {
      if (isCustomOAuth) customState = extra.state
      else pkceState = extra.state
    }
    if (providerId === 'gitlab') {
      if (extra.baseUrl) gitlabBaseUrl = extra.baseUrl
      if (extra.clientId) gitlabClientId = extra.clientId
      if (extra.clientSecret) gitlabClientSecret = extra.clientSecret
    }
    if (extra.systemId) customSystemId = extra.systemId
    callbackInput = cb.raw
    try {
      clearPending(window.localStorage, pending.provider, pending.state)
      clearCallback(window.localStorage)
    } catch {
      /* noop */
    }
    autoSubmitted = true
    void submitManualCallback()
    return true
  }

  // Listen for the callback tab while the OAuth modal is open.
  $effect(() => {
    if (!showOAuthModal || typeof window === 'undefined') return
    autoSubmitted = false
    let cancelled = false
    let serverPollInFlight = false
    consumeOAuthCallback()

    async function pollServerCallback() {
      if (cancelled || serverPollInFlight || autoSubmitted || isConnecting || !showOAuthModal || providerId === 'codex') {
        return
      }
      let pending
      try {
        pending = matchPending(loadPendings(window.localStorage), providerId, '')
      } catch {
        return
      }
      if (!pending?.state) return
      serverPollInFlight = true
      try {
        const res = await api.getOAuthCallbackResult(pending.state)
        if (!cancelled && res.found && (res.raw || res.error)) {
          try {
            writeCallback(window.localStorage, {
              state: res.state || pending.state,
              raw: res.raw || '',
              error: res.error || '',
              errorDesc: res.errorDesc || '',
            })
          } catch {
            /* storage blocked */
          }
          consumeOAuthCallback()
        }
      } catch {
        /* retry on next poll */
      } finally {
        serverPollInFlight = false
      }
    }

    const onStorage = (e: StorageEvent) => {
      if (e.key === OAUTH_CALLBACK_KEY || e.key === null) consumeOAuthCallback()
    }
    window.addEventListener('storage', onStorage)
    const onWindowMessage = (e: MessageEvent) => {
      const trustedOrigin = e.origin === window.location.origin || e.origin === new URL(loopbackCallback()).origin
      if (!trustedOrigin) return
      if (e.data?.type === 'oauth_callback' && e.data?.data) {
        const data = e.data.data as {
          code?: string
          token?: string
          raw?: string
          state?: string
          error?: string
          errorDescription?: string
        }
        if (data.error) {
          oauthError = `Login failed: ${data.error}${data.errorDescription ? ` — ${data.errorDescription}` : ''}`
          return
        }
        const raw = data.code || data.token || data.raw || ''
        if (raw) {
          try {
            writeCallback(window.localStorage, { state: data.state || '', raw, error: '', errorDesc: '' })
          } catch {
            /* storage blocked */
          }
          consumeOAuthCallback()
        }
        return
      }
      if (e.data?.type === '9router-oauth-success' && e.data?.provider === 'antigravity') {
        showOAuthModal = false
        onRefresh()
      } else if (e.data?.type === '9router-oauth-error' && e.data?.provider === 'antigravity') {
        oauthError = `Login failed: ${e.data.error || 'Unknown error'}`
      }
    }
    window.addEventListener('message', onWindowMessage)
    let bc: BroadcastChannel | null = null
    try {
      bc = new BroadcastChannel(OAUTH_CHANNEL)
      bc.onmessage = (e) => {
        if (e.data?.provider === 'antigravity' && e.data?.success) {
          showOAuthModal = false
          onRefresh()
          return
        }
        if (e.data?.provider === 'antigravity' && e.data?.error) {
          oauthError = `Login failed: ${e.data.error}`
          return
        }
        consumeOAuthCallback()
      }
    } catch {
      /* BroadcastChannel unavailable — poll covers it */
    }
    const timer = setInterval(() => {
      if (!consumeOAuthCallback()) void pollServerCallback()
    }, 1500)
    return () => {
      cancelled = true
      window.removeEventListener('storage', onStorage)
      window.removeEventListener('message', onWindowMessage)
      try {
        bc?.close()
      } catch {
        /* noop */
      }
      clearInterval(timer)
    }
  })
  let isSpecialOAuth = $derived(
    providerId === 'cursor' || providerId === 'kimchi' || providerId === 'xiaomi-mimo'
  )
  let specialToken = $state('')
  let specialExtra = $state('')
  let specialBaseUrl = $state('')

  let showApplyProxyModal = $state(false)
  let isApplyingProxy = $state(false)
  // Non-null while a reorder request is in flight; the chevrons disable on it
  // so a second click cannot fire a swap computed from a stale list.
  let reorderingConnId = $state<string | null>(null)
  // Bulk-apply progress + abort flag for the Apply Proxy modal.
  let applyProxyDone = $state(0)
  let applyProxyAbort = $state(false)
  let proxyPoolSearch = $state('')

  let filteredProxyPools = $derived.by(() => {
    const q = proxyPoolSearch.trim().toLowerCase()
    if (!q) return proxyPools
    return proxyPools.filter(
      (p) => p.name.toLowerCase().includes(q) || (p.proxyUrl ?? '').toLowerCase().includes(q)
    )
  })

  // The connection whose Edit Connection modal is open; null when closed. The
  // modal owns its own fields and payload (issue #158).
  let editingConnection = $state<ProviderConnection | null>(null)

  let showAddKeyModal = $state(false)
  let addConnectionError = $state('')
  let showAddCustomModelModal = $state(false)
  let editingModel = $state<CustomModelData | null>(null)
  // Per-model capability editor (the model editor): one modal, pointed at
  // whichever row's tune button was pressed.
  let showCapsEditor = $state(false)
  let capsEditorProvider = $state('')
  let capsEditorModel = $state('')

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
  let showEditNodeModal = $state(false)
  let showExportKeysModal = $state(false)
  let showShareProviderModal = $state(false)
  // Everything the Share modal can offer in a multi-provider set: the custom
  // nodes (which carry their own endpoint) plus the registered providers this
  // instance actually holds a connection for. A provider with no credential is
  // not shareable — the receiver would get a row that cannot answer.
  let shareableProviders = $derived.by(() => {
    const withConnections = new Set(providerConnections.filter((c) => c.isActive !== 0).map((c) => c.provider))
    const out: Array<{ id: string; name: string; isCompatible: boolean }> = []
    for (const n of providerNodes) out.push({ id: n.id, name: n.name || n.id, isCompatible: true })
    for (const item of PROVIDER_CATALOG) {
      if (withConnections.has(item.id) || withConnections.has(item.alias || '')) {
        out.push({ id: item.id, name: item.name || item.id, isCompatible: false })
      }
    }
    return out
  })
  let showHeaderOverrides = $state(false)
  let showFreePiConnect = $state(false)
  let isFreePi = $derived(providerId === 'free-pi' || storageAlias === 'fp' || storageAlias === 'free-pi')
  let freePiConn = $derived(
    providerConnections.find((c) => c.isActive === 1) ?? providerConnections[0] ?? null
  )
  let freePiResetBusy = $state(false)
  let freePiResetResult = $state<string>('')
  // Freebuff specific state & session tracking
  let isFreebuff = $derived(
    providerId === 'freebuff' || storageAlias === 'fb' || storageAlias === 'freebuff'
  )
  // DeepSeek's credential is renewed by a browser, not by the client: the
  // site's userToken is only issued by a real sign-in, and the WAF's cookie
  // is only renewed by the browser that solves its challenge. So the renewal
  // opens a browser and waits for a human.
  let isDeepSeekWeb = $derived(providerId === 'deepseek-web')
  let renewingConnId = $state<string | null>(null)
  // The session API has to be asked about an account that can actually serve.
  // Connections are ordered by priority, and a disabled one can sort first —
  // its rejected credential reports `banned`/`unauthorized` and blanks the
  // panel while the live seat sits on the next account.
  let selectedFreebuffConnId = $state<string>('')
  let freebuffSessions = $state<Record<string, FreebuffSessionStatusResponse>>({})
  let targetFreebuffConn = $derived.by(() => {
    if (selectedFreebuffConnId) {
      const found = providerConnections.find((c) => c.id === selectedFreebuffConnId)
      if (found) return found
    }
    return providerConnections.find((c) => c.isActive === 1) ?? providerConnections[0]
  })
  let freebuffSession = $state<FreebuffSessionStatusResponse | null>(null)
  let isLoadingSession = $state(false)
  let isAuthorizingFreebuff = $state(false)
  let freebuffPollTimer = $state<ReturnType<typeof setInterval> | null>(null)
  let currentFreebuffInit = $state<{
    fingerprintId: string
    fingerprintHash: string
    expiresAt: string | number
    loginUrl: string
  } | null>(null)

  async function loadFreebuffSession() {
    if (!isFreebuff || providerConnections.length === 0) {
      freebuffSession = null
      return
    }
    const target = targetFreebuffConn
    if (!target) {
      freebuffSession = null
      return
    }
    isLoadingSession = true
    try {
      const res = await api.getFreebuffSessionStatus(target.id)
      freebuffSession = res
      if (res && target.id) {
        freebuffSessions = { ...freebuffSessions, [target.id]: res }
      }
      for (const c of providerConnections) {
        if (c.id !== target.id) {
          api.getFreebuffSessionStatus(c.id).then((st) => {
            if (st) {
              freebuffSessions = { ...freebuffSessions, [c.id]: st }
            }
          }).catch(() => {})
        }
      }
    } catch (err) {
      console.error('Failed to fetch Freebuff session status:', err)
      freebuffSession = null
    } finally {
      isLoadingSession = false
    }
  }

  function selectFreebuffAccount(connId: string) {
    selectedFreebuffConnId = connId
    loadFreebuffSession()
  }

  let sessionExpiresInMin = $derived.by(() => {
    if (!freebuffSession?.expiresAt) return null
    const exp = new Date(freebuffSession.expiresAt).getTime()
    const diffMs = exp - Date.now()
    return Math.max(0, Math.round(diffMs / 60000))
  })

  function checkIsActiveSession(modelId: string): boolean {
    if (!isFreebuff || freebuffSession?.status !== 'active' || !freebuffSession?.currentModel) {
      return false
    }
    const cur = freebuffSession.currentModel.toLowerCase().trim()
    const mid = modelId.toLowerCase().trim()
    return mid === cur || mid.endsWith('/' + cur) || cur.endsWith('/' + mid)
  }

  // Ends the active Freebuff session and re-admits it on the chosen model.
  // Freebuff serves one model per session and a session lives an hour even when
  // idle, so this is the only way to change models without waiting it out —
  // and it must stay an explicit user action (each switch spends a session).
  async function switchFreebuffModel(model: string) {
    const target = targetFreebuffConn
    const res = await api.switchFreebuffSession(model, target?.id)
    await loadFreebuffSession()
    onRefresh()
    return res
  }

  async function startFreebuffFlow() {
    try {
      isAuthorizingFreebuff = true
      oauthError = null
      callbackInput = ''
      copiedAuthUrl = false
      const init = await api.initiateFreebuff()
      currentFreebuffInit = {
        fingerprintId: init.fingerprintId,
        fingerprintHash: init.fingerprintHash,
        expiresAt: init.expiresAt,
        loginUrl: init.loginUrl
      }
      oauthAuthUrl = init.loginUrl
      showOAuthModal = true

      if (typeof window !== 'undefined' && init.loginUrl) {
        window.open(init.loginUrl, '_blank')
      }

      if (freebuffPollTimer) clearInterval(freebuffPollTimer)
      freebuffPollTimer = setInterval(async () => {
        try {
          if (!showOAuthModal) {
            if (freebuffPollTimer) {
              clearInterval(freebuffPollTimer)
              freebuffPollTimer = null
            }
            isAuthorizingFreebuff = false
            return
          }
          const res = await api.pollFreebuff(init.fingerprintId, init.fingerprintHash, init.expiresAt)
          if (res?.status === 'authorized') {
            if (freebuffPollTimer) {
              clearInterval(freebuffPollTimer)
              freebuffPollTimer = null
            }
            isAuthorizingFreebuff = false
            showOAuthModal = false
            onRefresh()
            loadFreebuffSession()
          }
        } catch {}
      }, 2500)
    } catch (err) {
      isAuthorizingFreebuff = false
      alert(`Failed to start Freebuff flow: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Load models, settings, proxy pools
  async function loadData() {
    const pid = providerId
    try {
      const [modelsData, settingsData, poolsData, aliasesData, capsData] = await Promise.all([
        fetchProviderModelsData(providerId, storageAlias),
        api.getSettings().catch((): Settings => ({})),
        api.getProxyPools().catch(() => []),
        api.getModelAliases().catch(() => ({ aliases: {} })),
        // The caps endpoint answers for compatible nodes too: a node with
        // only imported models has no static catalog, so the handler falls
        // back to the custom rows' saved flags (model_caps.go). Skipping
        // the call here left every capability chip reading all-false on a
        // custom provider, which is the one place an operator needs them.
        //
        // The second call is for the custom rows: they are stored under the
        // provider's alias ("ds"), which the handler resolves separately
        // from the provider id ("deepseek") — and a row saved under the
        // alias is absent from the id's map. Both are merged below, the
        // alias answer winning only where the id's map has nothing, so a
        // static catalog entry is never overwritten by a custom row.
        PROVIDER_CATALOG_MAP.has(providerId) || PROVIDER_CATALOG_MAP.has(storageAlias) || isCompatibleNode
          ? api.getModelCaps(providerId).catch(() => ({ caps: {} as Record<string, ModelCaps> }))
          : Promise.resolve({ caps: {} as Record<string, ModelCaps> }),
      ])
      if (pid !== providerId) return
      const capsById = capsData?.caps || {}
      // Same guard as the call above: an alias equal to the id would spend a
      // second round trip on a map we already have.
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
      settings = settingsData
      proxyPools = poolsData
      modelCaps = capsMerged

      // Suggested free models from the provider's public catalog (if configured in upstream registry).
      const fetcher = selectedCatalogItem?.modelsFetcher
      if (fetcher?.url && fetcher?.type) {
        fetchSuggestedModels(fetcher).then((list) => {
          suggestedModels = list
        })
      } else {
        suggestedModels = []
      }

      // Extract Round Robin strategy
      const strategy = settingsData?.providerStrategies?.[providerId]
      isRoundRobin = strategy?.fallbackStrategy === 'round-robin'
      stickyLimit = String(strategy?.stickyRoundRobinLimit ?? 1)

      // Extract Thinking Level
      const thinking = (settingsData as any)?.providerThinking?.[providerId]
      thinkingLevel = thinking?.mode || 'auto'
      // Extract free provider proxy & rotation settings
      if (strategy && !isSavingFreeProxy) {
        freeProxyPoolId = strategy.proxyPoolId || 'none'
        freeRotateStrategy = (strategy.rotateStrategy as 'none' | 'round-robin' | 'random') || 'none'
      }
      // Fetch quota info for each connection
      for (const c of providerConnections) {
        api.getConnectionUsage(c.id).then((usage) => {
          if (usage && !usage.error) {
            connectionQuotas[c.id] = usage
          }
        }).catch(() => {})
      }
      if (isFreebuff) {
        loadFreebuffSession()
      }
    } catch (err) {
      console.error('Failed to load provider details:', err)
    }
  }

  async function handleFreeProxyChange(newPool: string, newRotate: 'none' | 'round-robin' | 'random') {
    freeProxyPoolId = newPool
    freeRotateStrategy = newRotate
    isSavingFreeProxy = true
    try {
      const currentStrategies = { ...(settings?.providerStrategies || {}) }
      const currentStrat = { ...(currentStrategies[providerId] || {}) }
      if (newPool === 'none' || !newPool) {
        delete currentStrat.proxyPoolId
      } else {
        currentStrat.proxyPoolId = newPool
      }
      if (newRotate === 'none' || !newRotate) {
        delete currentStrat.rotateStrategy
      } else {
        currentStrat.rotateStrategy = newRotate
      }
      if (Object.keys(currentStrat).length === 0) {
        delete currentStrategies[providerId]
      } else {
        currentStrategies[providerId] = currentStrat
      }
      await api.updateSettings({ providerStrategies: currentStrategies })
      if (settings) settings.providerStrategies = currentStrategies
      savedFreeProxy = true
      setTimeout(() => (savedFreeProxy = false), 1500)
    } catch (err) {
      console.error('Failed to save proxy config:', err)
    } finally {
      isSavingFreeProxy = false
    }
  }
  function getCooldownInfo(conn: ProviderConnection): { label: string; title: string; isExhausted: boolean; isLock?: boolean } | null {
    // 1. Check modelLock_* and rateLimitedUntil across conn, conn.data, and providerSpecificData (matching upstream ⏱ {timeLeft})
    const dataObj = conn.providerSpecificData as Record<string, unknown> | undefined
    const rawData = (conn as unknown as { data?: Record<string, unknown> }).data
    const allProps = {
      ...(typeof rawData === 'object' && rawData ? rawData : {}),
      ...(typeof dataObj === 'object' && dataObj ? dataObj : {}),
      ...conn
    }
    const locks = Object.entries(allProps).filter(
      ([k, v]) => (k.startsWith('modelLock_') || k === 'rateLimitedUntil') && v && new Date(v as string).getTime() > currentTime
    )
    if (locks.length > 0) {
      let maxLock = 0
      for (const [_, v] of locks) {
        const t = new Date(v as string).getTime()
        if (t > maxLock) maxLock = t
      }
      const diff = Math.max(0, Math.floor((maxLock - currentTime) / 1000))
      const timeLeft =
        diff < 60
          ? `${diff}s`
          : diff < 3600
            ? `${Math.floor(diff / 60)}m ${diff % 60}s`
            : `${Math.floor(diff / 3600)}h ${Math.floor((diff % 3600) / 60)}m`
      return {
        label: `⏱ ${timeLeft}`,
        title: `Model rate limit lock active until ${new Date(maxLock).toLocaleTimeString()}`,
        isExhausted: false,
        isLock: true
      }
    }

    // 2. Check live quota data for exhausted models (remaining <= 0) and resetAt.
    //    A pool with total <= 0 is not an exhausted pool — it means the account
    //    has no allocation at all (Qoder credits report total 0, and its
    //    "expiresAt" is a 9999-12-31 sentinel), so counting it produced
    //    "Quota Exhausted (0%): Resets in 2912172d 1h" on a perfectly healthy
    //    connection. Only a pool that was actually granted something can run
    //    out of it.
    const usage = connectionQuotas[conn.id]
    if (usage?.quotas) {
      const quotaEntries = Object.entries(usage.quotas)
      const exhausted = quotaEntries.filter(([_, q]) => {
        const total = Number(q.total)
        if (!Number.isFinite(total) || total <= 0) return false
        return (
          (q.remainingPercentage !== undefined && Number(q.remainingPercentage) <= 0) ||
          (q.remaining !== undefined && Number(q.remaining) <= 0)
        )
      })
      if (exhausted.length > 0) {
        let earliestReset = 0
        let resetModel = ''
        for (const [m, q] of exhausted) {
          if (q.resetAt) {
            const t = new Date(q.resetAt).getTime()
            if (t > currentTime && (earliestReset === 0 || t < earliestReset)) {
              earliestReset = t
              resetModel = q.displayName || m
            }
          }
        }
        if (earliestReset > currentTime) {
          const diff = earliestReset - currentTime
          const hours = Math.floor(diff / (1000 * 60 * 60))
          const mins = Math.floor((diff % (1000 * 60 * 60)) / (1000 * 60))
          const secs = Math.floor((diff % (1000 * 60)) / 1000)
          const timeStr =
            hours >= 24
              ? `${Math.floor(hours / 24)}d ${hours % 24}h`
              : hours > 0
                ? `${hours}h ${mins}m`
                : `${mins}m ${secs}s`
          return {
            label: `Quota Exhausted (0%): Resets in ${timeStr}`,
            title: `Quota exhausted for ${resetModel}. Reset at ${new Date(earliestReset).toLocaleString()}`,
            isExhausted: true
          }
        }
      }
    }
    // 4. Check errorCode 429 or lastError indicating rate limit / quota
    const errCode = (conn as unknown as { errorCode?: number }).errorCode
    const lastErr = normalizeLastError(conn.lastError) || ''
    if (
      errCode === 429 ||
      lastErr.includes('429') ||
      lastErr.toLowerCase().includes('quota') ||
      lastErr.toLowerCase().includes('exhausted')
    ) {
      const match = lastErr.match(/Resets in ([^.]+)/i)
      if (match) {
        return {
          label: `Quota Exhausted (429): Resets in ${match[1].trim()}`,
          title: lastErr,
          isExhausted: true
        }
      }
      return {
        label: 'Quota Exhausted (429)',
        title: lastErr || 'HTTP 429 Rate Limit / Quota Exhausted',
        isExhausted: true
      }
    }

    return null
  }

  let lastLoadedProviderId = ''
  $effect(() => {
    const pid = providerId
    if (pid) {
      untrack(() => {
        if (lastLoadedProviderId !== pid) {
          lastLoadedProviderId = pid
          suggestedModels = []
          thinkingLevel = 'auto'
        }
        loadData()
      })
    }
  })

  // Strategy saves
  async function saveProviderStrategy(fallback: 'round-robin' | null, sticky: string) {
    try {
      const current = settings?.providerStrategies || {}
      const updated = { ...current }
      if (fallback === 'round-robin') {
        // Upstream saves `Number(sticky) || 3`; the entry is merged (not
        // replaced) so the proxy/rotate keys saved by the free-provider card
        // survive a round-robin toggle.
        updated[providerId] = {
          ...(updated[providerId] || {}),
          fallbackStrategy: 'round-robin',
          stickyRoundRobinLimit: Number(sticky) || 3
        }
      } else {
        delete updated[providerId]
      }
      if (settings) settings.providerStrategies = updated
      await api.updateSettings({ providerStrategies: updated })
    } catch (err) {
      console.error('Error saving provider strategy:', err)
    }
  }

  async function toggleRoundRobin() {
    isRoundRobin = !isRoundRobin
    if (isRoundRobin && !stickyLimit) {
      stickyLimit = '1'
    }
    await saveProviderStrategy(isRoundRobin ? 'round-robin' : null, stickyLimit)
  }

  async function handleStickyLimitChange() {
    if (isRoundRobin) {
      await saveProviderStrategy('round-robin', stickyLimit)
    }
  }

  async function handleThinkingChange(event: Event) {
    const select = event.target as HTMLSelectElement
    const prevLevel = thinkingLevel
    const val = select.value
    thinkingLevel = val
    const prevSettings = (settings as any)?.providerThinking
    try {
      const current = prevSettings || {}
      const updated = { ...current }
      if (val && val !== 'auto') {
        updated[providerId] = { mode: val }
      } else {
        delete updated[providerId]
      }
      await api.updateSettings({ providerThinking: updated })
      if (settings) (settings as any).providerThinking = updated
    } catch (err) {
      thinkingLevel = prevLevel
      if (settings) (settings as any).providerThinking = prevSettings
      console.error('Error saving provider thinking:', err)
    }
  }

  // Selection handlers
  function toggleSelectAll() {
    if (isAllSelected) {
      selectedConnIds = []
    } else {
      selectedConnIds = providerConnections.map((c) => c.id)
    }
  }

  function toggleSelect(id: string) {
    if (selectedConnIds.includes(id)) {
      selectedConnIds = selectedConnIds.filter((x) => x !== id)
    } else {
      selectedConnIds = [...selectedConnIds, id]
    }
  }

  async function handleDeleteSelected() {
    if (selectedConnIds.length === 0) return
    if (!confirm(`Delete ${selectedConnIds.length} selected connection(s)? This cannot be undone.`)) return
    let failed = 0
    for (const id of selectedConnIds) {
      try {
        await api.deleteConnection(id)
      } catch (e) {
        console.error('Error deleting connection:', e)
        failed++
      }
    }
    selectedConnIds = []
    onRefresh()
    if (failed > 0) {
      alert(`Deleted with ${failed} failed request(s).`)
    }
  }

  // One-by-One Health Test (upstream handleRunOneByOneTest): sequential probes
  // with a pause between them, a live summary, and a cooperative stop.
  async function runOneByOneTest() {
    if (isTestingOneByOne || providerConnections.length === 0) return

    const queued: Record<string, { state: 'queued' | 'testing' | 'success' | 'failed'; error?: string | null }> = {}
    for (const c of providerConnections) {
      queued[c.id] = { state: 'queued', error: null }
    }

    isStopTesting = false
    isStoppingOneByOne = false
    oneByOneCurrentId = null
    oneByOneStatuses = queued
    oneByOneSummary = {
      total: providerConnections.length,
      completed: 0,
      passed: 0,
      failed: 0,
      stopped: false
    }
    isTestingOneByOne = true

    let passed = 0
    let failed = 0

    try {
      for (let index = 0; index < providerConnections.length; index += 1) {
        if (isStopTesting) {
          oneByOneSummary = {
            total: providerConnections.length,
            completed: index,
            passed,
            failed,
            stopped: true
          }
          break
        }

        const conn = providerConnections[index]
        oneByOneCurrentId = conn.id
        oneByOneStatuses = { ...oneByOneStatuses, [conn.id]: testingStatus() }

        try {
          const res = await api.testConnection(conn.id)
          if (res?.valid) {
            passed += 1
          } else {
            failed += 1
          }
          oneByOneStatuses = { ...oneByOneStatuses, [conn.id]: probeOutcomeFrom(res) }
        } catch (err) {
          failed += 1
          oneByOneStatuses = { ...oneByOneStatuses, [conn.id]: probeOutcomeFromError(err) }
        }

        oneByOneSummary = {
          total: providerConnections.length,
          completed: index + 1,
          passed,
          failed,
          stopped: false
        }

        if (index < providerConnections.length - 1) {
          await new Promise((r) => setTimeout(r, ONE_BY_ONE_DELAY_MS))
        }
      }
    } finally {
      oneByOneCurrentId = null
      isTestingOneByOne = false
      isStoppingOneByOne = false
      isStopTesting = false
      onRefresh()
    }
  }

  function stopOneByOneTest() {
    if (!isTestingOneByOne) return
    isStopTesting = true
    isStoppingOneByOne = true
  }

  // Per-row refresh: probe one account straight from its row instead of
  // opening the edit modal. Reuses the one-by-one badge state so the row
  // shows the live testing/success/failed indicator for free.
  async function refreshOneConnection(conn: ProviderConnection) {
    if (!canProbeRow(isTestingOneByOne, oneByOneStatuses[conn.id])) return
    oneByOneStatuses = { ...oneByOneStatuses, [conn.id]: testingStatus() }
    try {
      const res = await api.testConnection(conn.id)
      oneByOneStatuses = { ...oneByOneStatuses, [conn.id]: probeOutcomeFrom(res) }
    } catch (err) {
      oneByOneStatuses = { ...oneByOneStatuses, [conn.id]: probeOutcomeFromError(err) }
    } finally {
      onRefresh()
    }
  }

  /**
   * Renew one DeepSeek Web connection's credential.
   *
   * A browser opens and waits for the sign-in, so the operator has to be
   * there for it. The credential that comes back is written to the row, so
   * there is nothing to paste.
   */
  async function renewDeepSeekCredential(conn: ProviderConnection) {
    if (renewingConnId) return
    renewingConnId = conn.id
    try {
      await api.renewDeepSeekCredential(conn.id)
      alert('The credential was renewed.')
      onRefresh()
    } catch (err) {
      alert(`The renewal failed: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      renewingConnId = null
    }
  }

  // Priority reordering.
  // Single server-side transactional call instead of two independent PUTs:
  // a partial failure between those two writes left two rows sharing a
  // priority, and a stable sort over tied priorities made every later click a
  // literal no-op — the pair became permanently un-reorderable through the UI.
  // The in-flight flag also stops a second click from firing a swap computed
  // from the same stale list (last-write-wins, so the list appeared frozen).
  async function swapPriority(idx: number, delta: -1 | 1) {
    const conn = providerConnections[idx]
    if (!conn || reorderingConnId) return
    const target = providerConnections[idx + delta]
    if (!target) return

    reorderingConnId = conn.id
    try {
      await api.reorderConnection(conn.id, delta < 0 ? 'up' : 'down')
      onRefresh()
    } catch (err) {
      alert(`Reorder failed: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      reorderingConnId = null
    }
  }

  // Single connection toggling & deleting
  async function toggleConnectionActive(conn: ProviderConnection) {
    try {
      await api.updateConnection(conn.id, { isActive: conn.isActive === 1 ? 0 : 1 })
      onRefresh()
    } catch (err) {
      alert(`Toggle failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  async function handleDeleteConnection(conn: ProviderConnection) {
    if (!confirm(`Delete connection "${formatEmailLabel(conn.name || conn.id, $emailPrivacy)}"? This cannot be undone.`)) return
    try {
      await api.deleteConnection(conn.id)
      onRefresh()
    } catch (err) {
      alert(`Delete failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Per-row proxy badge (upstream ConnectionRow) — see proxyBadge.ts.
  function proxyBadgeFor(conn: ProviderConnection) {
    return proxyBadgeInfo(conn, proxyPools)
  }

  // Proxy assignment
  // The payload carries the binding in both places: upstream stores it under
  // providerSpecificData.proxyPoolId, while this backend's proxy resolver reads
  // the top-level field.
  function proxyAssignmentPayload(poolId: string | null) {
    return {
      proxyPoolId: poolId,
      providerSpecificData: { proxyPoolId: poolId }
    }
  }

  async function assignProxyPool(conn: ProviderConnection, poolId: string | null) {
    activeProxyDropdownId = null
    updatingProxyConnId = conn.id
    try {
      await api.updateConnection(conn.id, proxyAssignmentPayload(poolId))
      onRefresh()
    } catch (err) {
      alert(`Failed to update proxy: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      updatingProxyConnId = null
    }
  }

  // Upstream applies bulk proxy changes to every connection of the provider,
  // regardless of the checkbox selection.
  //
  // Cancel sets the abort flag and the loop stops on the next iteration, so
  // closing the modal no longer leaves requests firing in the background. The
  // running counter is shown in the modal: with 100+ connections a sequential
  // loop is slow enough that the previous label-less "Applying..." read as a
  // hang.
  async function applyProxyAssignments(assignments: Array<{ id: string; poolId: string | null }>) {
    isApplyingProxy = true
    applyProxyAbort = false
    applyProxyDone = 0
    let failed = 0
    try {
      for (const assignment of assignments) {
        if (applyProxyAbort) break
        try {
          await api.updateConnection(assignment.id, proxyAssignmentPayload(assignment.poolId))
        } catch {
          failed++
        }
        applyProxyDone++
      }
      onRefresh()
      showApplyProxyModal = false
      if (applyProxyAbort) {
        alert(`Cancelled after ${applyProxyDone} of ${assignments.length} connection(s).`)
      } else if (failed > 0) {
        alert(`Updated with ${failed} failed request(s).`)
      }
    } finally {
      isApplyingProxy = false
      applyProxyAbort = false
    }
  }

  function cancelApplyProxy() {
    if (isApplyingProxy) {
      applyProxyAbort = true
      return
    }
    showApplyProxyModal = false
  }

  async function handleApplyProxyPool(poolId: string | null) {
    await applyProxyAssignments(
      providerConnections.map((c) => ({ id: c.id, poolId }))
    )
  }

  async function handleApplyProxyRotate() {
    if (activeProxyPools.length === 0) {
      alert('No active proxy pools available.')
      return
    }
    // One-to-one (rotate): connection i gets active pool i, wrapping around.
    await applyProxyAssignments(
      providerConnections.map((c, i) => ({
        id: c.id,
        poolId: activeProxyPools[i % activeProxyPools.length].id
      }))
    )
  }

  // Edit connection modal. Every field, the probe and the payload live in
  // EditConnectionModal; this only decides when it opens and who refreshes.
  function openEditConnection(conn: ProviderConnection) {
    editingConnection = conn
  }

  async function saveEditingConnection(payload: ConnectionUpdate) {
    if (!editingConnection) return
    await api.updateConnection(editingConnection.id, payload)
    editingConnection = null
    onRefresh()
  }

  // MiniMax Code lease: probe the desktop broker, then create a connection
  // that borrows its sign-in. The broker's own code is shown verbatim, so an
  // operator is told to sign in to the desktop app rather than "something
  // went wrong".
  async function handleLeaseConnect() {
    isLeaseConnecting = true
    leaseError = ''
    try {
      const status = await api.minimaxLeaseStatus(providerId)
      if (!status.found) {
        leaseError = status.message || 'Could not reach the MiniMax Code desktop app'
        return
      }
      const res = await api.minimaxLeaseConnect(providerId)
      if (!res.success) {
        leaseError = 'Could not create the lease connection'
        return
      }
      onRefresh()
    } catch (err) {
      leaseError = err instanceof Error ? err.message : 'Could not reach the MiniMax Code desktop app'
    } finally {
      isLeaseConnecting = false
    }
  }
  // Add Connection Button flow
  async function handleAddConnectionClick() {
    if (providerId === 'antigravity' || providerId === 'agy-acp') {
      const riskKey = providerId === 'agy-acp' ? 'agcpy_risk_confirmed' : 'ag_risk_confirmed'
      const confirmed = typeof window !== 'undefined' && localStorage.getItem(riskKey) === 'true'
      if (!confirmed) {
        showRiskNoticeModal = true
      } else {
        openGoogleConsumerOAuth()
      }
    } else if (providerId === 'freebuff') {
      startFreebuffFlow()
    } else if (isClineOAuth) {
      openClineOAuth()
    } else if (isPKCEOAuth) {
      openPKCEOAuth()
    } else if (isAuthCodeOAuth) {
      openAuthCodeOAuth()
    } else if (isCustomOAuth) {
      openCustomOAuth()
    } else if (providerId === 'free-pi') {
      showFreePiConnect = true
    } else if (providerId === 'kiro') {
      openKiroOAuth()
    } else if (isDeviceOAuth) {
      // Device-code providers (qoder, grok-cli, github, kilocode, kimi,
      // codebuddy-*) have no authorize endpoint to redirect to: the backend
      // mints a PKCE/nonce pair locally and hands back a verification URL to
      // open, then polls for the token. Without this branch they fell through
      // to openGenericOAuth and the user was asked to paste a token by hand
      // instead of getting the login page — isDeviceOAuth was computed but
      // never read, and openDeviceOAuth was never called.
      openDeviceOAuth()
    } else if (isSpecialOAuth) {
      openSpecialOAuth()
    } else if (isOAuth) {
      openGenericOAuth()
    } else {
      showAddKeyModal = true
    }
  }

  function confirmRiskAndProceed() {
    if (typeof window !== 'undefined') {
      localStorage.setItem(providerId === 'agy-acp' ? 'agcpy_risk_confirmed' : 'ag_risk_confirmed', 'true')
    }
    showRiskNoticeModal = false
    openGoogleConsumerOAuth()
  }

  // antigravity and agy-acp share the Google consumer OAuth client; each
  // exchanges into its own provider's connection rows.
  async function openGoogleConsumerOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    try {
      const redirectUri = loopbackCallback()
      // Behind a reverse proxy the dashboard origin carries no listener port,
      // so the browser would send the code to localhost:80/443 where nothing
      // listens. Ask the gateway to pin the loopback redirect to its own port;
      // its /callback page records the code and the modal polls it back
      // cross-origin through /api/oauth/callback-result.
      const behindProxy = !['localhost', '127.0.0.1', '[::1]'].includes(window.location.hostname)
      const res =
        providerId === 'agy-acp'
          ? await api.getAGYACPAuthorizeUrl(redirectUri, behindProxy)
          : await api.getAntigravityAuthorizeUrl(redirectUri, behindProxy)
      oauthAuthUrl = res.authUrl || res.url || res.redirectUrl
      if (res.state) {
        rememberPending({
          state: res.state,
          redirectUri: res.redirectUri || redirectUri,
        })
      }
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  async function openPKCEOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    try {
      // Codex cannot use the dashboard callback: OpenAI only accepts the
      // redirect URI registered for the Codex CLI client.
      // Claude's public client only registers loopback callbacks, so a custom
      // domain /callback is refused ("Redirect URI ... is not supported").
      const cb =
        providerId === 'codex'
          ? CODEX_REDIRECT_URI
          : providerId === 'claude'
            ? loopbackCallback()
            : dashboardCallback()
      const res = await api.pkceAuthorize(
        providerId,
        providerId === 'gitlab'
          ? {
              redirectUri: cb,
              baseUrl: gitlabBaseUrl.trim() || undefined,
              clientId: gitlabClientId.trim() || undefined,
            }
          : { redirectUri: cb }
      )
      oauthAuthUrl = res.url || res.authUrl
      pkceCodeVerifier = res.codeVerifier || ''
      pkceState = res.state || ''
      pkceRedirectUri = res.redirectUri || cb
      if (providerId === 'codex') {
        await startCodexLoopback()
      }
      rememberPending({
        state: pkceState,
        verifier: pkceCodeVerifier,
        redirectUri: pkceRedirectUri,
        extra: {
          state: pkceState,
          baseUrl: gitlabBaseUrl.trim(),
          clientId: gitlabClientId.trim(),
          clientSecret: gitlabClientSecret.trim(),
        },
      })
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Codex redirects the browser to a fixed loopback port, so the server needs
  // that listener running before the popup opens — otherwise the callback dies
  // on a closed port and the login can never complete.
  async function startCodexLoopback() {
    stopCodexPoll()
    const proxy = await api.codexStartProxy({
      appPort: window.location.port || (window.location.protocol === 'https:' ? '443' : '80'),
      state: pkceState,
      codeVerifier: pkceCodeVerifier,
      redirectUri: CODEX_REDIRECT_URI,
    })
    if (!proxy.success) {
      throw new Error(
        proxy.reason === 'port_busy'
          ? 'Port 1455 is in use; close the conflicting process and retry'
          : 'Could not start the local login listener',
      )
    }
    codexPollTimer = setInterval(pollCodexStatus, 1500)
  }

  async function pollCodexStatus() {
    try {
      const res = await api.codexPollStatus(pkceState)
      if (res.status === 'done') {
        stopCodexPoll()
        showOAuthModal = false
        onRefresh()
      } else if (res.status === 'error') {
        stopCodexPoll()
        oauthError = res.error || 'Authorization failed'
      } else if (res.status === 'unknown') {
        // The server no longer tracks this login. Stop polling, but say so:
        // silently freezing the modal on "Waiting for popup authorization…"
        // leaves the user with a login that can never finish and no way to
        // tell that apart from simply being slow.
        stopCodexPoll()
        oauthError = 'The local login listener is no longer running. Close this window and click Login again.'
      }
    } catch {
      // Biarkan polling berikutnya mencoba lagi.
    }
  }

  function stopCodexPoll() {
    if (codexPollTimer) {
      clearInterval(codexPollTimer)
      codexPollTimer = null
    }
  }

  // Dismissing the modal abandons the login, so any loopback listener and
  // poll loop it started have to be released with it.
  function closeOAuthModal() {
    showOAuthModal = false
    stopDevicePoll()
    stopCodexPoll()
    kiroSocialCodeVerifier = ''
    if (providerId === 'codex') {
      void api.codexStopProxy().catch(() => {})
    }
  }

  async function openAuthCodeOAuth() {
    oauthError = null
    callbackInput = ''
    try {
      let captchaProof: string | undefined
      if (providerId === 'autoclaw') {
        autoclawCaptchaBusy = true
        showOAuthModal = true
        await tick()
        try {
          const config = await api.autoclawCaptchaConfig()
          if (config.enabled && config.region && config.prefix && config.sceneId && autoclawCaptchaHost) {
            captchaProof = await runAutoclawCaptcha(config as AutoclawCaptchaConfig, autoclawCaptchaHost)
          }
        } finally {
          autoclawCaptchaBusy = false
        }
      }
      const res = providerId === 'autoclaw'
        ? await api.autoclawAuthorize(dashboardCallback(), captchaProof)
        : await api.authcodeAuthorize(providerId, dashboardCallback())
      oauthAuthUrl = res.url || res.authUrl
      pkceState = res.state || ''
      pkceRedirectUri = res.redirectUri || ''
      autoclawDeviceId = typeof (res as unknown as { deviceId?: unknown }).deviceId === 'string' ? (res as unknown as { deviceId: string }).deviceId : ''
      pkceCodeVerifier = ''
      rememberPending({ state: pkceState, redirectUri: pkceRedirectUri, extra: { state: pkceState } })
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  async function openCustomOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    try {
      const res = await api.customAuthorize(providerId as 'trae' | 'windsurf' | 'zed', dashboardCallback())
      oauthAuthUrl = res.url || res.authUrl
      customState = res.state || res.loginTraceId || ''
      customVerifier = res.codeVerifier || ''
      customSystemId = res.systemId || ''
      pkceRedirectUri = res.redirectUri || ''
      rememberPending({
        state: customState,
        verifier: customVerifier,
        redirectUri: pkceRedirectUri,
        extra: { state: customState, systemId: customSystemId },
      })
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }
  function resetKiroMethod() {
    kiroMethod = null
    kiroIdcStartUrl = ''
    kiroIdcRegion = 'us-east-1'
    kiroApiKey = ''
    kiroApiKeyRegion = 'us-east-1'
    kiroRefreshToken = ''
    kiroCliProxyJson = ''
    kiroSocialAuthUrl = ''
    kiroSocialCodeVerifier = ''
    kiroSocialCallback = ''
  }

  async function openKiroOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    stopDevicePoll()
    resetKiroMethod()
    showOAuthModal = true
  }

  async function startKiroDeviceFlow(authMethod: 'builder-id' | 'idc') {
    oauthError = null
    copiedAuthUrl = false
    stopDevicePoll()
    isConnecting = true
    try {
      const res = await api.deviceStart(
        'kiro',
        authMethod === 'idc'
          ? { startUrl: kiroIdcStartUrl.trim(), region: kiroIdcRegion.trim() || 'us-east-1', authMethod: 'idc' }
          : { authMethod: 'builder-id' }
      )
      oauthAuthUrl = res.verification_uri_complete || res.verification_uri || ''
      deviceUserCode = res.user_code || ''
      deviceCode = res.device_code || ''
      deviceSession = res.session || {}
      deviceInterval = res.interval && res.interval > 0 ? res.interval : 5
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank')
      }
      pollDeviceOnce()
      devicePollTimer = setInterval(pollDeviceOnce, deviceInterval * 1000)
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  async function submitKiroApiKey() {
    if (!kiroApiKey.trim()) {
      oauthError = 'Enter your Kiro/CodeWhisperer API key'
      return
    }
    oauthError = null
    isConnecting = true
    try {
      await api.kiroApiKey(kiroApiKey.trim(), kiroApiKeyRegion.trim() || 'us-east-1')
      showOAuthModal = false
      resetKiroMethod()
      onRefresh()
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  async function submitKiroImport() {
    if (!kiroRefreshToken.trim()) {
      oauthError = 'Enter the refresh token from Kiro IDE'
      return
    }
    oauthError = null
    isConnecting = true
    try {
      await api.kiroImport(kiroRefreshToken.trim())
      showOAuthModal = false
      resetKiroMethod()
      onRefresh()
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  async function submitKiroCliProxyImport() {
    if (!kiroCliProxyJson.trim()) {
      oauthError = 'Paste CLIProxyAPI auth JSON'
      return
    }
    oauthError = null
    isConnecting = true
    try {
      await api.kiroImportCliProxy(kiroCliProxyJson.trim())
      showOAuthModal = false
      resetKiroMethod()
      onRefresh()
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  async function startKiroAutoImport() {
    oauthError = null
    isConnecting = true
    try {
      const res = await api.kiroAutoImport()
      if (res?.found && res?.refreshToken) {
        kiroRefreshToken = res.refreshToken as string
      } else {
        oauthError = (res as { error?: string })?.error || 'No token detected on this host'
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  async function startKiroSocial(provider: 'google' | 'github') {
    oauthError = null
    kiroSocialAuthUrl = ''
    kiroSocialCodeVerifier = ''
    kiroSocialCallback = ''
    isConnecting = true
    try {
      const res = await api.kiroSocialAuthorize(provider)
      kiroSocialAuthUrl = res.authUrl || res.url || ''
      kiroSocialCodeVerifier = res.codeVerifier || ''
      if (typeof window !== 'undefined' && kiroSocialAuthUrl) {
        window.open(kiroSocialAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  async function submitKiroSocialCallback() {
    const raw = kiroSocialCallback.trim()
    if (!raw) {
      oauthError = 'Paste the callback URL / code from the browser'
      return
    }
    // Accept a full kiro:// callback URL or a bare code (upstream
    // KiroSocialOAuthModal parity: code + state query params).
    let code = raw
    try {
      const url = new URL(raw)
      const errParam = url.searchParams.get('error')
      if (errParam) {
        oauthError = url.searchParams.get('error_description') || errParam
        return
      }
      code = url.searchParams.get('code') || raw
    } catch {
      // Not a URL — treat the input as a bare code.
    }
    if (!code) {
      oauthError = 'No authorization code found in the callback URL'
      return
    }
    oauthError = null
    isConnecting = true
    try {
      await api.kiroSocialExchange(code, kiroSocialCodeVerifier, kiroMethod === 'social-github' ? 'github' : 'google')
      showOAuthModal = false
      resetKiroMethod()
      onRefresh()
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }


  let isPollingDevice = $state(false)

  async function clearFreePiSession() {
    if (!freePiConn || freePiResetBusy) return
    freePiResetBusy = true
    freePiResetResult = ''
    try {
      const res = await api.freePiResetSession(freePiConn.id)
      freePiResetResult = res.released
        ? 'Cleared your other sessions — you can start a new one now.'
        : 'No other session was running.'
    } catch (err) {
      freePiResetResult = err instanceof Error ? err.message : String(err)
    } finally {
      freePiResetBusy = false
    }
  }

  async function openDeviceOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    stopDevicePoll()
    try {
      const res = await api.deviceStart(providerId)
      oauthAuthUrl = res.verification_uri_complete || res.verification_uri || ''
      deviceUserCode = res.user_code || ''
      deviceCode = res.device_code || ''
      deviceSession = res.session || {}
      deviceInterval = res.interval && res.interval > 0 ? res.interval : 5
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank')
      }
      devicePollTimer = setInterval(pollDeviceOnce, deviceInterval * 1000)
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
      showOAuthModal = true
    }
  }

  async function pollDeviceOnce() {
    if (!showOAuthModal || !deviceCode || isPollingDevice) return
    isPollingDevice = true
    try {
      const res = await api.devicePoll(providerId, deviceCode, deviceSession)
      if (res?.interval && res.interval > deviceInterval) {
        deviceInterval = res.interval
        if (devicePollTimer) {
          clearInterval(devicePollTimer)
          devicePollTimer = setInterval(pollDeviceOnce, deviceInterval * 1000)
        }
      }
      if (res?.status === 'authorized') {
        stopDevicePoll()
        showOAuthModal = false
        onRefresh()
      } else if (res?.status === 'error') {
        stopDevicePoll()
        oauthError = res?.error || 'Authorization failed'
      }
    } catch {
      // Biarkan polling berikutnya mencoba lagi.
    } finally {
      isPollingDevice = false
    }
  }

  function stopDevicePoll() {
    if (devicePollTimer) {
      clearInterval(devicePollTimer)
      devicePollTimer = null
    }
    deviceUserCode = ''
    deviceCode = ''
  }

  function openSpecialOAuth() {
    // cursor (import/auto-import), kimchi (browser token), xiaomi-mimo (ECDH).
    // gitlab PAT & iflow cookie reuse the generic modal + special submit.
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    specialToken = ''
    specialExtra = ''
    specialBaseUrl = ''
    customVerifier = ''
    oauthAuthUrl = ''
    if (providerId === 'kimchi' || providerId === 'xiaomi-mimo') {
      openSpecialAuthorize()
      return
    }
    showOAuthModal = true
  }

  async function openSpecialAuthorize() {
    try {
      const cb = dashboardCallback()
      const res = providerId === 'kimchi'
        ? await api.kimchiAuthorize(cb)
        : await api.mimoAuthorize(cb)
      oauthAuthUrl = res.url || res.authUrl
      customVerifier = (res as { codeVerifier?: string }).codeVerifier || ''
      rememberPending({
        state: (res as { state?: string }).state || '',
        verifier: customVerifier || undefined,
      })
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank')
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
      showOAuthModal = true
    }
  }

  async function cursorAutoImportNow() {
    oauthError = null
    isConnecting = true
    try {
      const res = await api.cursorAutoImport()
      if (!res || (res as { error?: string })?.error || !(res as { success?: boolean })?.success) {
        oauthError = (res as { error?: string })?.error || 'Auto-import failed. Make sure Cursor IDE is installed and signed in on this host.'
      } else {
        showOAuthModal = false
        onRefresh()
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  function dashboardOrigin(): string {
    if (typeof window !== 'undefined' && window.location?.origin) return window.location.origin
    return 'http://localhost:20130'
  }

  function openGenericOAuth() {
    // No generic authorize endpoint: never redirect to Google/Antigravity.
    // Show the modal with manual-token import instructions instead.
    oauthError = null
    oauthAuthUrl = ''
    callbackInput = ''
    copiedAuthUrl = false
    clineCodeVerifier = ''
    clineRedirectUri = ''
    showOAuthModal = true
  }

  async function openClineOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    try {
      const res = await api.getClineAuthorizeUrl(providerId, dashboardCallback())
      oauthAuthUrl = res.url || res.authUrl
      clineCodeVerifier = res.codeVerifier || ''
      clineRedirectUri = res.redirectUri || ''
      rememberPending({ state: res.state || '', verifier: clineCodeVerifier, redirectUri: clineRedirectUri })
      showOAuthModal = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  function copyAuthUrl() {
    if (!oauthAuthUrl) return
    copyToClipboard(oauthAuthUrl)
    copiedAuthUrl = true
    setTimeout(() => (copiedAuthUrl = false), 2000)
  }

  async function submitManualCallback() {
    const raw = callbackInput.trim()
    isConnecting = true
    oauthError = null
    try {
      if (providerId === 'freebuff') {
        // Direct manual token input
        if (raw && !raw.includes('http') && !raw.includes('auth_code=') && raw.length >= 24 && !raw.includes('/')) {
          await api.createConnection({
            provider: 'freebuff',
            authType: 'oauth',
            name: 'Freebuff (manual)',
            apiKey: raw,
          })
          if (freebuffPollTimer) {
            clearInterval(freebuffPollTimer)
            freebuffPollTimer = null
          }
          isAuthorizingFreebuff = false
          showOAuthModal = false
          onRefresh()
          loadFreebuffSession()
          return
        }

        // Immediate poll verification
        if (currentFreebuffInit) {
          const res = await api.pollFreebuff(
            currentFreebuffInit.fingerprintId,
            currentFreebuffInit.fingerprintHash,
            currentFreebuffInit.expiresAt
          )
          if (res?.status === 'authorized') {
            if (freebuffPollTimer) {
              clearInterval(freebuffPollTimer)
              freebuffPollTimer = null
            }
            isAuthorizingFreebuff = false
            showOAuthModal = false
            onRefresh()
            loadFreebuffSession()
            return
          } else if (res?.status === 'pending') {
            oauthError = 'Status is still pending. If the Freebuff tab opened on the /onboard page, finish the onboarding step in that tab, then click Check & Connect again.'
          } else if (res?.status === 'expired') {
            oauthError = 'The authorization session has expired. Close this modal and click Authorize Freebuff CLI again.'
          } else {
            oauthError = `Status: ${res?.status || 'pending'}. Make sure the browser login is complete.`
          }
        } else {
          oauthError = 'The Freebuff session has not been started yet. Click Authorize Freebuff CLI again.'
        }
        return
      }

      if (!raw) return
      let code = raw.trim()
      let redirectUri: string | undefined
      if (code.includes('code=')) {
        try {
          const u = new URL(code)
          code = u.searchParams.get('code') || code
          redirectUri = `${u.origin}${u.pathname}`
        } catch {
          const match = code.match(/code=([^&]+)/)
          if (match) code = decodeURIComponent(match[1])
        }
      }
      while (code.includes('%')) {
        try {
          const decoded = decodeURIComponent(code)
          if (decoded === code) break
          code = decoded
        } catch {
          break
        }
      }
      if (isClineOAuth) {
        if (!clineCodeVerifier) {
          oauthError = 'The authorization session has not been started yet. Close this modal and click Log in again.'
          return
        }
        try {
          const res = await api.clineExchange(providerId, code, clineCodeVerifier, redirectUri || clineRedirectUri || undefined)
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (isPKCEOAuth) {
        if (!pkceCodeVerifier) {
          oauthError = 'The authorization session has not been started yet. Close this modal and click Log in again.'
          return
        }
        try {
          const res = await api.pkceExchange({
            provider: providerId,
            code,
            codeVerifier: pkceCodeVerifier,
            redirectUri: redirectUri || pkceRedirectUri || undefined,
            state: pkceState || undefined,
            baseUrl: providerId === 'gitlab' ? gitlabBaseUrl.trim() || undefined : undefined,
            clientId: providerId === 'gitlab' ? gitlabClientId.trim() || undefined : undefined,
            clientSecret: providerId === 'gitlab' ? gitlabClientSecret.trim() || undefined : undefined,
          })
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (providerId === 'autoclaw') {
        try {
          const res = await api.autoclawExchange({
            code,
            redirectUri: redirectUri || pkceRedirectUri || undefined,
            state: pkceState || undefined,
            deviceId: autoclawDeviceId || undefined,
          })
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (isAuthCodeOAuth) {
        try {
          const res = await api.authcodeExchange({
            provider: providerId,
            code,
            redirectUri: redirectUri || pkceRedirectUri || undefined,
            state: pkceState || undefined,
          })
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (isCustomOAuth) {
        if (!raw) return
        try {
          const res = await api.customExchange(providerId as 'trae' | 'windsurf' | 'zed', {
            code: raw,
            state: customState || undefined,
            codeVerifier: customVerifier || undefined,
            systemId: customSystemId || undefined,
          })
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (isSpecialOAuth) {
        const tok = (specialToken || callbackInput).trim()
        if (!tok && providerId !== 'cursor') {
          oauthError = 'Tempel token / callback terlebih dahulu.'
          return
        }
        try {
          let res: { success?: boolean; status?: string; error?: string } | null = null
          if (providerId === 'cursor') {
            if (!tok || !specialExtra.trim()) {
              oauthError = 'Enter the access token and machine ID.'
              return
            }
            res = await api.cursorImport(tok, specialExtra.trim())
          } else if (providerId === 'kimchi') {
            res = await api.kimchiExchange(tok)
          } else if (providerId === 'xiaomi-mimo') {
            if (!customVerifier) {
              oauthError = 'The authorization session has not been started yet. Close this modal and click Log in again.'
              return
            }
            res = await api.mimoExchange(tok, customVerifier)
          }
          if (!res || res?.error || (res.status && res.status === 'error')) {
            oauthError = res?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (providerId === 'gitlab' && specialToken.trim()) {
        // GitLab PAT mode (disamping OAuth PKCE).
        try {
          const res = await api.gitlabPAT(specialToken.trim(), specialBaseUrl.trim() || undefined)
          if (!res || (res as { error?: string })?.error || !(res as { success?: boolean })?.success) {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (providerId === 'iflow' && specialToken.trim()) {
        // iFlow cookie mode (disamping OAuth authcode).
        try {
          const res = await api.iflowCookie(specialToken.trim())
          if (!res || (res as { error?: string })?.error || !(res as { success?: boolean })?.success) {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (providerId !== 'antigravity' && providerId !== 'agy-acp') {
        if (raw.includes('code=') || raw.includes('http')) {
          oauthError = `Direct OAuth login is not supported for ${providerName}. Paste an access token / refresh token instead.`
          return
        }
        try {
          const res = await api.importOAuthToken(providerId, raw)
          if (!res || (res as { error?: string })?.error) {
            oauthError = (res as { error?: string })?.error || 'Token import failed'
          } else {
            showOAuthModal = false
            onRefresh()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      let pending = null
      try {
        pending = matchPending(loadPendings(window.localStorage), providerId, '')
      } catch {
        pending = null
      }
      const exchangeRedirectUri = redirectUri || pending?.redirectUri || loopbackCallback()
      const res =
        providerId === 'agy-acp'
          ? await api.agyACPExchange(code, exchangeRedirectUri, pending?.state)
          : await api.antigravityExchange(code, exchangeRedirectUri, pending?.state)
      if (res?.success === false || (res as { error?: string })?.error) {
        oauthError = (res as { error?: string })?.error || 'Authorization failed'
      } else {
        showOAuthModal = false
        onRefresh()
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }

  // Model actions
  function copyModelId(modelId: string) {
    const level = resolveThinkingSuffix(modelId)
    const full = `${displayAlias()}/${modelId}${level ? `(${level})` : ''}`
    copyToClipboard(full)
    copiedModelId = modelId
    setTimeout(() => (copiedModelId = null), 2000)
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
        await api.saveCustomModel(
          customModelKeyFor(storageAlias, stored.id, stored.type),
          buildEditedRow(stored, {
            caps: { vision: false, reasoning: false, jailbreak: false, ...caps },
            contextWindow: limits?.contextWindow ?? 0,
            maxOutput: limits?.maxOutput ?? 0,
            extraBody,
          }),
        )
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

  async function handleAddKeyConnection(payload: CreateConnectionPayload) {
    addConnectionError = ''
    try {
      await api.createConnection({
        ...payload,
        provider: payload.provider || providerId,
        name: payload.name || `${providerName} Key`
      })
      showAddKeyModal = false
      onRefresh()
    } catch (err) {
      // Upstream keeps the modal open and shows the error inline.
      addConnectionError = err instanceof Error ? err.message : String(err)
    }
  }

  function openAddKeyModal() {
    addConnectionError = ''
    showAddKeyModal = true
  }

  async function handleDeleteProviderNode(nodeId: string) {
    if (!confirm('Delete custom provider endpoint and all attached credentials?')) return
    try {
      await api.deleteProviderNode(nodeId)
      onBack()
      onRefresh()
    } catch (err) {
      alert(`Delete failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Upstream parity: PUT /api/provider-nodes/[id] then refresh the node list.
  //
  // A changed URL suffix renames the provider id, and this page is routed by
  // that id — so a rename has to navigate to the new one or the user lands on a
  // node that no longer exists.
  async function handleSaveEditedNode(data: {
    name: string
    prefix: string
    apiType?: string
    baseUrl: string
    urlSuffix: string
    limits: ProviderNodeLimitsPatch
  }) {
    if (!selectedNode) return
    const previousId = selectedNode.id
    try {
      const res = await api.updateProviderNode(previousId, {
        name: data.name,
        prefix: data.prefix,
        ...(selectedNode.type === 'openai-compatible' && data.apiType ? { apiType: data.apiType } : {}),
        baseUrl: data.baseUrl,
        urlSuffix: data.urlSuffix || undefined
      })
      // The id the server answered with, which differs from the one we sent when the
      // URL suffix changed. The policy is written against that id: the limits columns
      // live on the node's own row, so an edited suffix moves them, and a write aimed
      // at the old id would leave the node looking unlimited.
      const savedId = res?.node?.id || previousId
      try {
        const saved = await api.setProviderNodeLimits(savedId, data.limits)
        selectedNode = { ...selectedNode, id: savedId, limits: saved.limits }
      } catch (err) {
        alert(
          `Provider node saved, but its capacity limits did not: ${err instanceof Error ? err.message : String(err)}`,
        )
      }
      showEditNodeModal = false
      if (savedId !== previousId) {
        onSelectProvider?.(savedId)
      }
      onRefresh()
    } catch (err) {
      alert(`Save failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Compatible nodes: upstream CompatibleModelsSection handlers.
  //
  // The prefix a model id is published under, not the provider's internal id.
  // Upstream (providers/[id]/page.js:217) resolves it as
  // `isCompatible ? (providerNode?.prefix || providerId) : providerAlias`,
  // where providerAlias is the registry alias ("oc" for opencode). Returning
  // the raw id here published "opencode/nemotron-3-ultra-free" where the
  // gateway serves "oc/nemotron-3-ultra-free", so the copy button handed out
  // an id the router does not resolve. The published prefix is what
  // /v1/models serves, so it is what a copied id has to be.
  function displayAlias(): string {
    return providerDisplayPrefix(providerId, selectedNode, selectedCatalogItem?.modelPrefix)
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

  // Port of upstream ConnectionRow's secondaryDisplayName: the email when the
  // stored name differs from it, otherwise the displayName when that differs.
  // The Qoder device flow stores name === email, so the displayName ("Luqmanul
  // Hakim") is what upstream shows underneath — the same reason our card used to
  // show the email twice over.
  function secondaryConnLabel(c: {
    name?: string | null
    email?: string | null
    displayName?: string | null
  }): string {
    const name = c.name?.trim() ?? ''
    const email = c.email?.trim() ?? ''
    const display = c.displayName?.trim() ?? ''
    if (name && email && name !== email) return email
    if (name && display && name !== display) return display
    return ''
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

<div class="flex min-w-0 flex-col gap-6 px-1 sm:gap-8 sm:px-0">
  <!-- 0. Header: Back button + Provider Icon & Name -->
  <div class="min-w-0">
    <button
      type="button"
      onclick={onBack}
      class="inline-flex items-center gap-1 text-sm text-text-muted hover:text-primary transition-colors mb-4 cursor-pointer"
    >
      <span class="material-symbols-outlined text-lg">arrow_back</span>
      Back to Providers
    </button>

    <div class="flex min-w-0 items-center justify-between gap-3 sm:gap-4">
      <div class="flex min-w-0 items-center gap-3 sm:gap-4">
        <div
          class="flex size-12 shrink-0 items-center justify-center rounded-lg"
          style="background-color: {providerColor}15;"
        >
          <ProviderIcon
            id={providerId}
            apiType={selectedNode?.apiType}
            size="lg"
            class="border-transparent bg-transparent"
          />
        </div>

        <div class="min-w-0">
          <div class="flex items-center gap-3 flex-wrap">
            <h1 class="truncate text-2xl font-semibold tracking-tight sm:text-3xl">
              {providerName}
            </h1>
            {#if providerWebsite}
              <a
                href={providerWebsite}
                target="_blank"
                rel="noopener noreferrer"
                class="text-xs text-primary hover:underline inline-flex items-center gap-1"
              >
                <span class="material-symbols-outlined text-sm">open_in_new</span>
                {providerWebsiteLabel}
              </a>
            {/if}
          </div>
          <div class="flex items-center gap-2 flex-wrap">
            <p class="text-text-muted">
              {providerConnections.length} connection{providerConnections.length === 1 ? '' : 's'}
            </p>
            {#if isProviderAllDisabled}
              <Badge variant="default" size="sm">
                <span class="flex items-center gap-1">
                  <PauseCircle class="w-3 h-3" />
                  Disabled
                </span>
              </Badge>
            {/if}
          </div>
        </div>
      </div>

      {#if providerConnections.length > 0}
        <div class="flex shrink-0 items-center gap-2 self-center ml-auto">
          <Toggle
            size="sm"
            checked={isProviderActive}
            onChange={handleToggleProvider}
            title={isProviderActive ? 'Disable all connections for this provider' : 'Enable all connections for this provider'}
          />
        </div>
      {/if}
    </div>
  </div>

  <!-- Claude prompt-cache window: a billing knob that belongs on the provider page. -->
  {#if providerId === 'claude'}
    <ClaudeCacheTtl />
  {/if}

  <!-- 1. Risk Notice (for OAuth / subscription providers) -->
  {#if hasRiskNotice}
    <div class="flex items-center gap-2 px-3 py-2 rounded-lg bg-yellow-500/10 border border-yellow-500/30">
      <span class="material-symbols-outlined text-[16px] text-yellow-500 mt-0.5 shrink-0">warning</span>
      <p class="text-xs text-red-600 dark:text-yellow-400 leading-relaxed">
        ⚠️ Risk Notice: This provider uses a subscription/OAuth session not officially licensed for proxy/router use. Account may be restricted or banned. Use at your own risk.
      </p>
    </div>
  {/if}

  <!-- 1b. Provider notice from upstream registry (apiKeyUrl → Get API Key button) -->
  {#if providerNoticeText}
    <div class="flex flex-col gap-2 rounded-lg border border-blue-500/30 bg-blue-500/10 px-3 py-2 sm:flex-row sm:items-center">
      <span class="material-symbols-outlined text-[16px] text-blue-500 shrink-0">info</span>
      <p class="min-w-0 flex-1 text-xs leading-relaxed text-blue-600 dark:text-blue-400">{providerNoticeText}</p>
      {#if providerNoticeApiKeyUrl}
        <a
          href={providerNoticeApiKeyUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="inline-flex justify-center rounded bg-blue-500 px-2 py-1 text-xs font-medium text-white transition-colors hover:bg-blue-600 sm:py-0.5"
        >
          Get API Key →
        </a>
      {/if}
    </div>
  {/if}

  <!-- 2. Compatible Node details (if custom node) — upstream parity: endpoint line + Add API Key / Edit / Delete -->
  {#if selectedNode}
    <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
      <div class="mb-4 flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
        <div class="min-w-0">
          <h2 class="text-lg font-semibold">
            {isAnthropicCompatibleNode ? 'Anthropic Compatible Details' : 'OpenAI Compatible Details'}
          </h2>
          <p class="break-all text-sm text-text-muted">
            {isAnthropicCompatibleNode
              ? `Messages API · ${(selectedNode.baseUrl || '').replace(/\/$/, '')}/messages`
              : `${isResponsesNode ? 'Responses API' : 'Chat Completions'} · ${(selectedNode.baseUrl || '').replace(/\/$/, '')}/${isResponsesNode ? 'responses' : 'chat/completions'}`}
          </p>
        </div>
        <div class="grid grid-cols-1 gap-2 sm:flex sm:items-center">
          <button
            type="button"
            onclick={openAddKeyModal}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
          >
            <span class="material-symbols-outlined text-[18px]">add</span>
            Add API Key
          </button>
          <button
            type="button"
            onclick={() => (showExportKeysModal = true)}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
          >
            <span class="material-symbols-outlined text-[18px]">download</span>
            Export Keys
          </button>
          <button
            type="button"
            onclick={() => (showShareProviderModal = true)}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
          >
            <span class="material-symbols-outlined text-[18px]">link</span>
            Share
          </button>
          <button
            type="button"
            onclick={() => (showEditNodeModal = true)}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
          >
            <span class="material-symbols-outlined text-[18px]">edit</span>
            Edit
          </button>
          <button
            type="button"
            onclick={() => handleDeleteProviderNode(selectedNode!.id)}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
          >
            <span class="material-symbols-outlined text-[18px]">delete</span>
            Delete
          </button>
        </div>
      </div>
      <!-- Status only: the policy is edited in the node's dialog (the same fields as
           Name and Base URL there), so this line answers "what is this node allowed"
           without turning the page into a form. -->
      <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-text-muted">
        <span class="font-medium text-text-main">Capacity</span>
        <span class="font-mono">{nodeLimitsSummary(nodeLimitsDraftOf(selectedNode.limits ?? null))}</span>
        {#if selectedNode.limits}
          <span class="text-text-subtle">·</span>
          <span class="font-mono">{nodeLimitsUsageSummary(selectedNode.limits)}</span>
          {#if selectedNode.limits.expired}
            <Badge tone="error">Contract ended</Badge>
          {:else if selectedNode.limits.tokenQuota > 0 && selectedNode.limits.usedTokens >= selectedNode.limits.tokenQuota}
            <Badge tone="error">Quota spent</Badge>
          {/if}
        {/if}
      </div>
    </div>
  {/if}

  {#if isNoAuth}
    <!-- Free Provider: NoAuthProxyCard -->
    <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6 flex flex-col gap-4">
      <div class="flex items-start gap-3">
        <span class="material-symbols-outlined text-[20px] text-primary mt-0.5">lock_open</span>
        <div class="flex-1 min-w-0">
          <p class="text-sm font-medium text-text-main">No authentication required</p>
          <p class="text-xs text-text-muted mt-0.5">
            This provider is ready to use. Optionally route requests through a proxy pool to bypass IP-based limits.
          </p>
        </div>
        {#if savedFreeProxy}
          <span class="px-2 py-0.5 rounded text-xs bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border border-emerald-500/30">
            Saved
          </span>
        {/if}
      </div>

      <!-- Proxy Pool Selector -->
      <div class="flex flex-col gap-1.5">
        <label for="free-proxy-pool" class="text-sm font-medium text-text-main">Proxy Pool</label>
        <select
          id="free-proxy-pool"
          value={freeProxyPoolId}
          onchange={(e) => handleFreeProxyChange(e.currentTarget.value, freeRotateStrategy)}
          disabled={isSavingFreeProxy || freeRotateStrategy !== 'none'}
          class="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-sm text-text-main focus:outline-none focus:border-primary disabled:opacity-50 cursor-pointer"
        >
          <option value="none">None (direct)</option>
          {#each activeProxyPools as pool}
            <option value={pool.id}>{pool.name}</option>
          {/each}
        </select>
        {#if freeRotateStrategy !== 'none'}
          <p class="text-xs text-text-muted">
            Pool selector is ignored when rotation is active — all active pools are used.
          </p>
        {/if}
      </div>

      <!-- Rotation Strategy -->
      <div class="flex flex-col gap-1.5">
        <span class="text-sm font-medium text-text-main">Rotation Strategy</span>
        <div class="flex items-center gap-2 flex-wrap">
          <button
            type="button"
            onclick={() => handleFreeProxyChange(freeProxyPoolId, 'none')}
            class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer {freeRotateStrategy === 'none'
              ? 'bg-primary text-white border-primary'
              : 'bg-surface-2 text-text-main border-border hover:bg-surface-3'}"
          >
            None (single pool)
          </button>
          <button
            type="button"
            onclick={() => handleFreeProxyChange(freeProxyPoolId, 'round-robin')}
            disabled={activeProxyPools.length < 2}
            class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed {freeRotateStrategy === 'round-robin'
              ? 'bg-primary text-white border-primary'
              : 'bg-surface-2 text-text-main border-border hover:bg-surface-3'}"
          >
            Round-robin
          </button>
          <button
            type="button"
            onclick={() => handleFreeProxyChange(freeProxyPoolId, 'random')}
            disabled={activeProxyPools.length < 2}
            class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed {freeRotateStrategy === 'random'
              ? 'bg-primary text-white border-primary'
              : 'bg-surface-2 text-text-main border-border hover:bg-surface-3'}"
          >
            Random
          </button>
        </div>
        {#if activeProxyPools.length < 2}
          <p class="text-xs text-text-muted">
            Need at least 2 active proxy pools for rotation.
          </p>
        {/if}
      </div>

      <!-- A no-auth provider sends requests too, so its outbound headers are
           just as fixable as an authenticated provider's. This is a deliberate
           fork-side addition, not upstream parity: at decolua/9router
           5ae63d22, CustomConfigCard.js returns null when the provider has no
           registry builtins and no saved override, so a no-auth provider with
           neither shows no card there. The free lanes are exactly where a
           vendor's UA gate bites hardest, so the button is offered here. -->
      <div class="flex items-center gap-2 border-t border-border-subtle pt-4">
        <button
          type="button"
          onclick={() => (showHeaderOverrides = true)}
          class="inline-flex h-7 items-center gap-1.5 rounded-[8px] px-3 text-xs font-medium text-text-muted transition-colors hover:bg-surface-2 hover:text-text-main"
        >
          <span class="material-symbols-outlined text-[18px]" aria-hidden="true">tune</span>
          Custom headers
        </button>
        <p class="text-xs text-text-muted">
          Override headers this provider sends upstream.
        </p>
      </div>
    </div>
  {:else}
  <!-- 3. Connections Card -->
  <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
    <!-- Header -->
    <div class="mb-4 flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
      <h2 class="text-lg font-semibold">Connections</h2>
      <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:gap-4">
        {#if selectedConnIds.length > 0}
          <button
            type="button"
            onclick={handleDeleteSelected}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-red-500/10 hover:bg-red-500/20 text-red-600 dark:text-red-400 border border-red-500/30 h-7 px-3 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">delete</span>
            Delete Selected ({selectedConnIds.length})
          </button>
        {/if}

        {#if providerConnections.length > 0 && proxyPools.length > 0}
          <button
            type="button"
            onclick={() => (showApplyProxyModal = true)}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] disabled:opacity-50 disabled:cursor-not-allowed bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">lan</span>
            Apply Proxy
          </button>
        {/if}

        <button
          type="button"
          onclick={runOneByOneTest}
          disabled={isTestingOneByOne || providerConnections.length === 0}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] disabled:opacity-50 disabled:cursor-not-allowed bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px]"
        >
          <span class="material-symbols-outlined text-[18px] {isTestingOneByOne ? 'animate-spin text-primary' : ''}">sync</span>
          {isTestingOneByOne ? 'Testing Connection One-by-One...' : 'Test Connection One-by-One'}
        </button>

        {#if isTestingOneByOne}
          <button
            type="button"
            onclick={stopOneByOneTest}
            disabled={isStoppingOneByOne}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] disabled:opacity-50 disabled:cursor-not-allowed bg-transparent hover:bg-surface-2 text-text-muted hover:text-text-main h-7 px-3 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">stop</span>
            {isStoppingOneByOne ? 'Stopping...' : 'Stop'}
          </button>
        {/if}

        <div class="flex flex-wrap items-center gap-2">
          <span class="text-xs text-text-muted font-medium">Round Robin</span>
          <button
            type="button"
            role="switch"
            aria-label="Toggle Round Robin"
            aria-checked={isRoundRobin}
            onclick={toggleRoundRobin}
            class="relative inline-flex shrink-0 cursor-pointer rounded-full transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-brand-500/30 {isRoundRobin ? 'bg-brand-500' : 'bg-surface-3'} w-11 h-6"
          >
            <span
              class="pointer-events-none inline-block rounded-full bg-white shadow-sm transform transition duration-200 ease-in-out {isRoundRobin ? 'translate-x-5' : 'translate-x-0.5'} size-5 mt-0.5"
            ></span>
          </button>
          {#if isRoundRobin}
            <div class="flex items-center gap-1.5">
              <span class="text-xs text-text-muted">Sticky:</span>
              <input
                type="number"
                min="1"
                bind:value={stickyLimit}
                onchange={handleStickyLimitChange}
                placeholder="1"
                class="w-14 px-2 py-1 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary"
              />
            </div>
          {/if}

          <button
            type="button"
            onclick={() => (showHeaderOverrides = true)}
            class="inline-flex h-7 items-center gap-1.5 rounded-[8px] px-3 text-xs font-medium text-text-muted transition-colors hover:bg-surface-2 hover:text-text-main"
          >
            <span class="material-symbols-outlined text-[18px]" aria-hidden="true">tune</span>
            Custom headers
          </button>
        </div>
      </div>
    </div>

    <!-- One-by-One summary (upstream parity) -->
    {#if oneByOneSummary}
      <div class="mb-4 rounded-lg border border-black/10 bg-black/[0.02] px-3 py-2 text-xs text-text-muted dark:border-white/10 dark:bg-white/[0.03]">
        <div class="flex flex-wrap items-center gap-3">
          <span>Total: {oneByOneSummary.total}</span>
          <span>Completed: {oneByOneSummary.completed}</span>
          <span>Passed: {oneByOneSummary.passed}</span>
          <span>Failed: {oneByOneSummary.failed}</span>
          {#if oneByOneSummary.stopped}
            <span class="text-amber-600 dark:text-amber-400">Stopped</span>
          {/if}
          {#if isTestingOneByOne && oneByOneCurrentId}
            <span>
              Running: {formatEmailLabel(providerConnections.find((conn) => conn.id === oneByOneCurrentId)?.name || oneByOneCurrentId, $emailPrivacy)}
            </span>
          {/if}
        </div>
      </div>
    {/if}

    <!-- Select All Checkbox & Sensor Email Toggle -->
    {#if providerConnections.length > 0}
      <div class="mb-3 flex items-center justify-between gap-2 border-b border-black/[0.03] pb-2 dark:border-white/[0.03]">
        <label class="flex cursor-pointer items-center gap-1.5 text-xs text-text-muted hover:text-primary">
          <input
            type="checkbox"
            checked={isAllSelected}
            onchange={toggleSelectAll}
            class="h-3.5 w-3.5 rounded border-gray-300 text-primary focus:ring-primary cursor-pointer"
          />
          Select All
        </label>

        <!-- Sensor Email Toggle Button -->
        <button
          type="button"
          onclick={() => emailPrivacy.toggle()}
          class="flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs transition-colors cursor-pointer {$emailPrivacy ? 'border-brand-500/40 bg-brand-500/10 text-brand-500 font-medium' : 'border-border-subtle bg-surface text-text-muted hover:text-text-main hover:bg-surface-2'}"
          title={$emailPrivacy ? 'Tampilkan email lengkap' : 'Sensor / sembunyikan email'}
        >
          <span class="material-symbols-outlined text-[15px]">
            {$emailPrivacy ? 'visibility_off' : 'visibility'}
          </span>
          <span>{$emailPrivacy ? 'Email Disensor' : 'Sensor Email'}</span>
        </button>
      </div>
    {/if}

    <!-- Connection tabs: Active / Error / Banned. Every connection belongs to
         exactly one tab; banned connections are excluded from Error. -->
    <div class="flex gap-1 border border-border rounded-lg bg-surface px-1 py-1 sm:px-2">
      <button
        type="button"
        onclick={() => (connTab = 'active')}
        class="px-3 py-1.5 text-xs font-medium rounded-md transition-colors {connTab === 'active'
          ? 'bg-primary text-white shadow-[var(--shadow-warm)]'
          : tabCounts.active === 0
            ? 'text-text-muted/40 pointer-events-none'
            : 'text-text-main hover:text-text-main hover:bg-surface-2'}"
        disabled={tabCounts.active === 0}
      >
        Active <span class="ml-1">{tabCounts.active}</span>
      </button>
      <button
        type="button"
        onclick={() => (connTab = 'error')}
        class="px-3 py-1.5 text-xs font-medium rounded-md transition-colors {connTab === 'error'
          ? 'bg-red-500/10 text-red-600 dark:text-red-400 shadow-[var(--shadow-warm)]'
          : tabCounts.error === 0
            ? 'text-text-muted/40 pointer-events-none'
            : 'text-text-main hover:text-text-main hover:bg-surface-2'}"
        disabled={tabCounts.error === 0}
      >
        Error <span class="ml-1">{tabCounts.error}</span>
      </button>
      <button
        type="button"
        onclick={() => (connTab = 'banned')}
        class="px-3 py-1.5 text-xs font-medium rounded-md transition-colors {connTab === 'banned'
          ? 'bg-orange-500/10 text-orange-600 dark:text-orange-400 shadow-[var(--shadow-warm)]'
          : tabCounts.banned === 0
            ? 'text-text-muted/40 pointer-events-none'
            : 'text-text-main hover:text-text-main hover:bg-surface-2'}"
        disabled={tabCounts.banned === 0}
      >
        <span class="material-symbols-outlined text-[14px] mr-1">block</span>
        Banned <span class="ml-1">{tabCounts.banned}</span>
      </button>
    </div>

    <!-- Connections List -->
      {#if tabConnections.length === 0}
      <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div class="flex items-center gap-3">
          <div class="inline-flex items-center justify-center w-9 h-9 rounded-full bg-primary/10 text-primary shrink-0">
            <span class="material-symbols-outlined text-[18px]">{isOAuth ? 'lock' : 'key'}</span>
          </div>
          <div class="min-w-0">
            <p class="text-sm text-text-muted">No connections yet</p>
            {#if hasDualAuthModes}
              <p class="text-xs text-text-muted">
                Choose {oauthButtonLabel} or {apiKeyButtonLabel}.
              </p>
            {/if}
          </div>
        </div>
        <div class="flex gap-2">
        {#if providerId === 'freebuff'}
          <button
            type="button"
            onclick={startFreebuffFlow}
            disabled={isAuthorizingFreebuff}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">vpn_key</span>
            {isAuthorizingFreebuff ? 'Polling Authorization...' : 'Authorize Freebuff CLI'}
          </button>
        {:else if providerId === 'antigravity' || providerId === 'agy-acp'}
          <button
            type="button"
            onclick={handleAddConnectionClick}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">login</span>
            Connect Google Account
          </button>
        {:else if providerId === 'kiro'}
          <button
            type="button"
            onclick={handleAddConnectionClick}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">login</span>
            Connect Kiro
          </button>
        {:else if hasDualAuthModes}
          <button
            type="button"
            onclick={handleAddConnectionClick}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">lock</span>
            {oauthButtonLabel}
          </button>
          <button
            type="button"
            onclick={openAddKeyModal}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">key</span>
            {apiKeyButtonLabel}
          </button>
        {:else}
          <button
            type="button"
            onclick={handleAddConnectionClick}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">add</span>
            Add Connection
          </button>
        {/if}
        </div>
      </div>
    {:else}
      <!-- relative z-50: the open row proxy dropdown paints a fixed inset-0
           click-away backdrop over the whole viewport, which otherwise swallows
           the first click on any priority chevron. -->
      <div class="relative z-50 flex min-w-0 flex-col divide-y divide-black/[0.03] dark:divide-white/[0.03] max-h-[500px] overflow-y-auto pr-1">
        {#each tabConnections as conn, idx (conn.id)}
          {@const isFirst = idx === 0}
          {@const isLast = idx === providerConnections.length - 1}
          {@const isSelected = selectedConnIds.includes(conn.id)}
          {@const status = oneByOneStatuses[conn.id]}
          {@const specificData = conn.providerSpecificData as Record<string, unknown> | undefined}
          {@const assignedPoolId = (typeof specificData?.proxyPoolId === 'string' ? specificData.proxyPoolId : null)}
          {@const proxyBadge = proxyBadgeFor(conn)}
          {@const lastErr = normalizeLastError(conn.lastError || status?.error) || ''}
          {@const priorityNum = conn.priority ?? idx + 1}
          {@const isConnActive = conn.isActive === 1}
          {@const cooldownInfo = getCooldownInfo(conn)}
          <!-- badgeFor owns the precedence between the live probe and the
               connection's persisted testStatus; the markup below only renders
               the verdict it returns. -->
          {@const connBadge = badgeFor(status, conn.testStatus, lastErr)}
          {#if tabMatches(conn)}
          <div class="flex min-w-0 items-stretch">
            <!-- Multi-select checkbox -->
            <div class="flex shrink-0 items-center pl-1 sm:pl-2">
              <input
                type="checkbox"
                checked={isSelected}
                onchange={() => toggleSelect(conn.id)}
                class="h-4 w-4 rounded border-gray-300 text-primary focus:ring-primary cursor-pointer"
              />
            </div>

            <!-- Connection Row Content -->
            <div class="flex-1 min-w-0">
              <div class="group flex min-w-0 flex-col gap-3 rounded-lg p-2 transition-colors hover:bg-black/[0.02] dark:hover:bg-white/[0.02] sm:flex-row sm:items-center sm:justify-between">
                <!-- Left info -->
                <div class="flex min-w-0 flex-1 items-start gap-2 sm:items-center sm:gap-3">
                  <!-- Reorder buttons. z-[60] sits above the row proxy
                       dropdown's fixed inset-0 click-away backdrop (z-40): a
                       positioned backdrop paints above unpositioned content, so
                       without this the first chevron click after opening a
                       dropdown is always swallowed. -->
                  <div class="relative z-[60] flex shrink-0 flex-col">
                    <button
                      type="button"
                      disabled={isFirst || !!reorderingConnId}
                      title={isFirst ? 'Already first' : 'Move up'}
                      onclick={() => swapPriority(idx, -1)}
                      class="p-1 rounded disabled:opacity-40 {isFirst || reorderingConnId ? 'text-text-muted/30 cursor-not-allowed' : 'hover:bg-sidebar text-text-muted hover:text-primary cursor-pointer'}"
                    >
                      <span class="material-symbols-outlined text-sm">keyboard_arrow_up</span>
                    </button>
                    <button
                      type="button"
                      disabled={isLast || !!reorderingConnId}
                      title={isLast ? 'Already last' : 'Move down'}
                      onclick={() => swapPriority(idx, 1)}
                      class="p-1 rounded disabled:opacity-40 {isLast || reorderingConnId ? 'text-text-muted/30 cursor-not-allowed' : 'hover:bg-sidebar text-text-muted hover:text-primary cursor-pointer'}"
                    >
                      <span class="material-symbols-outlined text-sm">keyboard_arrow_down</span>
                    </button>
                  </div>

                  <!-- Lock icon -->
                  <span class="material-symbols-outlined shrink-0 text-base text-text-muted">lock</span>

                  <!-- Title & badges -->
                  <div class="flex-1 min-w-0">
                    <div class="flex items-center gap-2 flex-wrap">
                      <p class="text-sm font-medium truncate">
                        {formatEmailLabel(conn.name || conn.email || (conn.authType === 'oauth' ? 'OAuth Account' : 'API Key Slot'), $emailPrivacy)}
                      </p>
                      {#if providerId === 'mistral'}
                        {#if specificData?.usageLane === 'vibe' || (conn.name && conn.name.toLowerCase().includes('vibe'))}
                          <span class="inline-flex items-center gap-1 rounded font-semibold bg-purple-500/10 text-purple-600 dark:text-purple-400 border border-purple-500/20 px-1.5 py-0.5 text-[10px]">
                            VIBE CODE
                          </span>
                        {:else if specificData?.usageLane === 'api' || (conn.name && conn.name.toLowerCase().includes('api'))}
                          <span class="inline-flex items-center gap-1 rounded font-semibold bg-blue-500/10 text-blue-600 dark:text-blue-400 border border-blue-500/20 px-1.5 py-0.5 text-[10px]">
                            API PAYG
                          </span>
                        {/if}
                      {/if}
                    </div>
                    <!-- Secondary label: upstream ConnectionRow shows the email
                         under a name, or the displayName when the stored name is
                         the email (which is what the Qoder device flow writes). -->
                    {#if secondaryConnLabel(conn)}
                      <p class="truncate text-xs text-text-muted">{formatEmailLabel(secondaryConnLabel(conn), $emailPrivacy)}</p>
                    {/if}
                    <div class="mt-1 flex min-w-0 flex-wrap items-center gap-1.5 sm:gap-2">
                      {#if connBadge === 'queued'}
                        <span
                          class="inline-flex items-center gap-1.5 rounded-full font-semibold bg-surface-2 text-text-muted px-2 py-0.5 text-[10px]"
                          title="Waiting for its turn"
                        >
                          <span class="size-1.5 rounded-full bg-text-muted/50"></span>
                          queued
                        </span>
                      {:else if connBadge === 'testing'}
                        <span class="inline-flex items-center gap-1.5 rounded-full font-semibold bg-blue-500/10 text-blue-600 dark:text-blue-400 px-2 py-0.5 text-[10px]">
                          <span class="material-symbols-outlined text-[10px] animate-spin">progress_activity</span>
                          testing
                        </span>
                      {:else if connBadge === 'error'}
                        <span
                          class="inline-flex items-center gap-1.5 rounded-full font-semibold bg-red-500/10 text-red-600 dark:text-red-400 px-2 py-0.5 text-[10px]"
                          title={status?.state === 'failed' && status.error ? `failed: ${status.error}` : undefined}
                        >
                          <span class="size-1.5 rounded-full bg-red-500"></span>
                          error
                        </span>
                      {:else}
                        <span
                          class="inline-flex items-center gap-1.5 rounded-full font-semibold bg-green-500/10 text-green-600 dark:text-green-400 px-2 py-0.5 text-[10px]"
                          title={status?.state === 'success' ? 'last probe passed' : undefined}
                        >
                          <span class="size-1.5 rounded-full bg-green-500"></span>
                          active
                        </span>
                      {/if}
                      <!-- Cooldown & Exhausted Quota badge with live timer -->
                      {#if cooldownInfo}
                        {#if cooldownInfo.isLock}
                          <span class="text-xs text-orange-500 font-mono" title={cooldownInfo.title}>
                            {cooldownInfo.label}
                          </span>
                        {:else}
                          <span
                            class="inline-flex items-center gap-1 rounded-full font-semibold px-2 py-0.5 text-[10px] border {cooldownInfo.isExhausted
                              ? 'bg-rose-500/10 text-rose-600 dark:text-rose-400 border-rose-500/30'
                              : 'bg-amber-500/10 text-amber-600 dark:text-amber-400 border-amber-500/30'}"
                            title={cooldownInfo.title}
                          >
                            <span class="material-symbols-outlined text-[12px] animate-pulse">hourglass_top</span>
                            {cooldownInfo.label}
                          </span>
                        {/if}
                      {/if}

                      <!-- Auth type badge -->
                      <span class="inline-flex items-center gap-1.5 rounded-full font-semibold bg-surface-2 text-text-muted px-2 py-0.5 text-[10px]">
                        {conn.authType === 'oauth' ? 'OAuth' : 'API Key'}
                      </span>
                      <!-- Codex plan badge: display-only, the resolved tier the
                           router ranks on (token claim first, stored value
                           second). Absent when the tier is unknown — the badge
                           never guesses. -->
                      {#if providerId === 'codex'}
                        {@const codexPlan = planLabel(typeof specificData?.chatgptPlanType === 'string' ? specificData.chatgptPlanType : null)}
                        {#if codexPlan}
                          <span
                            data-codex-plan-badge
                            class="inline-flex items-center gap-1 rounded-full font-semibold px-2 py-0.5 text-[10px] bg-brand-500/10 text-brand-600 dark:text-brand-400 border border-brand-500/25"
                            title="ChatGPT plan this connection is seated on"
                          >
                            {codexPlan}
                          </span>
                        {/if}
                      {/if}
                      <!-- Freebuff Session status badge -->
                      {#if isFreebuff}
                        {@const fbSess = freebuffSessions[conn.id]}
                        {@const boundModel = fbSess?.currentModel || (specificData?.freebuffModel as string) || (specificData?.assignedModel as string)}
                        {#if fbSess?.status === 'active' || boundModel}
                          <span
                            class="inline-flex items-center gap-1 rounded-full font-semibold px-2 py-0.5 text-[10px] bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border border-emerald-500/20"
                            title="Active session bound to {boundModel}"
                          >
                            <span>🔒</span>
                            <span class="font-mono">{boundModel}</span>
                          </span>
                        {:else if fbSess?.status === 'queued'}
                          <span
                            class="inline-flex items-center gap-1 rounded-full font-semibold px-2 py-0.5 text-[10px] bg-amber-500/10 text-amber-600 dark:text-amber-400 border border-amber-500/20"
                            title="Waiting in queue"
                          >
                            <span>⏳</span> queued
                          </span>
                        {:else if fbSess?.status === 'banned'}
                          <span
                            class="inline-flex items-center gap-1 rounded-full font-semibold px-2 py-0.5 text-[10px] bg-red-500/10 text-red-600 dark:text-red-400 border border-red-500/20"
                            title="Account banned"
                          >
                            <span>🚫</span> banned
                          </span>
                        {:else if fbSess}
                          <span
                            class="inline-flex items-center gap-1 rounded-full font-normal px-2 py-0.5 text-[10px] bg-surface-2 text-text-muted border border-border/50"
                            title="No active session held"
                          >
                            no session
                          </span>
                        {/if}
                      {/if}
                      <!-- Proxy badge (upstream: green when the bound pool is active,
                           red when bound to a missing/inactive pool or a legacy proxy) -->
                      {#if proxyBadge.hasAnyProxy}
                        <span
                          class="inline-flex items-center gap-1.5 rounded-full font-semibold px-2 py-0.5 text-[10px] {proxyBadge.variant === 'success'
                            ? 'bg-green-500/10 text-green-600 dark:text-green-400'
                            : 'bg-red-500/10 text-red-600 dark:text-red-400'}"
                          title={proxyBadge.displayText}
                        >
                          <span class="size-1.5 rounded-full {proxyBadge.variant === 'success' ? 'bg-green-500' : 'bg-red-500'}"></span>
                          Proxy
                        </span>
                      {/if}
                      <!-- Last error tooltip -->
                      {#if lastErr && lastErr !== 'Provider test not supported'}
                        {@const isModelScoped = Boolean(conn.lastErrorModel)}
                        {@const isHealthy = connBadge !== 'error'}
                        <div
                          class="flex items-center gap-1 min-w-0 max-w-full sm:max-w-[360px]"
                          title={isModelScoped ? `[${conn.lastErrorModel}] ${lastErr}` : lastErr}
                        >
                          {#if isModelScoped}
                            <span class="font-mono text-[11px] text-text-muted shrink-0">[{conn.lastErrorModel}]</span>
                          {/if}
                          <span class="truncate text-xs {isHealthy ? 'text-text-muted' : 'text-red-500'}">
                            {lastErr.length > 50 ? lastErr.slice(0, 50) + '...' : lastErr}
                          </span>
                        </div>
                      {/if}

                      <!-- Priority tag -->
                      <span class="text-xs text-text-muted">#{priorityNum}</span>
                    </div>
                    <!-- Error message block -->
                    {#if lastErr && lastErr !== 'Provider test not supported' && (status?.state === 'failed' || conn.testStatus === 'failed' || conn.testStatus === 'error')}
                      <div class="mt-1.5 flex items-start gap-1.5 text-xs text-red-500 bg-red-500/10 px-2.5 py-1.5 rounded-md border border-red-500/20 max-w-full">
                        <span class="material-symbols-outlined text-sm shrink-0 mt-0.5">error</span>
                        <span class="break-words font-medium leading-relaxed">
                          {#if conn.lastErrorModel}
                            <span class="font-mono text-[11px] mr-1">[{conn.lastErrorModel}]</span>
                          {/if}
                          {lastErr}
                        </span>
                      </div>
                    {/if}
                    <!-- Proxy detail line: pool/legacy label, masked endpoint, no_proxy -->
                    {#if proxyBadge.hasAnyProxy}
                      <div class="mt-1 flex min-w-0 flex-wrap items-center gap-2">
                        <span
                          class="max-w-full truncate text-[11px] text-text-muted sm:max-w-[420px]"
                          title={proxyBadge.displayText}
                        >
                          {proxyBadge.displayText}
                        </span>
                        {#if proxyBadge.maskedProxyUrl}
                          <code
                            class="max-w-full truncate rounded bg-black/5 px-1 py-0.5 font-mono text-[10px] text-text-muted dark:bg-white/5 sm:max-w-[260px]"
                          >
                            {proxyBadge.maskedProxyUrl}
                          </code>
                        {/if}
                        {#if proxyBadge.noProxyText}
                          <span
                            class="max-w-full truncate text-[11px] text-text-muted sm:max-w-[320px]"
                            title={proxyBadge.noProxyText}
                          >
                            no_proxy: {proxyBadge.noProxyText}
                          </span>
                        {/if}
                      </div>
                    {/if}
                  </div>
                </div>

                <!-- Right actions -->
                <div class="flex w-full items-center justify-between gap-2 sm:w-auto sm:justify-end">
                  <!-- The proxy picker stays a control of its own: it is a
                       two-tap choice between pools, not a verb. Everything that
                       runs and is done moved into one menu, because four to five
                       labelled buttons in a row left the connection name almost
                       no width (issue #224). -->
                  <div class="grid flex-1 grid-flow-col auto-cols-fr gap-1 sm:flex sm:flex-none">
                    <!-- Proxy dropdown -->
                    <div class="relative">
                      <button
                        type="button"
                        onclick={(e) => {
                          e.stopPropagation()
                          if (activeProxyDropdownId === conn.id) {
                            activeProxyDropdownId = null
                          } else {
                            activeProxyDropdownId = conn.id
                            const rect = e.currentTarget.getBoundingClientRect()
                            dropdownPos = {
                              top: rect.bottom + 4,
                              right: Math.max(8, window.innerWidth - rect.right)
                            }
                          }
                        }}
                        disabled={updatingProxyConnId === conn.id}
                        class="flex w-full flex-col items-center rounded px-2 py-1 transition-colors hover:bg-black/5 dark:hover:bg-white/5 disabled:opacity-60 {proxyBadge.hasAnyProxy ? 'text-primary' : 'text-text-muted hover:text-primary'} cursor-pointer"
                      >
                        <span class="material-symbols-outlined text-[18px] {updatingProxyConnId === conn.id ? 'animate-spin' : ''}">
                          {updatingProxyConnId === conn.id ? 'progress_activity' : 'lan'}
                        </span>
                        <span class="text-[10px] leading-tight">Proxy</span>
                      </button>

                      {#if activeProxyDropdownId === conn.id}
                        <!-- Backdrop -->
                        <div
                          class="fixed inset-0 z-[80]"
                          onclick={() => (activeProxyDropdownId = null)}
                          role="presentation"
                        ></div>
                        <div
                          class="fixed z-[85] max-w-[78vw] min-w-[180px] rounded-lg border border-border bg-bg py-1 shadow-lg"
                          style="top: {dropdownPos.top}px; right: {dropdownPos.right}px;"
                        >
                          {#if proxyPools.length === 0}
                            <div class="px-3 py-2 text-xs text-text-muted">
                              <p>No proxy pools available.</p>
                              <a
                                href="/dashboard/proxypools"
                                class="mt-1.5 inline-flex items-center gap-1 font-medium text-primary hover:underline"
                              >
                                <span class="material-symbols-outlined text-sm">add</span>
                                Create proxy pool
                              </a>
                            </div>
                          {:else}
                            <button
                              type="button"
                              onclick={() => assignProxyPool(conn, null)}
                              class="flex w-full items-center px-3 py-1.5 text-xs hover:bg-surface-2 transition-colors cursor-pointer {!assignedPoolId ? 'text-primary font-medium' : 'text-text-main'}"
                            >
                              None
                            </button>
                            {#each proxyPools as pool}
                              <button
                                type="button"
                                onclick={() => assignProxyPool(conn, pool.id)}
                                class="flex w-full items-center gap-2 px-3 py-1.5 text-xs hover:bg-surface-2 transition-colors cursor-pointer {assignedPoolId === pool.id ? 'text-primary font-medium' : 'text-text-main'}"
                              >
                                <span class="truncate">{pool.name}</span>
                                {#if !pool.isActive}
                                  <span class="text-[10px] text-text-muted shrink-0">(inactive)</span>
                                {/if}
                              </button>
                            {/each}
                          {/if}
                        </div>
                      {/if}
                    </div>
                    <Menu
                      label="Actions for this connection"
                      triggerIcon="more_horiz"
                      hideLabel
                      minWidth="13rem"
                    >
                      {#if isFreebuff}
                        <MenuItem
                          label="Manage session"
                          icon="lock_clock"
                          onSelect={() => selectFreebuffAccount(conn.id)}
                        />
                        <div class="my-1 border-t border-border-subtle" role="separator"></div>
                      {/if}

                      <MenuItem
                        label="Refresh"
                        icon="sync"
                        disabled={isTestingOneByOne || status?.state === 'testing'}
                        onSelect={() => refreshOneConnection(conn)}
                      />
                      {#if isDeepSeekWeb}
                        <MenuItem
                          label="Renew credential"
                          icon="lock_reset"
                          disabled={renewingConnId === conn.id}
                          onSelect={() => renewDeepSeekCredential(conn)}
                        />
                      {/if}
                      <MenuItem label="Edit" icon="edit" onSelect={() => openEditConnection(conn)} />

                      {#if appealUrl(conn)}
                        <MenuItem
                          label="Submit Appeal"
                          icon="open_in_new"
                          onSelect={() => openAppeal(appealUrl(conn)!)}
                        />
                      {/if}

                      <div class="my-1 border-t border-border-subtle" role="separator"></div>

                      <MenuItem label="Delete" icon="delete" danger onSelect={() => handleDeleteConnection(conn)} />
                    </Menu>
                  </div>

                  <!-- Active toggle switch -->
                  <div class="flex items-center gap-3">
                    <button
                      type="button"
                      role="switch"
                      aria-label="Toggle connection active"
                      aria-checked={isConnActive}
                      onclick={() => toggleConnectionActive(conn)}
                      class="relative inline-flex shrink-0 cursor-pointer rounded-full transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-brand-500/30 {isConnActive ? 'bg-brand-500' : 'bg-surface-3'} w-8 h-4"
                    >
                      <span
                        class="pointer-events-none inline-block rounded-full bg-white shadow-sm transform transition duration-200 ease-in-out {isConnActive ? 'translate-x-4' : 'translate-x-0.5'} size-3 mt-0.5"
                      ></span>
                    </button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        {/if}
        {/each}
      </div>
    {/if}

    <!-- Bottom Add Button (upstream: compatible nodes add keys only via the details card) -->
    {#if !isCompatibleNode}
    <div class="mt-4 grid grid-cols-1 gap-2 sm:flex">
      {#if providerId === 'freebuff'}
        <button
          type="button"
          onclick={startFreebuffFlow}
          disabled={isAuthorizingFreebuff}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">vpn_key</span>
          {isAuthorizingFreebuff ? 'Polling Authorization...' : 'Authorize Freebuff CLI'}
        </button>
      {:else if providerId === 'kiro'}
        <button
          type="button"
          onclick={handleAddConnectionClick}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">login</span>
          Connect Kiro
        </button>
      {:else if isLeaseProvider}
        <button
          type="button"
          onclick={handleAddConnectionClick}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">login</span>
          Sign In
        </button>
        <button
          type="button"
          onclick={handleLeaseConnect}
          disabled={isLeaseConnecting}
          title="Borrow the signed-in MiniMax Code desktop app's login — no second sign-in, refresh stays with the desktop app"
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto disabled:opacity-60 disabled:cursor-not-allowed"
        >
          <span class="material-symbols-outlined text-[18px]">desktop_windows</span>
          {isLeaseConnecting ? 'Connecting...' : 'Use Desktop App'}
        </button>
        {#if leaseError}
          <p class="w-full text-xs text-error break-words">{leaseError}</p>
        {/if}
      {:else if hasDualAuthModes}
        <button
          type="button"
          onclick={handleAddConnectionClick}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">lock</span>
          {oauthButtonLabel}
        </button>
        <button
          type="button"
          onclick={openAddKeyModal}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">key</span>
          {apiKeyButtonLabel}
        </button>
      {:else}
        <button
          type="button"
          onclick={handleAddConnectionClick}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">add</span>
          Add
        </button>
      {/if}
      {#if providerConnections.length > 0}
        <button
          type="button"
          onclick={() => (showExportKeysModal = true)}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">download</span>
          Export Keys
        </button>
        <button
          type="button"
          onclick={() => (showShareProviderModal = true)}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">link</span>
          Share
        </button>
      {/if}
    </div>
    {/if}
  </div>
  {/if}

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
                  <code class="max-w-[72vw] truncate text-xs text-text-muted font-mono bg-sidebar px-1.5 py-0.5 rounded sm:max-w-[360px]">{fullModelId}</code>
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
    {#if isFreePi && freePiConn}
      <div class="mb-4">
        <FreePiAdBanner connectionId={freePiConn.id} />
        <div class="flex flex-wrap items-center gap-2 rounded-[10px] border border-border-subtle bg-surface-2 px-3 py-2">
          <span class="material-symbols-outlined text-[16px] text-text-muted" aria-hidden="true">layers_clear</span>
          <span class="text-[11px] text-text-muted">Clear this account's other sessions if a stale one blocks a request.</span>
          <button type="button" onclick={clearFreePiSession} disabled={freePiResetBusy}
            class="ml-auto shrink-0 rounded-lg border border-border px-2.5 py-1 text-[11px] font-medium text-text-main hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-50">
            {freePiResetBusy ? 'Clearing…' : 'Clear session'}
          </button>
        </div>
        {#if freePiResetResult}
          <p class="mt-1 text-[11px] text-text-muted">{freePiResetResult}</p>
        {/if}
      </div>
    {/if}
    {#if isFreebuff}
      <div class="mb-4">
        {#if targetFreebuffConn}
          <FreebuffAdBanner connectionId={targetFreebuffConn.id} />
        {/if}
        <FreebuffSessionBanner
          session={freebuffSession}
          isLoading={isLoadingSession}
          expiresInMin={sessionExpiresInMin}
          onRefresh={loadFreebuffSession}
          models={visibleModels.map((m) => ({ id: m.id, name: m.name ?? m.id }))}
          onSwitch={switchFreebuffModel}
          connections={providerConnections.map((c) => {
            const specific = c.providerSpecificData as Record<string, any> | undefined
            return {
              id: c.id,
              name: formatEmailLabel(c.name || c.email || 'Freebuff Account', $emailPrivacy),
              isActive: c.isActive === 1,
              currentModel: freebuffSessions[c.id]?.currentModel || (specific?.freebuffModel as string) || (specific?.assignedModel as string),
              status: freebuffSessions[c.id]?.status,
            }
          })}
          selectedConnectionId={targetFreebuffConn?.id}
          onSelectConnection={selectFreebuffAccount}
        />
      </div>
    {/if}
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
        {@const isSessionActive = checkIsActiveSession(model.id)}
        <div
          class="group min-w-0 max-w-full rounded-lg border px-3 py-2 {testStatus === 'ok' ? 'border-green-500/40' : testStatus === 'blocked' ? 'border-amber-500/40' : testStatus === 'error' ? 'border-red-500/40' : 'border-border'} hover:bg-sidebar/50 transition-colors"
        >
          <div class="flex min-w-0 items-start gap-2 sm:items-center">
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
                <code class="max-w-[72vw] truncate rounded bg-sidebar px-1.5 py-0.5 font-mono text-xs text-text-muted sm:max-w-[360px]">
                  {fullModelId}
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
            </div>
              {#if modelTestErrors[model.id]}
                <span class="text-[9px] {testStatus === 'blocked' ? 'text-amber-500 dark:text-amber-400' : 'text-red-500 dark:text-red-400'} font-medium pl-1 truncate max-w-[280px]" title={modelTestErrors[model.id]}>
                  {modelTestErrors[model.id]}
                </span>
              {/if}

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
              class="ml-auto rounded p-0.5 text-text-muted opacity-100 transition-opacity hover:bg-red-500/10 hover:text-red-500 sm:opacity-0 sm:group-hover:opacity-100 cursor-pointer"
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
</div>

<!-- Modals -->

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

<!-- 1. Risk Notice Modal -->
{#if showRiskNoticeModal}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in"
      onclick={() => (showRiskNoticeModal = false)}
      role="presentation"
    ></div>
    <div class="relative w-full bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] fade-in max-w-md p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Risk Notice</h2>
        <button
          type="button"
          onclick={() => (showRiskNoticeModal = false)}
          class="p-1 rounded text-text-muted hover:text-text-main cursor-pointer"
        >
          <span class="material-symbols-outlined text-lg">close</span>
        </button>
      </div>
      <p class="text-xs text-red-600 dark:text-yellow-400 leading-relaxed mb-6">
        ⚠️ Risk Notice: This provider uses a subscription/OAuth session not officially licensed for proxy/router use. Account may be restricted or banned. Use at your own risk.
      </p>
      <div class="flex gap-2 justify-end">
        <button
          type="button"
          onclick={() => (showRiskNoticeModal = false)}
          class="px-3 py-1.5 text-xs font-semibold rounded-[8px] bg-surface-2 hover:bg-surface-3 text-text-main border border-border cursor-pointer"
        >
          Cancel
        </button>
        <button
          type="button"
          onclick={confirmRiskAndProceed}
          class="px-3 py-1.5 text-xs font-semibold rounded-[8px] bg-red-600 hover:bg-red-700 text-white shadow-sm cursor-pointer"
        >
          I Understand, Continue
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- 2. OAuth / Antigravity Connect Modal -->
{#if showOAuthModal}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
      <div
        class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in"
        onclick={closeOAuthModal}
        role="presentation"
      ></div>
    <div class="relative w-full bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] fade-in max-w-lg p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Connect {providerName}</h2>
        <button
          type="button"
          onclick={closeOAuthModal}
          class="p-1 rounded text-text-muted hover:text-text-main cursor-pointer"
        >
          <span class="material-symbols-outlined text-lg">close</span>
        </button>
      </div>
      {#if providerId === 'kiro' && !kiroMethod && !deviceUserCode}
        <p class="text-sm text-text-muted mb-3">Choose your authentication method:</p>
        <div class="space-y-2 mb-4">
          <button type="button" onclick={() => { kiroMethod = 'builder-id'; startKiroDeviceFlow('builder-id') }} disabled={isConnecting} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors disabled:opacity-50 cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">shield</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">AWS Builder ID</h3><p class="text-xs text-text-muted">Recommended. Free AWS account, device-code flow.</p></div>
            </div>
          </button>
          <button type="button" onclick={() => { kiroMethod = 'idc' }} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">business</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">AWS IAM Identity Center</h3><p class="text-xs text-text-muted">Enterprise with your organization start URL.</p></div>
            </div>
          </button>
          <button type="button" onclick={() => { kiroMethod = 'api-key' }} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">key</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">API Key</h3><p class="text-xs text-text-muted">Long-lived headless Kiro/CodeWhisperer key.</p></div>
            </div>
          </button>
          <button type="button" onclick={() => { kiroMethod = 'social-google'; startKiroSocial('google') }} disabled={isConnecting} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors disabled:opacity-50 cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">account_circle</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">Google Account</h3><p class="text-xs text-text-muted">Log in with Google, paste callback manually.</p></div>
            </div>
          </button>
          <button type="button" onclick={() => { kiroMethod = 'social-github'; startKiroSocial('github') }} disabled={isConnecting} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors disabled:opacity-50 cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">code</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">GitHub Account</h3><p class="text-xs text-text-muted">Log in with GitHub, paste callback manually.</p></div>
            </div>
          </button>
          <button type="button" onclick={() => { kiroMethod = 'import' }} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">file_upload</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">Import Token</h3><p class="text-xs text-text-muted">Paste refresh token from Kiro IDE.</p></div>
            </div>
          </button>
          <button type="button" onclick={() => { kiroMethod = 'import-cli-proxy' }} class="w-full p-3 text-left border border-border rounded-lg hover:bg-sidebar transition-colors cursor-pointer">
            <div class="flex items-start gap-3">
              <span class="material-symbols-outlined text-primary mt-0.5">data_object</span>
              <div class="flex-1"><h3 class="font-semibold text-sm mb-0.5">Import CLIProxyAPI JSON</h3><p class="text-xs text-text-muted">external_idp auth JSON (Microsoft login).</p></div>
            </div>
          </button>
        </div>
      {/if}
      {#if providerId === 'kiro' && kiroMethod === 'idc' && !deviceUserCode}
        <div class="space-y-3 p-3 border border-border rounded-md bg-sidebar/50 mb-4">
          <div>
            <p class="text-xs font-medium mb-1">IDC Start URL <span class="text-red-500">*</span></p>
            <input bind:value={kiroIdcStartUrl} placeholder="https://your-org.awsapps.com/start" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono" />
          </div>
          <div>
            <p class="text-xs font-medium mb-1">AWS Region</p>
            <input bind:value={kiroIdcRegion} placeholder="us-east-1" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono" />
          </div>
          <div class="flex gap-2">
            <button type="button" onclick={() => { kiroMethod = null }} class="px-3 py-1.5 text-xs rounded-md border border-border bg-surface-2 hover:bg-surface-3 cursor-pointer">Back</button>
            <button type="button" onclick={() => startKiroDeviceFlow('idc')} disabled={isConnecting || !kiroIdcStartUrl.trim()} class="px-3 py-1.5 text-xs font-semibold rounded-md bg-primary text-white disabled:opacity-50 cursor-pointer">{isConnecting ? 'Connecting…' : 'Continue'}</button>
          </div>
        </div>
      {/if}
      {#if providerId === 'kiro' && kiroMethod === 'api-key'}
        <div class="space-y-3 p-3 border border-border rounded-md bg-sidebar/50 mb-4">
          <input bind:value={kiroApiKey} type="password" placeholder="Kiro / CodeWhisperer API key" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono" />
          <input bind:value={kiroApiKeyRegion} placeholder="Region (default us-east-1)" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono" />
          <div class="flex gap-2">
            <button type="button" onclick={() => { kiroMethod = null }} class="px-3 py-1.5 text-xs rounded-md border border-border bg-surface-2 hover:bg-surface-3 cursor-pointer">Back</button>
            <button type="button" onclick={submitKiroApiKey} disabled={isConnecting} class="px-3 py-1.5 text-xs font-semibold rounded-md bg-primary text-white disabled:opacity-50 cursor-pointer">{isConnecting ? 'Saving…' : 'Save'}</button>
          </div>
        </div>
      {/if}
      {#if providerId === 'kiro' && kiroMethod === 'import'}
        <div class="space-y-3 p-3 border border-border rounded-md bg-sidebar/50 mb-4">
          <button type="button" onclick={startKiroAutoImport} disabled={isConnecting} class="w-full py-1.5 text-xs font-semibold rounded-[8px] bg-surface-2 hover:bg-surface-3 border border-border disabled:opacity-50 cursor-pointer">{isConnecting ? 'Reading…' : 'Auto-detect from this host'}</button>
          <input bind:value={kiroRefreshToken} placeholder="Refresh token (aorAAAAAG…)" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono" />
          <div class="flex gap-2">
            <button type="button" onclick={() => { kiroMethod = null }} class="px-3 py-1.5 text-xs rounded-md border border-border bg-surface-2 hover:bg-surface-3 cursor-pointer">Back</button>
            <button type="button" onclick={submitKiroImport} disabled={isConnecting} class="px-3 py-1.5 text-xs font-semibold rounded-md bg-primary text-white disabled:opacity-50 cursor-pointer">{isConnecting ? 'Importing…' : 'Import'}</button>
          </div>
        </div>
      {/if}
      {#if providerId === 'kiro' && kiroMethod === 'import-cli-proxy'}
        <div class="space-y-3 p-3 border border-border rounded-md bg-sidebar/50 mb-4">
          <textarea bind:value={kiroCliProxyJson} rows={4} placeholder="Paste CLIProxyAPI auth JSON (external_idp)" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"></textarea>
          <div class="flex gap-2">
            <button type="button" onclick={() => { kiroMethod = null }} class="px-3 py-1.5 text-xs rounded-md border border-border bg-surface-2 hover:bg-surface-3 cursor-pointer">Back</button>
            <button type="button" onclick={submitKiroCliProxyImport} disabled={isConnecting} class="px-3 py-1.5 text-xs font-semibold rounded-md bg-primary text-white disabled:opacity-50 cursor-pointer">{isConnecting ? 'Importing…' : 'Import'}</button>
          </div>
        </div>
      {/if}
      {#if providerId === 'kiro' && (kiroMethod === 'social-google' || kiroMethod === 'social-github')}
        <div class="space-y-3 p-3 border border-border rounded-md bg-sidebar/50 mb-4">
          {#if kiroSocialAuthUrl}
            <p class="text-xs text-text-muted">Open this URL, log in, then paste the callback URL (kiro://…) below:</p>
            <div class="flex gap-2">
              <input readonly value={kiroSocialAuthUrl} class="flex-1 px-2.5 py-1.5 text-xs border border-border rounded-md bg-background text-text-muted select-all font-mono" />
              <button type="button" onclick={() => window.open(kiroSocialAuthUrl, '_blank')} class="px-3 py-1.5 text-xs font-semibold rounded-md border border-border bg-surface-2 hover:bg-surface-3 cursor-pointer">Open</button>
            </div>
          {/if}
          <input bind:value={kiroSocialCallback} placeholder="kiro://kiro.kiroAgent/authenticate-success?code=…" class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono" />
          <div class="flex gap-2">
            <button type="button" onclick={() => { kiroMethod = null; kiroSocialAuthUrl = ''; kiroSocialCodeVerifier = '' }} class="px-3 py-1.5 text-xs rounded-md border border-border bg-surface-2 hover:bg-surface-3 cursor-pointer">Back</button>
            <button type="button" onclick={submitKiroSocialCallback} disabled={isConnecting} class="px-3 py-1.5 text-xs font-semibold rounded-md bg-primary text-white disabled:opacity-50 cursor-pointer">{isConnecting ? 'Exchanging…' : 'Exchange code'}</button>
          </div>
        </div>
      {/if}
      {#if providerId !== 'kiro' || kiroMethod || deviceUserCode}
      <div class="flex items-center gap-2 px-3 py-2 border border-border rounded-lg bg-sidebar/50 mb-4">
        <span class="material-symbols-outlined text-base text-primary animate-spin">progress_activity</span>
        <span class="text-sm">
          {providerId === 'freebuff'
            ? 'Waiting for Freebuff authorization… (auto-polling active)'
            : deviceUserCode
              ? `Waiting for device authorization… (auto-check every ${deviceInterval}s)`
              : 'Waiting for popup authorization…'}
        </span>
      </div>

      <div class="flex items-center gap-3 my-3">
        <div class="flex-1 h-px bg-border"></div>
        <span class="text-xs text-text-muted uppercase tracking-wider">
          {providerId === 'freebuff'
            ? 'Authorization link & manual check'
            : isClineOAuth
              ? 'Log in via Cline, then paste the callback'
              : oauthAuthUrl
                ? 'Or paste callback URL manually'
                : 'Manual token import'}
        </span>
        <div class="flex-1 h-px bg-border"></div>
      </div>

      <div class="space-y-4">
        {#if providerId === 'autoclaw'}
          <div
            bind:this={autoclawCaptchaHost}
            class="min-h-[40px]"
            aria-label="AutoClaw security verification"
          ></div>
          {#if autoclawCaptchaBusy}
            <p class="text-xs text-text-muted">Completing security verification…</p>
          {/if}
        {/if}
        {#if providerId === 'cursor'}
          <div class="space-y-2 p-3 border border-border rounded-md bg-sidebar/50">
            <p class="text-[11px] text-text-muted">Get it from Cursor IDE's <span class="font-mono">state.vscdb</span> (<span class="font-mono">cursorAuth/accessToken</span> + <span class="font-mono">storage.serviceMachineId</span>):</p>
            <input
              bind:value={specialToken}
              placeholder="Access token (cursorAuth/accessToken)"
              class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
            />
            <input
              bind:value={specialExtra}
              placeholder="Machine ID (storage.serviceMachineId)"
              class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
            />
            <button
              type="button"
              onclick={cursorAutoImportNow}
              disabled={isConnecting}
              class="w-full py-1.5 text-xs font-semibold rounded-[8px] bg-surface-2 hover:bg-surface-3 text-text-main border border-border disabled:opacity-50 cursor-pointer"
            >
              {isConnecting ? 'Reading…' : 'Auto-import from Cursor on this host'}
            </button>
          </div>
        {/if}
        {#if providerId === 'gitlab'}
          <div class="space-y-2 p-3 border border-border rounded-md bg-sidebar/50">
            <p class="text-[11px] text-text-muted">Or use a Personal Access Token (in addition to the OAuth login above):</p>
            <input
              bind:value={specialToken}
              type="password"
              placeholder="GitLab PAT (scope api, read_user)"
              class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
            />
            <input
              bind:value={specialBaseUrl}
              placeholder="Base URL (default https://gitlab.com)"
              class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
            />
          </div>
        {/if}
        {#if providerId === 'iflow'}
          <div class="space-y-2 p-3 border border-border rounded-md bg-sidebar/50">
            <p class="text-[11px] text-text-muted">Or use a platform.iflow.cn cookie (in addition to the OAuth login above):</p>
            <input
              bind:value={specialToken}
              placeholder="Cookie (must contain BXAuth=...)"
              class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
            />
          </div>
        {/if}
        {#if deviceUserCode}
          <div class="p-3 border border-border rounded-md bg-sidebar/50 text-center">
            <p class="text-[11px] text-text-muted mb-1">Enter this code on the login page that opened:</p>
            <p class="text-2xl font-mono font-bold tracking-[0.3em] text-text-main select-all">{deviceUserCode}</p>
          </div>
        {/if}
        {#if oauthAuthUrl}
          <div>
            <p class="text-sm font-medium mb-1">Step 1: Open this URL in your browser</p>
          <div class="flex gap-2">
            <input
              readonly
              value={oauthAuthUrl}
              class="flex-1 px-2.5 py-1.5 text-xs border border-border rounded-md bg-background text-text-muted select-all font-mono"
            />
            <button
              type="button"
              onclick={() => window.open(oauthAuthUrl, '_blank')}
              class="flex items-center gap-1 px-3 py-1.5 text-xs font-semibold rounded-md border border-border bg-surface-2 hover:bg-surface-3 text-text-main cursor-pointer"
            >
              <span class="material-symbols-outlined text-sm">open_in_new</span>
              Open
            </button>
            <button
              type="button"
              onclick={copyAuthUrl}
              class="flex items-center gap-1 px-3 py-1.5 text-xs font-semibold rounded-md border border-border bg-surface-2 hover:bg-surface-3 text-text-main cursor-pointer"
            >
              <span class="material-symbols-outlined text-sm">{copiedAuthUrl ? 'check' : 'content_copy'}</span>
              {copiedAuthUrl ? 'Copied' : 'Copy'}
            </button>
          </div>
        </div>
        {/if}

        {#if providerId === 'gitlab'}
          <div class="grid grid-cols-1 gap-2 p-3 border border-border rounded-md bg-sidebar/50 mb-1">
            <p class="text-[11px] text-text-muted">Self-hosted GitLab / own OAuth app (optional — defaults to gitlab.com without a client):</p>
            <input
              bind:value={gitlabBaseUrl}
              placeholder="Base URL (default https://gitlab.com)"
              class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
            />
            <div class="grid grid-cols-2 gap-2">
              <input
                bind:value={gitlabClientId}
                placeholder="OAuth Client ID"
                class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
              />
              <input
                bind:value={gitlabClientSecret}
                type="password"
                placeholder="OAuth Client Secret"
                class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
              />
            </div>
          </div>
        {/if}
        {#if !deviceUserCode}
        <div>
          <p class="text-sm font-medium mb-1">
            {providerId === 'freebuff'
              ? 'Step 2: Finish in the browser / paste URL / Code / Token'
              : isClineOAuth
                ? 'Step 2: Paste the callback URL here'
                : oauthAuthUrl
                  ? 'Step 2: Paste the callback URL here'
                  : 'Manual token import (no browser login for this provider)'}
          </p>
          <input
            bind:value={callbackInput}
            placeholder={providerId === 'freebuff'
              ? 'https://freebuff.com/onboard?auth_code=... or paste authToken'
              : `${dashboardCallback()}?code=...&state=...`}
            class="w-full px-2.5 py-1.5 text-xs border border-border rounded-md bg-background focus:outline-none focus:border-primary font-mono"
          />
          <p class="text-[11px] text-text-muted mt-1">
            {providerId === 'freebuff'
              ? 'If the browser lands on /onboard, finish onboarding in the Freebuff tab, then paste the URL above or click Check & Connect.'
              : isClineOAuth
                ? 'Log in via the Cline tab that opened — the connection completes automatically. If it fails, copy the redirect URL (containing code=...) here and click Connect.'
                : oauthAuthUrl
                  ? 'Complete the login in the browser tab — the connection completes automatically. If it fails, copy the full URL from the browser here.'
                  : 'Paste the access token here, then click Connect.'}
          </p>
        </div>
        {/if}

        {#if oauthError}
          <p class="text-xs text-red-500">{oauthError}</p>
        {/if}

        <div class="flex gap-2 pt-2">
          <button
            type="button"
            onclick={() => {
              if (deviceUserCode) {
                pollDeviceOnce()
              } else {
                submitManualCallback()
              }
            }}
            disabled={isConnecting || isPollingDevice}
            class="flex-1 py-1.5 text-xs font-semibold rounded-[8px] bg-brand-500 hover:bg-brand-600 text-white shadow-sm disabled:opacity-50 cursor-pointer"
          >
            {isConnecting || isPollingDevice ? 'Checking…' : deviceUserCode ? 'Check now' : providerId === 'freebuff' ? 'Check & Connect' : 'Connect'}
          </button>
          <button
            type="button"
            onclick={() => {
              showOAuthModal = false
              stopDevicePoll()
              if (freebuffPollTimer) {
                clearInterval(freebuffPollTimer)
                freebuffPollTimer = null
              }
              isAuthorizingFreebuff = false
            }}
            class="flex-1 py-1.5 text-xs font-semibold rounded-[8px] bg-surface-2 hover:bg-surface-3 text-text-main border border-border cursor-pointer"
          >
            Cancel
          </button>
        </div>
      </div>
      {/if}
    </div>
  </div>
{/if}

<!-- 3. Apply Proxy Modal -->
{#if showApplyProxyModal}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in"
      onclick={cancelApplyProxy}
      role="presentation"
    ></div>
    <div class="relative flex max-h-[85vh] w-full flex-col bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] fade-in max-w-lg">
      <div class="flex shrink-0 items-center justify-between px-6 pt-5 pb-3 border-b border-border-subtle">
        <h2 class="text-lg font-semibold text-text-main">
          Apply Proxy ({providerConnections.length} connections)
        </h2>
        <button
          type="button"
          onclick={cancelApplyProxy}
          disabled={isApplyingProxy}
          aria-label="Close"
          class="p-1 rounded text-text-muted hover:text-text-main disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
        >
          <span class="material-symbols-outlined text-lg">close</span>
        </button>
      </div>

      <!-- The pool list scrolls on its own. With 100+ imported pools an
           unbounded list grew this centred panel past the viewport, which
           clipped the title and every action above the fold. -->
      <div class="min-h-0 flex-1 space-y-2 overflow-y-auto custom-scrollbar px-6 py-4">
        <button
          type="button"
          onclick={handleApplyProxyRotate}
          disabled={isApplyingProxy || activeProxyPools.length === 0}
          class="flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left border border-border hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
        >
          <span class="material-symbols-outlined text-primary text-lg">sync_alt</span>
          <div>
            <div class="text-xs font-medium text-text-main">One-to-one (rotate)</div>
            <div class="text-[11px] text-text-muted">Distribute active proxy pools round-robin</div>
          </div>
        </button>

        <button
          type="button"
          onclick={() => handleApplyProxyPool(null)}
          disabled={isApplyingProxy}
          class="flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left border border-border hover:bg-surface-2 transition-colors cursor-pointer"
        >
          <span class="material-symbols-outlined text-red-500 text-lg">link_off</span>
          <div>
            <div class="text-xs font-medium text-text-main">None (unbind all)</div>
            <div class="text-[11px] text-text-muted">Remove proxy pool from connections</div>
          </div>
        </button>

        <input
          type="search"
          bind:value={proxyPoolSearch}
          placeholder="Filter {proxyPools.length} pools by name or URL"
          disabled={isApplyingProxy}
          class="w-full rounded-lg border border-border bg-surface-2 px-3 py-2 text-xs text-text-main placeholder:text-text-muted focus:border-primary focus:outline-none disabled:opacity-50"
        />

        {#each filteredProxyPools as pool}
          <button
            type="button"
            onclick={() => handleApplyProxyPool(pool.id)}
            disabled={isApplyingProxy || !pool.isActive}
            class="flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left border border-border hover:bg-surface-2 transition-colors disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer"
          >
            <span class="material-symbols-outlined text-text-muted text-lg">lan</span>
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2">
                <div class="text-xs font-medium text-text-main truncate">{pool.name}</div>
                {#if !pool.isActive}
                  <span class="text-[10px] text-text-muted">(inactive)</span>
                {/if}
              </div>
              <div class="text-[11px] text-text-muted break-all sm:truncate">{pool.proxyUrl}</div>
            </div>
          </button>
        {:else}
          <p class="py-6 text-center text-xs text-text-muted">No proxy pool matches “{proxyPoolSearch}”.</p>
        {/each}
      </div>

      <div class="flex shrink-0 items-center justify-between gap-3 px-6 py-4 border-t border-border-subtle">
        <p class="text-xs text-text-muted" aria-live="polite">
          {#if isApplyingProxy}
            Applying {applyProxyDone} / {providerConnections.length}…
          {:else}
            {filteredProxyPools.length} of {proxyPools.length} pools
          {/if}
        </p>
        <button
          type="button"
          onclick={cancelApplyProxy}
          class="px-3 py-1.5 text-xs font-semibold rounded-[8px] bg-surface-2 hover:bg-surface-3 text-text-main border border-border cursor-pointer"
        >
          {isApplyingProxy ? 'Stop' : 'Cancel'}
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- 4. Edit Connection Modal -->
{#if editingConnection}
  <EditConnectionModal
    connection={editingConnection}
    onClose={() => (editingConnection = null)}
    onSave={saveEditingConnection}
    onSaveError={(message) => alert(message)}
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

<!-- 5a. Per-provider header overrides (upstream CustomConfigCard parity) -->
<ProviderHeaderOverridesModal
  isOpen={showHeaderOverrides}
  providerId={providerId}
  onClose={() => (showHeaderOverrides = false)}
/>

<ModelCapsEditorModal
  isOpen={showCapsEditor}
  providerId={capsEditorProvider}
  model={capsEditorModel}
  onClose={() => (showCapsEditor = false)}
  onSaved={() => refreshModelCaps(providerId)}
/>

<FreePiConnectModal
  isOpen={showFreePiConnect}
  onClose={() => (showFreePiConnect = false)}
  onConnected={onRefresh}
/>

<!-- 5b. Edit Compatible Node Modal (upstream EditCompatibleNodeModal parity) -->
<EditCompatibleNodeModal
  isOpen={showEditNodeModal && isCompatibleNode}
  node={selectedNode}
  isAnthropic={isAnthropicCompatibleNode}
  onClose={() => (showEditNodeModal = false)}
  onSave={handleSaveEditedNode}
  onLimitsSaved={(limits) => {
    selectedNode = selectedNode ? { ...selectedNode, limits } : selectedNode
  }}
/>

<!-- 6. Add Key Connection Modal (for non-oauth providers) -->
<AddConnectionModal
  isOpen={showAddKeyModal}
  providerId={providerId}
  providerName={providerName}
  isCompatible={!!selectedNode}
  isAnthropic={selectedNode?.apiType === 'responses'}
  existingNames={connections.map((c) => c.name).filter((n): n is string => !!n)}
  {proxyPools}
  error={addConnectionError}
  onClose={() => {
    addConnectionError = ''
    showAddKeyModal = false
  }}
  onSubmit={handleAddKeyConnection}
  onBulkDone={onRefresh}
/>

<ExportKeysModal
  isOpen={showExportKeysModal}
  providerId={providerId}
  providerName={providerName}
  onClose={() => (showExportKeysModal = false)}
/>
<ShareProviderModal
  isOpen={showShareProviderModal}
  providerId={providerId}
  providerName={providerName}
  isCompatibleNode={isCompatibleNode}
  node={selectedNode}
  connections={providerConnections}
  availableProviders={shareableProviders}
  onClose={() => (showShareProviderModal = false)}
/>
