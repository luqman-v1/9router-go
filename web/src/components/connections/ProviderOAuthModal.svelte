<script lang="ts">
  import { onMount, tick } from 'svelte'
  import { api } from '../../api/client'
  import {
    clearCallback,
    CHATGPT_REDIRECT_URI,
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
  import { copyToClipboard } from '../../lib/clipboard'
  import KiroConnectPanel from './oauth/KiroConnectPanel.svelte'

  interface Props {
    providerId: string
    providerName: string
    isOAuth: boolean
    request: { kind: 'oauth' | 'freebuff'; n: number }
    onConnected: () => void
    onRiskNotice: () => void
    onAddKey: () => void
    onFreePiConnect: () => void
    onAuthorizingChange: (value: boolean) => void
    onFreebuffAuthorized: () => void
    /**
     * The id of the OAuth row the operator asked to reconnect, or null for an
     * ordinary login. It rides the exchange so the server renews that row in
     * place instead of minting a second one for the new token.
     */
    reconnectConnectionId?: string | null
    /** Called whenever this modal closes itself, so the caller can clear state. */
    onModalClose?: () => void
  }

  let {
    providerId,
    providerName,
    isOAuth,
    request,
    onConnected,
    onRiskNotice,
    onAddKey,
    onFreePiConnect,
    onAuthorizingChange,
    onFreebuffAuthorized,
    reconnectConnectionId = null,
    onModalClose,
  }: Props = $props()

  let isOpen = $state(false)
  let specialToken = $state('')
  let specialExtra = $state('')
  let specialBaseUrl = $state('')

  function setAuthorizing(value: boolean) {
    onAuthorizingChange(value)
  }

  let isClineOAuth = $derived(providerId === 'cline' || providerId === 'clinepass')
  let isPKCEOAuth = $derived(providerId === 'claude' || providerId === 'codex' || providerId === 'xai' || providerId === 'gitlab' || providerId === 'chatgpt')
  let isAuthCodeOAuth = $derived(providerId === 'gemini-cli' || providerId === 'iflow' || providerId === 'autoclaw')
  let isGoogleAiPlanOAuth = $derived(providerId === 'google-ai-plan')
  let isCustomOAuth = $derived(providerId === 'trae' || providerId === 'windsurf' || providerId === 'zed')
  let isDeviceOAuth = $derived(
    providerId === 'qoder' || providerId === 'qoder-cn' || providerId === 'qoder-team' || providerId === 'kilocode' || providerId === 'grok-cli' ||
    providerId === 'github' || providerId === 'kiro' || providerId === 'kimi' ||
    providerId === 'kimi-coding' || providerId === 'codebuddy-cn' || providerId === 'codebuddy-intl' ||
    providerId === 'minimax-code' || providerId === 'minimax-code-global' || providerId === 'muse' ||
    providerId === 'nous' || providerId === 'glm' ||
    providerId === 'zcode' || providerId === 'workbuddy' ||
    providerId === 'opencode-go' || providerId === 'opencode-zen'
  )
  let isSpecialOAuth = $derived(
    providerId === 'cursor' || providerId === 'kimchi' || providerId === 'xiaomi-mimo' || providerId === 'commandcode-go'
  )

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
  // ChatGPT (SIWC) binds its returned id_token to this attempt with a nonce
  // the authorize step minted; the exchange sends it back.
  let pkceNonce = $state('')
  let autoclawDeviceId = $state('')
  let autoclawCaptchaHost = $state<HTMLElement | null>(null)
  let autoclawCaptchaBusy = $state(false)
  let gitlabBaseUrl = $state('')
  let gitlabClientId = $state('')
  let gitlabClientSecret = $state('')
  let customState = $state('')
  let customVerifier = $state('')
  let customSystemId = $state('')
  // Command Code Go remembers the CSRF state it minted at authorize time; the
  // exchange echoes it so a callback from another flow cannot land here.
  let commandCodeGoState = $state('')
  let deviceUserCode = $state('')
  let deviceCode = $state('')
  let deviceSession: Record<string, unknown> = $state({})
  let deviceInterval = $state(5)
  let devicePollTimer: ReturnType<typeof setInterval> | null = $state(null)
  // Kiro method selection (upstream KiroAuthModal/KiroOAuthWrapper parity):
  // builder-id | idc | api-key | import | import-cli-proxy | social-google | social-github
  let kiroMethod = $state<string | null>(null)
  let kiroResetSignal = $state(0)
  // OAuth auto-handoff: callback tab writes to storage + BroadcastChannel,
  // this modal restores the pending session and auto-submits.
  let autoSubmitted = $state(false)
  // Codex completes its login on a server-owned loopback listener, so the
  // modal watches the server instead of the browser callback page.
  let codexPollTimer: ReturnType<typeof setInterval> | null = $state(null)
  // ChatGPT (SIWC) completes on its own server-owned loopback listener
  // (port 1456); the modal watches it exactly like the codex listener.
  let chatgptPollTimer: ReturnType<typeof setInterval> | null = $state(null)

  let isPollingDevice = $state(false)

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
    if (typeof window === 'undefined' || autoSubmitted || isConnecting || !isOpen) return false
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
      else if (isPKCEOAuth || isGoogleAiPlanOAuth) pkceCodeVerifier = pending.verifier
      else customVerifier = pending.verifier
    }
    // Command Code Go echoes the CSRF state back on exchange. The callback tab
    // hands the value over through localStorage, so it has to come back out of
    // the pending entry here — a fresh modal never ran openSpecialAuthorize and
    // would otherwise submit without it.
    if (providerId === 'commandcode-go' && pending.state) commandCodeGoState = pending.state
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
      // Antigravity/agy-acp re-read this entry in submitManualCallback() to
      // send its state on exchange, so they clear it there instead.
      if (providerId !== 'antigravity' && providerId !== 'agy-acp') {
        clearPending(window.localStorage, pending.provider, pending.state)
      }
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
    if (!isOpen || typeof window === 'undefined') return
    autoSubmitted = false
    let cancelled = false
    let serverPollInFlight = false
    consumeOAuthCallback()

    async function pollServerCallback() {
      if (cancelled || serverPollInFlight || autoSubmitted || isConnecting || !isOpen || providerId === 'codex') {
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
        isOpen = false
        onConnected()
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
          isOpen = false
          onConnected()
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

  let freebuffPollTimer = $state<ReturnType<typeof setInterval> | null>(null)
  let currentFreebuffInit = $state<{
    fingerprintId: string
    fingerprintHash: string
    expiresAt: string | number
    loginUrl: string
  } | null>(null)


  let lastRequest = 0
  $effect(() => {
    const req = request
    if (!req || req.n === lastRequest) return
    lastRequest = req.n
    if (req.kind === 'freebuff') void startFreebuffFlow()
    else openFlow()
  })

  onMount(() => () => {
    if (freebuffPollTimer) clearInterval(freebuffPollTimer)
    stopDevicePoll()
    stopCodexPoll()
  })

  function openFlow() {
    if (providerId === 'antigravity' || providerId === 'agy-acp') {
      const riskKey = providerId === 'agy-acp' ? 'agcpy_risk_confirmed' : 'ag_risk_confirmed'
      const confirmed = typeof window !== 'undefined' && localStorage.getItem(riskKey) === 'true'
      if (!confirmed) {
        onRiskNotice()
      } else {
        openGoogleConsumerOAuth()
      }
    } else if (providerId === 'freebuff') {
      void startFreebuffFlow()
    } else if (isClineOAuth) {
      openClineOAuth()
    } else if (isPKCEOAuth) {
      openPKCEOAuth()
    } else if (isGoogleAiPlanOAuth) {
      openGoogleAiPlanOAuth()
    } else if (isAuthCodeOAuth) {
      openAuthCodeOAuth()
    } else if (isCustomOAuth) {
      openCustomOAuth()
    } else if (providerId === 'free-pi') {
      onFreePiConnect()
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
      onAddKey()
    }
  }


  async function startFreebuffFlow() {
    try {
      setAuthorizing(true)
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
      isOpen = true

      if (typeof window !== 'undefined' && init.loginUrl) {
        window.open(init.loginUrl, '_blank')
      }

      if (freebuffPollTimer) clearInterval(freebuffPollTimer)
      freebuffPollTimer = setInterval(async () => {
        try {
          if (!isOpen) {
            if (freebuffPollTimer) {
              clearInterval(freebuffPollTimer)
              freebuffPollTimer = null
            }
            setAuthorizing(false)
            return
          }
          const res = await api.pollFreebuff(init.fingerprintId, init.fingerprintHash, init.expiresAt)
          if (res?.status === 'authorized') {
            if (freebuffPollTimer) {
              clearInterval(freebuffPollTimer)
              freebuffPollTimer = null
            }
            setAuthorizing(false)
            isOpen = false
            onConnected()
            onFreebuffAuthorized()
          }
        } catch {}
      }, 2500)
    } catch (err) {
      setAuthorizing(false)
      alert(`Failed to start Freebuff flow: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Load models, settings, proxy pools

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
      isOpen = true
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
      // ChatGPT (SIWC) authorizes only on its own registered loopback URI,
      // and the token exchange needs the client_id that redirect carries.
      const cb =
        providerId === 'chatgpt'
          ? CHATGPT_REDIRECT_URI
          : providerId === 'codex'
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
      pkceNonce = res.nonce || ''
      if (providerId === 'chatgpt') {
        await startChatgptLoopback()
      } else if (providerId === 'codex') {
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
      isOpen = true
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
        isOpen = false
        onConnected()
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

  // ChatGPT (SIWC) redirects the browser to its own fixed loopback port, so
  // the server needs that listener running before the popup opens — the
  // token exchange also needs the client_id the callback carries, which only
  // the server-side listener can capture.
  async function startChatgptLoopback() {
    stopChatgptPoll()
    const proxy = await api.chatgptStartProxy({
      appPort: window.location.port || (window.location.protocol === 'https:' ? '443' : '80'),
      state: pkceState,
      codeVerifier: pkceCodeVerifier,
      redirectUri: CHATGPT_REDIRECT_URI,
      nonce: pkceNonce || undefined,
    })
    if (!proxy.success) {
      throw new Error(
        proxy.reason === 'port_busy'
          ? 'Port 1456 is in use; close the conflicting process and retry'
          : 'Could not start the local login listener',
      )
    }
    chatgptPollTimer = setInterval(pollChatgptStatus, 1500)
  }

  async function pollChatgptStatus() {
    try {
      const res = await api.chatgptPollStatus(pkceState)
      if (res.status === 'done') {
        stopChatgptPoll()
        isOpen = false
        onConnected()
      } else if (res.status === 'error') {
        stopChatgptPoll()
        oauthError = res.error || 'Authorization failed'
      } else if (res.status === 'unknown') {
        stopChatgptPoll()
        oauthError = 'The local login listener is no longer running. Close this window and click Login again.'
      }
    } catch {
      // Let the next poll try again.
    }
  }

  function stopChatgptPoll() {
    if (chatgptPollTimer) {
      clearInterval(chatgptPollTimer)
      chatgptPollTimer = null
    }
  }

  // Dismissing the modal abandons the login, so any loopback listener and
  // poll loop it started have to be released with it.
  function closeOAuthModal() {
    isOpen = false
    stopDevicePoll()
    stopCodexPoll()
    stopChatgptPoll()
    kiroResetSignal++
    if (freebuffPollTimer) {
      clearInterval(freebuffPollTimer)
      freebuffPollTimer = null
    }
    setAuthorizing(false)
    onModalClose?.()
    if (providerId === 'codex') {
      void api.codexStopProxy().catch(() => {})
    } else if (providerId === 'chatgpt') {
      void api.chatgptStopProxy().catch(() => {})
    }
  }

  async function openAuthCodeOAuth() {
    oauthError = null
    callbackInput = ''
    try {
      let captchaProof: string | undefined
      if (providerId === 'autoclaw') {
        autoclawCaptchaBusy = true
        isOpen = true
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
        : await api.authcodeAuthorize(providerId, dashboardCallback(), reconnectConnectionId || undefined)
      oauthAuthUrl = res.url || res.authUrl
      pkceState = res.state || ''
      pkceRedirectUri = res.redirectUri || ''
      autoclawDeviceId = typeof (res as unknown as { deviceId?: unknown }).deviceId === 'string' ? (res as unknown as { deviceId: string }).deviceId : ''
      pkceCodeVerifier = ''
      rememberPending({ state: pkceState, redirectUri: pkceRedirectUri, extra: { state: pkceState } })
      isOpen = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // google-ai-plan: the backend mints the PKCE pair per authorize call and the
  // client holds the codeVerifier until the exchange — the dashboard-origin
  // redirect lands on the /callback page (or the paste field), so no loopback
  // listener is needed.
  async function openGoogleAiPlanOAuth() {
    oauthError = null
    callbackInput = ''
    try {
      const cb = dashboardCallback()
      const res = await api.googleAiPlanAuthorize(cb)
      oauthAuthUrl = res.authUrl || res.url
      pkceState = res.state || ''
      pkceCodeVerifier = res.codeVerifier || ''
      pkceRedirectUri = res.redirectUri || cb
      rememberPending({
        state: pkceState,
        verifier: pkceCodeVerifier,
        redirectUri: pkceRedirectUri,
        extra: { state: pkceState },
      })
      isOpen = true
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
      isOpen = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank', 'width=600,height=700')
      }
    } catch (err) {
      alert(`Failed to initiate authorization: ${err instanceof Error ? err.message : String(err)}`)
    }
  }
  function resetKiroMethod() {
    kiroMethod = null
  }

  async function openKiroOAuth() {
    oauthError = null
    callbackInput = ''
    copiedAuthUrl = false
    stopDevicePoll()
    resetKiroMethod()
    isOpen = true
  }

  async function startKiroDeviceFlow(authMethod: 'builder-id' | 'idc', startUrl = '', region = 'us-east-1') {
    oauthError = null
    copiedAuthUrl = false
    stopDevicePoll()
    isConnecting = true
    try {
      const res = await api.deviceStart(
        'kiro',
        authMethod === 'idc'
          ? { startUrl, region, authMethod: 'idc' }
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
      isOpen = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank')
      }
      devicePollTimer = setInterval(pollDeviceOnce, deviceInterval * 1000)
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
      isOpen = true
    }
  }

  async function pollDeviceOnce() {
    if (!isOpen || !deviceCode || isPollingDevice) return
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
        isOpen = false
        onConnected()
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
    if (providerId === 'kimchi' || providerId === 'xiaomi-mimo' || providerId === 'commandcode-go') {
      openSpecialAuthorize()
      return
    }
    isOpen = true
  }

  async function openSpecialAuthorize() {
    try {
      const cb = dashboardCallback()
      const res = providerId === 'kimchi'
        ? await api.kimchiAuthorize(cb)
        : providerId === 'commandcode-go'
          ? await api.commandCodeGoAuthorize(cb)
          : await api.mimoAuthorize(cb)
      oauthAuthUrl = res.url || res.authUrl
      customVerifier = (res as { codeVerifier?: string }).codeVerifier || ''
      if (providerId === 'commandcode-go') commandCodeGoState = (res as { state?: string }).state || ''
      rememberPending({
        state: (res as { state?: string }).state || '',
        verifier: customVerifier || undefined,
      })
      isOpen = true
      if (typeof window !== 'undefined' && oauthAuthUrl) {
        window.open(oauthAuthUrl, '_blank')
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
      isOpen = true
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
        isOpen = false
        onConnected()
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
    isOpen = true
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
      isOpen = true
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
          setAuthorizing(false)
          isOpen = false
          onConnected()
          onFreebuffAuthorized()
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
            setAuthorizing(false)
            isOpen = false
            onConnected()
            onFreebuffAuthorized()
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
      // ChatGPT (SIWC): a pasted callback URL carries the client_id OpenAI
      // issued for this host's registration. The exchange must send that id
      // back, or the grant is refused — the server-side loopback listener
      // normally consumes this redirect itself, and this is its fallback.
      let chatgptClientId: string | undefined
      if (providerId === 'chatgpt' && raw.includes('://')) {
        try {
          const pasted = new URL(raw.trim())
          const callbackError = pasted.searchParams.get('error')
          if (callbackError) {
            throw new Error(pasted.searchParams.get('error_description') || callbackError)
          }
          const callbackCode = pasted.searchParams.get('code') || ''
          if (!callbackCode) throw new Error('No authorization code found in URL')
          code = callbackCode
          redirectUri = `${pasted.origin}${pasted.pathname}`
          const issuedClientId = pasted.searchParams.get('client_id')
          if (issuedClientId) chatgptClientId = issuedClientId
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
          return
        }
      }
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
            isOpen = false
            onConnected()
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
            clientId: providerId === 'chatgpt' ? chatgptClientId : providerId === 'gitlab' ? gitlabClientId.trim() || undefined : undefined,
            clientSecret: providerId === 'gitlab' ? gitlabClientSecret.trim() || undefined : undefined,
            nonce: providerId === 'chatgpt' ? pkceNonce || undefined : undefined,
          })
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            isOpen = false
            onConnected()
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
            isOpen = false
            onConnected()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (isGoogleAiPlanOAuth) {
        if (!pkceCodeVerifier) {
          oauthError = 'The authorization session has not been started yet. Close this modal and click Log in again.'
          return
        }
        try {
          const res = await api.googleAiPlanExchange({
            code,
            codeVerifier: pkceCodeVerifier,
            redirectUri: redirectUri || pkceRedirectUri || undefined,
          })
          if (!res || (res as { error?: string })?.error) {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            isOpen = false
            onConnected()
          }
        } catch (err) {
          oauthError = err instanceof Error ? err.message : String(err)
        }
        return
      }
      if (isAuthCodeOAuth) {
        // The reconnect id is single-use: it rides this one exchange and is
        // cleared the moment it is consumed, so a later ordinary login on the
        // same page can never replay it onto an unrelated connection.
        const reconnectId = reconnectConnectionId
        if (reconnectId) onModalClose?.()
        try {
          const res = await api.authcodeExchange({
            provider: providerId,
            code,
            redirectUri: redirectUri || pkceRedirectUri || undefined,
            state: pkceState || undefined,
            reconnectConnectionId: reconnectId || undefined,
          })
          if (!res || (res as { error?: string })?.error || (res as { status?: string })?.status === 'error') {
            oauthError = (res as { error?: string })?.error || 'Authorization failed'
          } else {
            isOpen = false
            onConnected()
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
            isOpen = false
            onConnected()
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
          } else if (providerId === 'commandcode-go') {
            res = await api.commandCodeGoExchange({
              code: tok,
              state: commandCodeGoState || undefined,
            })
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
            isOpen = false
            onConnected()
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
            isOpen = false
            onConnected()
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
            isOpen = false
            onConnected()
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
            isOpen = false
            onConnected()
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
      if (pending?.state) {
        try {
          clearPending(window.localStorage, providerId, pending.state)
        } catch {
          /* ignore */
        }
      }
      if (res?.success === false || (res as { error?: string })?.error) {
        oauthError = (res as { error?: string })?.error || 'Authorization failed'
      } else {
        isOpen = false
        onConnected()
      }
    } catch (err) {
      oauthError = err instanceof Error ? err.message : String(err)
    } finally {
      isConnecting = false
    }
  }


</script>

<!-- 2. OAuth / Antigravity Connect Modal -->
{#if isOpen}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
      <div
        class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in"
        onclick={closeOAuthModal}
        role="presentation"
      ></div>
    <div class="relative w-full bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] fade-in max-w-lg p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">
          {reconnectConnectionId ? 'Reconnect' : 'Connect'} {providerName}
        </h2>
        <button
          type="button"
          onclick={closeOAuthModal}
          class="p-1 rounded text-text-muted hover:text-text-main cursor-pointer"
        >
          <span class="material-symbols-outlined text-lg">close</span>
        </button>
      </div>
      <KiroConnectPanel
        {providerId}
        bind:kiroMethod
        {deviceUserCode}
        bind:isConnecting
        {onConnected}
        onOpenDeviceFlow={startKiroDeviceFlow}
        onError={(message) => (oauthError = message)}
        onConnectingChange={(value) => (isConnecting = value)}
        onClose={() => (isOpen = false)}
        onStopDevicePoll={stopDevicePoll}
        resetSignal={kiroResetSignal}
      />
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
              : providerId === 'commandcode-go'
                ? 'http://localhost:20130/callback?apiKey=...&state=...&userId=...'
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
            onclick={closeOAuthModal}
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
