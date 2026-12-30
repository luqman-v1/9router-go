<script lang="ts">
  import { untrack } from 'svelte'
  import {
    api,
    type CreateConnectionPayload,
    type FreebuffSessionStatusResponse,
    type ProviderConnection,
    type ProviderNode,
    type ProxyPool,
    type Settings
  } from '../../api/client'
  import { PROVIDER_CATALOG, type ProviderCatalogItem } from '../../lib/providers'
  import ClaudeCacheTtl from '../quota/ClaudeCacheTtl.svelte'
  import { PROVIDER_ID_TO_ALIAS } from '../../lib/models'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import AddConnectionModal from './AddConnectionModal.svelte'
  import ProviderModelsSection from './ProviderModelsSection.svelte'
  import ProviderConnectionsCard from './ProviderConnectionsCard.svelte'
  import ProviderDetailHeader from './ProviderDetailHeader.svelte'
  import ProviderNoticeBanners from './ProviderNoticeBanners.svelte'
  import CompatibleNodeCard from './CompatibleNodeCard.svelte'
  import ProviderNoAuthProxyCard from './ProviderNoAuthProxyCard.svelte'
  import ProviderRiskNoticeModal from './ProviderRiskNoticeModal.svelte'
  import ProviderOAuthModal from './ProviderOAuthModal.svelte'
  import type { ProviderNodeLimitsPatch } from '../../api/client'
  import ProviderHeaderOverridesModal from './ProviderHeaderOverridesModal.svelte'
  import FreePiConnectModal from './FreePiConnectModal.svelte'
  import FreePiAdBanner from './FreePiAdBanner.svelte'
  import EditCompatibleNodeModal from './EditCompatibleNodeModal.svelte'
  import ExportKeysModal from './ExportKeysModal.svelte'
  import ShareProviderModal from './ShareProviderModal.svelte'
  import FreebuffSessionBanner from './FreebuffSessionBanner.svelte'
  import FreebuffAdBanner from './FreebuffAdBanner.svelte'

  interface Props {
    providerId: string
    connections: ProviderConnection[]
    providerNodes: ProviderNode[]
    onBack: () => void
    onRefresh: () => void
    onToggleConnection: (id: string) => Promise<void>
    onSetConnectionsActive: (ids: string[], active: boolean) => Promise<number>
    /** Called with the new id after a URL-suffix rename moves this node. */
    onSelectProvider?: (id: string) => void
  }

  let {
    providerId,
    connections = [],
    providerNodes = [],
    onBack,
    onRefresh,
    onToggleConnection,
    onSetConnectionsActive,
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
  // Upstream parity: providers with authModes ["apikey","oauth"] offer both an
  // OAuth login and a manual API Key button (data-driven, category-independent
  // so freeTier kimchi is covered too — mirrors upstream hasDualAuthModes).
  let authModes = $derived(selectedCatalogItem?.authModes || [])
  let hasDualAuthModes = $derived(
    !selectedNode && authModes.includes('oauth') && authModes.includes('apikey')
  )
  // Upstream per-provider button labels ([id]/page.js).
  let oauthButtonLabel = $derived(
    providerId === 'xai' ? 'Grok Build OAuth' : providerId === 'kimi' ? 'Kimi Coding OAuth' :
    providerId === 'opencode-go' || providerId === 'opencode-zen' ? 'OpenCode Console Sign-in' : 'OAuth'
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
  let isLeaseProvider = $derived(providerId === 'minimax-code' || providerId === 'minimax-code-global')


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

  // Free provider proxy & rotation state
  let freeProxyPoolId = $state('none')
  let freeRotateStrategy = $state<'none' | 'round-robin' | 'random'>('none')
  let isSavingFreeProxy = $state(false)
  let savedFreeProxy = $state(false)


  // Storage alias
  let storageAlias = $derived(
    selectedNode?.id || selectedCatalogItem?.alias || PROVIDER_ID_TO_ALIAS[providerId] || providerId
  )


  async function handleToggleProvider(targetActive: boolean) {
    try {
      const failed = await onSetConnectionsActive(providerConnections.map((c) => c.id), targetActive)
      if (failed) alert(`${failed} connection(s) could not be updated.`)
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



  // Settings & Strategies
  let settings = $state<Settings | null>(null)

  // Proxy Pools
  let proxyPools = $state<ProxyPool[]>([])
  let activeProxyPools = $derived(proxyPools.filter((p) => p.isActive))


  // Modals state
  let showRiskNoticeModal = $state(false)
  let isAuthorizingFreebuff = $state(false)
  let authRequest = $state<{ kind: 'oauth' | 'freebuff'; n: number }>({ kind: 'oauth', n: 0 })

  function requestAuth(kind: 'oauth' | 'freebuff' = 'oauth') {
    authRequest = { kind, n: authRequest.n + 1 }
  }

  // The OAuth row a reconnect renews. Cleared as soon as the modal closes so
  // the next ordinary login does not inherit it and silently become a
  // reconnect of a row nobody selected.
  let reconnectConnectionId = $state<string | null>(null)

  function handleOAuthConnected() {
    reconnectConnectionId = null
    onRefresh()
  }


  let showAddKeyModal = $state(false)
  let addConnectionError = $state('')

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

  async function loadData() {
    const pid = providerId
    try {
      const [settingsData, poolsData] = await Promise.all([
        api.getSettings().catch((): Settings => ({})),
        api.getProxyPools().catch(() => []),
      ])
      if (pid !== providerId) return
      settings = settingsData
      proxyPools = poolsData

      // Extract free provider proxy & rotation settings
      const strategy = settingsData?.providerStrategies?.[providerId]
      if (strategy && !isSavingFreeProxy) {
        freeProxyPoolId = strategy.proxyPoolId || 'none'
        freeRotateStrategy = (strategy.rotateStrategy as 'none' | 'round-robin' | 'random') || 'none'
      }
      if (isFreebuff) {
        loadFreebuffSession()
      }
    } catch (err) {
      console.error('Failed to load provider details:', err)
    }
  }
  $effect(() => {
    if (providerId) untrack(() => loadData())
  })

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
  function confirmRiskAndProceed() {
    if (typeof window !== 'undefined') {
      localStorage.setItem(providerId === 'agy-acp' ? 'agcpy_risk_confirmed' : 'ag_risk_confirmed', 'true')
    }
    showRiskNoticeModal = false
    requestAuth('oauth')
  }

  // antigravity and agy-acp share the Google consumer OAuth client; each
  // exchanges into its own provider's connection rows.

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
  // Port of upstream ConnectionRow's secondaryDisplayName: the email when the
</script>

<div class="flex min-w-0 flex-col gap-6 px-1 sm:gap-8 sm:px-0">
<ProviderDetailHeader
  {providerId}
  {providerName}
  {providerColor}
  {providerWebsite}
  {providerWebsiteLabel}
  connectionCount={providerConnections.length}
  {isProviderActive}
  {isProviderAllDisabled}
  apiType={selectedNode?.apiType}
  onBack={onBack}
  onToggleProvider={handleToggleProvider}
/>

  <!-- Claude prompt-cache window: a billing knob that belongs on the provider page. -->
  {#if providerId === 'claude'}
    <ClaudeCacheTtl />
  {/if}

<ProviderNoticeBanners
  {hasRiskNotice}
  {providerNoticeText}
  {providerNoticeApiKeyUrl}
/>
{#if selectedNode}
  <CompatibleNodeCard
    node={selectedNode}
    isAnthropic={isAnthropicCompatibleNode}
    {isResponsesNode}
    onAddKey={openAddKeyModal}
    onExportKeys={() => (showExportKeysModal = true)}
    onShare={() => (showShareProviderModal = true)}
    onEdit={() => (showEditNodeModal = true)}
    onDelete={handleDeleteProviderNode}
  />
{/if}

  {#if isNoAuth}
<ProviderNoAuthProxyCard
  {activeProxyPools}
  {freeProxyPoolId}
  {freeRotateStrategy}
  {isSavingFreeProxy}
  {savedFreeProxy}
  onChange={handleFreeProxyChange}
  onCustomHeaders={() => (showHeaderOverrides = true)}
/>
  {:else}
  <ProviderConnectionsCard
    {providerId}
    {onToggleConnection}
    {providerConnections}
    {proxyPools}
    {activeProxyPools}
    {settings}
    {isOAuth}
    {isCompatibleNode}
    {isLeaseProvider}
    {hasDualAuthModes}
    {oauthButtonLabel}
    {apiKeyButtonLabel}
    {isFreebuff}
    {isAuthorizingFreebuff}
    {freebuffSessions}
    onRefresh={onRefresh}
    onAddOAuth={() => requestAuth('oauth')}
    onAddKey={openAddKeyModal}
    onFreebuffAuthorize={() => requestAuth('freebuff')}
    onCustomHeaders={() => (showHeaderOverrides = true)}
    onExportKeys={() => (showExportKeysModal = true)}
    onShare={() => (showShareProviderModal = true)}
    onReconnectOAuth={(conn) => {
      reconnectConnectionId = conn.id
      requestAuth('oauth')
    }}
    onSelectFreebuffAccount={selectFreebuffAccount}
    onStrategiesChange={(strategies: Settings['providerStrategies']) => {
      if (settings) settings.providerStrategies = strategies
    }}
  />
  {/if}

  {#snippet freePiBanner()}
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
  {/snippet}

  {#snippet freebuffBanner(models: Array<{ id: string; name: string }>)}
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
          {models}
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
  {/snippet}

  <ProviderModelsSection
    providerId={providerId}
    providerConnections={providerConnections}
    selectedNode={selectedNode}
    catalogAlias={selectedCatalogItem?.alias}
    modelPrefix={selectedCatalogItem?.modelPrefix}
    modelsFetcher={selectedCatalogItem?.modelsFetcher}
    isCompatibleNode={isCompatibleNode}
    isAnthropicCompatibleNode={isAnthropicCompatibleNode}
    checkIsActiveSession={checkIsActiveSession}
    freePiBanner={freePiBanner}
    freebuffBanner={freebuffBanner}
  />
</div>

<!-- Modals -->


<ProviderRiskNoticeModal
  isOpen={showRiskNoticeModal}
  onClose={() => (showRiskNoticeModal = false)}
  onConfirm={confirmRiskAndProceed}
/>

<ProviderOAuthModal
  {providerId}
  {providerName}
  {isOAuth}
  request={authRequest}
  onConnected={handleOAuthConnected}
  onRiskNotice={() => (showRiskNoticeModal = true)}
  onAddKey={openAddKeyModal}
  onFreePiConnect={() => (showFreePiConnect = true)}
  onAuthorizingChange={(value: boolean) => (isAuthorizingFreebuff = value)}
  onFreebuffAuthorized={loadFreebuffSession}
  {reconnectConnectionId}
  onModalClose={() => (reconnectConnectionId = null)}
/>




<!-- 5a. Per-provider header overrides (upstream CustomConfigCard parity) -->
<ProviderHeaderOverridesModal
  isOpen={showHeaderOverrides}
  providerId={providerId}
  onClose={() => (showHeaderOverrides = false)}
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
  onSignedIn={onRefresh}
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
