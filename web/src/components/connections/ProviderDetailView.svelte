<script lang="ts">
  import { onMount, tick, untrack } from 'svelte'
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
  import { PROVIDER_ID_TO_ALIAS } from '../../lib/models'
  import { copyToClipboard } from '../../lib/clipboard'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import AddConnectionModal from './AddConnectionModal.svelte'
  import ProviderModelsSection from './ProviderModelsSection.svelte'
  import ProviderConnectionsCard from './ProviderConnectionsCard.svelte'
  import ProviderDetailHeader from './ProviderDetailHeader.svelte'
  import ProviderNoticeBanners from './ProviderNoticeBanners.svelte'
  import CompatibleNodeCard from './CompatibleNodeCard.svelte'
  import ProviderNoAuthProxyCard from './ProviderNoAuthProxyCard.svelte'
  import ProviderRiskNoticeModal from './ProviderRiskNoticeModal.svelte'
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

  onMount(() => () => {
    if (freebuffPollTimer) {
      clearInterval(freebuffPollTimer)
      freebuffPollTimer = null
    }
  })

  // Storage alias
  let storageAlias = $derived(
    selectedNode?.id || selectedCatalogItem?.alias || PROVIDER_ID_TO_ALIAS[providerId] || providerId
  )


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



  // Settings & Strategies
  let settings = $state<Settings | null>(null)

  // Proxy Pools
  let proxyPools = $state<ProxyPool[]>([])
  let activeProxyPools = $derived(proxyPools.filter((p) => p.isActive))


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
    onAddOAuth={handleAddConnectionClick}
    onAddKey={openAddKeyModal}
    onFreebuffAuthorize={startFreebuffFlow}
    onCustomHeaders={() => (showHeaderOverrides = true)}
    onExportKeys={() => (showExportKeysModal = true)}
    onShare={() => (showShareProviderModal = true)}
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
