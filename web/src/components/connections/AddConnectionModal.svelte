<script lang="ts">
  // Port of upstream src/app/(dashboard)/dashboard/providers/[id]/AddApiKeyModal.js
  // Single/Bulk add, credential label per provider, Check (validate) button,
  // Priority + Proxy Pool, provider-specific sub-forms (Azure, Cloudflare
  // Workers AI, Ollama host, Region) and Save/Cancel footer.
  import Button from '../../lib/ui/Button.svelte'
  import { pushEscapeHandler } from '../../lib/ui/escapeStack'
  import { api, type CreateConnectionPayload, type ProxyPool } from '../../api/client'
  import { PROVIDER_CATALOG } from '../../lib/providers'
  import { planBulkAdd, saveBulkConnections, splitBulkPlan, type BulkAddEntry, type ImportResult } from '../../lib/bulk-add'

  interface Props {
    isOpen: boolean
    providerId?: string
    providerName?: string
    /** Custom OpenAI/Anthropic-compatible node — asks for a default model. */
    isCompatible?: boolean
    isAnthropic?: boolean
    /** Names of already saved connections, so bulk auto-naming never collides. */
    existingNames?: string[]
    proxyPools?: ProxyPool[]
    /** Save error reported by the parent. */
    error?: string
    /**
     * Called after the OpenDesign device sign-in created the connection
     * server-side, so the parent refreshes its list behind the modal.
     */
    onSignedIn?: () => void
    onClose: () => void
    onSubmit: (payload: CreateConnectionPayload) => Promise<void> | void
    onBulkDone?: () => void
  }

  let {
    isOpen,
    providerId = '',
    providerName = '',
    isCompatible = false,
    isAnthropic = false,
    existingNames = [],
    proxyPools = [],
    error = '',
    onSignedIn,
    onClose,
    onSubmit,
    onBulkDone,
  }: Props = $props()

  const NONE_PROXY_POOL_VALUE = '__none__'
  const BULK_PLACEHOLDER = 'name1|sk-key1\nname2|sk-key2\nsk-key-only-auto-named'

  // Field styling mirrors upstream shared Input/Select (bg-surface-2, rounded 10px).
  const labelCls = 'block text-sm font-medium text-text-main mb-1.5'
  const inputCls =
    'w-full py-2.5 px-3 text-sm text-text-main bg-surface-2 rounded-[10px] border border-transparent placeholder:text-text-muted/70 focus:outline-none focus:ring-2 focus:ring-brand-500/30 focus:border-brand-500/40 transition-all duration-150 ease-out'
  const selectWrapCls = 'relative'
  const selectCls =
    'w-full py-2.5 px-3 pr-10 text-sm text-text-main bg-surface-2 border border-transparent rounded-[10px] appearance-none focus:outline-none focus:ring-2 focus:ring-brand-500/30 focus:border-brand-500/40 transition-all duration-150'

  // Provider-specific branches (upstream AddApiKeyModal).
  let catalogItem = $derived(PROVIDER_CATALOG.find((p) => p.id === providerId))
  let providerAuthType = $derived(catalogItem?.authType || '')
  let providerAuthHint = $derived(catalogItem?.authHint || '')
  let providerWebsite = $derived(catalogItem?.website || '')
  let isCookie = $derived(providerAuthType === 'cookie' || catalogItem?.category === 'webCookie')
  // A browser-login provider stores a pasted session credential, not an API key.
  // The dashboard probe dispatcher already branches on authType 'cookie'
  // (connection_probe.go), so persisting 'apikey' here made every cookie
  // provider take the wrong probe path. Both submit paths read this one value.
  let connectionAuthType = $derived(isCompatible ? 'compatible' : isCookie ? 'cookie' : 'apikey')
  // Providers whose form collects more than a name and key keep the one-by-one path.
  let supportsBulkSave = $derived(
    connectionAuthType === 'apikey' && providerAuthType === 'apikey' && !!catalogItem &&
    !catalogItem.hidden && !catalogItem.noAuth && !catalogItem.authModes?.length && !catalogItem.regions?.length &&
    !catalogItem.credentialForm && !catalogItem.apiKeyOptionalWith &&
    !['azure', 'opendesign', 'ollama-local', 'mistral'].includes(providerId)
  )
  let isOllamaLocal = $derived(providerId === 'ollama-local')
  let isMistral = $derived(providerId === 'mistral')
  let formMistralUsageType = $state<'vibe' | 'api'>('vibe')
  let isXaiApiKey = $derived(providerId === 'xai' && !isCookie)
  let isAzure = $derived(providerId === 'azure')
  let isCloudflareAi = $derived(providerId === 'cloudflare-ai')
  // Gate on the catalog flag, not the provider id: keying off `providerId === 'bedrock'`
  // silently left every later AWS entry with no way to enter a profile at all.
  let usesAwsCredentialForm = $derived(catalogItem?.credentialForm === 'aws')
  let providerRegions = $derived(catalogItem?.regions || null)
  // opendesign pairs a runtime key with a separate account sign-in (control key)
  // for the Design Plan allowance; the control key is sealed into providerSpecificData.
  let isOpenDesign = $derived(providerId === 'opendesign')
  let formOpenDesignControlKey = $state('')
  // OpenDesign device sign-in (upstream decolua/9router@d64241e6): the vendor
  // web console only ever shows the runtime key, so the device flow is the
  // only way to capture the control key for the Design Plan allowance read.
  // The manual control-key field below stays as the fallback.
  let openDesignSignIn = $state<'idle' | 'starting' | 'waiting' | 'signed-in' | 'error'>('idle')
  let openDesignAuthUrl = $state('')
  let openDesignUserCode = $state('')
  let openDesignSignInError = $state('')
  let openDesignSignedInAs = $state('')
  let openDesignPollTimer: ReturnType<typeof setInterval> | null = null

  // DeepSeek's credential is a userToken, not a cookie, so it gets its own
  // label — the field holds a token and calling it a cookie would send the
  // operator to the wrong place in DevTools.
  let isDeepSeekWeb = $derived(providerId === 'deepseek-web')
  let credentialLabel = $derived(
    isMistral && formMistralUsageType === 'vibe'
      ? 'Vibe API Key'
      : isDeepSeekWeb
        ? 'User Token'
        : isCookie
          ? 'Cookie Value'
          : providerId === 'qoder'
            ? 'Personal Access Token (PAT)'
            : 'API Key'
  )
  let credentialPlaceholder = $derived(
    isMistral && formMistralUsageType === 'vibe'
      ? 'API Key from chat.mistral.ai/code/extensions'
      : isDeepSeekWeb
        ? 'the userToken from chat.deepseek.com localStorage'
      : isCookie
        ? providerId === 'grok-web'
          ? 'sso=xxxxx... or just the raw value'
          : providerId === 'gemini-web'
            ? '__Secure-1PSID=...; __Secure-1PSIDTS=...'
            : 'eyJhbGciOi...'
        : isXaiApiKey
          ? 'xai-...'
          : providerId === 'qoder'
            ? 'pt-...'
            : usesAwsCredentialForm
              ? 'AWS secret access key'
              : ''
  )
  let modalTitle = $derived(`Add ${providerName || providerId} ${credentialLabel}`)

  // Form state (single mode)
  let mode = $state<'single' | 'bulk'>('single')
  let formName = $state('')
  let formApiKey = $state('')
  let formDefaultModel = $state('')
  let formPriority = $state(1)
  let formProxyPoolId = $state(NONE_PROXY_POOL_VALUE)
  let formIgnoreRateLimit = $state(false)
  let formOllamaHostUrl = $state('')
  let azureData = $state({
    azureEndpoint: '',
    apiVersion: '2024-10-01-preview',
    deployment: '',
    deploymentMode: 'fixed',
    deploymentNames: '',
    organization: '',
  })
  let cloudflareAccountId = $state('')
  let region = $state('')
  // The AWS region lives here rather than in the shared `region` state: it is a
  // credential-scoped setting, not one of the catalog's fixed region choices, and the
  // AWS form has to keep working for a provider that declares no `regions` list.
  let awsData = $state({ accessKeyId: '', sessionToken: '', profile: '', region: '' })
  // In profile/SSO mode the connection carries no API key at all — the credential lives
  // in the local AWS config. Declared after awsData so the dependency is real rather
  // than a forward reference.
  let apiKeyOptionalWith = $derived(catalogItem?.apiKeyOptionalWith || '')
  let credentialIsOptional = $derived(apiKeyOptionalWith === 'profile' && awsData.profile.trim())

  let validating = $state(false)
  let validation = $state<'success' | 'failed' | null>(null)
  /** Set when the backend has no probe for this provider — no Valid/Invalid claim. */
  let validationNote = $state('')
  let saving = $state(false)
  /** The throwaway-browser sign-in is running, or its outcome. */
  let browserLogin = $state<'running' | 'done' | 'failed' | null>(null)
  let commandcodeImport = $state<'running' | 'done' | 'failed' | null>(null)
  let commandcodeImportNote = $state('')
  let browserLoginNote = $state('')
  /** The session read out of a browser that was already signed in. */
  let chromeImport = $state<'running' | 'done' | 'failed' | null>(null)
  let chromeImportNote = $state('')
  /** The site's own session cookie, for the providers whose WAF reads one. */
  let formDeepSeekCookie = $state('')

  // Bulk state
  let bulkText = $state('')
  let bulkResult = $state<ImportResult | null>(null)
  let checkBeforeSave = $state(false)
  let bulkProgress = $state('')
  let stopBulk = $state(false)
  let bulkRunning = $state(false)

  function closeDialog() {
    if (bulkRunning) stopBulk = true
    else onClose()
  }

  let bulkPlaceholder = $derived(
    isCloudflareAi
      ? 'name1|sk-key1|acc123456\nname2|sk-key2|def789012\nsk-key-only-auto-named'
      : providerId === 'qoder'
        ? 'name1|pt-xxxxx\nname2|pt-yyyyy\npt-only-auto-named'
        : BULK_PLACEHOLDER
  )

  $effect(() => {
    if (isOpen) {
      resetForm()
    }
  })

  // Upstream Modal parity: Escape closes, overlay click closes (see markup
  // below). Escape goes through the shared stack, so a dialog opened over this
  // one is dismissed first.
  $effect(() => {
    if (!isOpen) return
    return pushEscapeHandler(closeDialog)
  })

  function resetForm() {
    mode = 'single'
    stopOpenDesignPoll()
    openDesignSignIn = 'idle'
    openDesignAuthUrl = ''
    openDesignUserCode = ''
    openDesignSignInError = ''
    openDesignSignedInAs = ''
    formMistralUsageType = 'vibe'
    formName = isMistral ? 'Mistral Vibe' : ''
    formApiKey = ''
    formDefaultModel = ''
    formPriority = 1
    formProxyPoolId = NONE_PROXY_POOL_VALUE
    formIgnoreRateLimit = false
    formOllamaHostUrl = ''
    azureData = { azureEndpoint: '', apiVersion: '2024-10-01-preview', deployment: '', deploymentMode: 'fixed', deploymentNames: '', organization: '' }
    cloudflareAccountId = ''
    region = catalogItem?.defaultRegion || catalogItem?.regions?.[0]?.id || ''
    awsData = { accessKeyId: '', sessionToken: '', profile: '', region: region }
    validating = false
    validation = null
    validationNote = ''
    saving = false
    bulkText = ''
    bulkResult = null
    checkBeforeSave = false
    bulkProgress = ''
    stopBulk = false
  }

  function buildProviderSpecificData(): Record<string, unknown> | undefined {
    if (isMistral) {
      return { usageLane: formMistralUsageType }
    }
    if (isOllamaLocal && formOllamaHostUrl.trim()) {
      return { baseUrl: formOllamaHostUrl.trim() }
    }
    if (isAzure) {
      if (azureData.deploymentMode === 'pool') {
        // Pool mode: the deployment names become the connection's published
        // models; each request routes to this resource with the model as the
        // deployment (upstream 0641ab75).
        return {
          azureEndpoint: azureData.azureEndpoint,
          apiVersion: azureData.apiVersion,
          deploymentMode: 'pool',
          enabledModels: azureData.deploymentNames.split(',').map((s: string) => s.trim()).filter(Boolean),
          organization: azureData.organization,
        }
      }
      return {
        azureEndpoint: azureData.azureEndpoint,
        apiVersion: azureData.apiVersion,
        deployment: azureData.deployment,
        organization: azureData.organization,
      }
    }
    if (usesAwsCredentialForm) {
      return {
        accessKeyId: awsData.accessKeyId.trim(),
        profile: awsData.profile.trim(),
        // The session token is a credential, so it is written but never echoed back to
        // the edit form. A static ASIA… key without it fails with a clear message.
        ...(awsData.sessionToken.trim() ? { sessionToken: awsData.sessionToken.trim() } : {}),
        ...(awsData.region.trim() ? { region: awsData.region.trim() } : {}),
      }
    }
    if (isCloudflareAi) {
      return { accountId: cloudflareAccountId }
    }
    if (providerRegions && region) {
      return { region }
    }
    if (providerId === 'deepseek-web' && formDeepSeekCookie.trim()) {
      // The site's own session cookie. It is a credential: the WAF reads it,
      // and the server seals it with the rest.
      return { deepSeekCookie: formDeepSeekCookie.trim() }
    }
    if (isOpenDesign && formOpenDesignControlKey.trim()) {
      // Dual-key auth: the runtime key lives in apiKey; the account sign-in
      // control key (vela_ctrl_…) goes into providerSpecificData so the usage
      // plane can read the Design Plan allowance without touching model traffic.
      return { controlKey: formOpenDesignControlKey.trim() }
    }
    return undefined
  }

  /** Compatible nodes carry their pinned model as providerSpecificData.assignedModel. */
  function providerSpecificDataForSave(): Record<string, unknown> | undefined {
    const base = buildProviderSpecificData()
    const assignedModel = isCompatible ? formDefaultModel.trim() : ''
    if (!assignedModel) return base
    return { ...(base || {}), assignedModel }
  }

  async function runValidation(): Promise<boolean> {
    validating = true
    validationNote = ''
    try {
      const res = await api.validateProvider({
        provider: providerId,
        apiKey: formApiKey,
        providerSpecificData: buildProviderSpecificData(),
      })
      if (!res.supported) {
        validation = null
        validationNote = 'Auto-check is not available for this provider — the key is saved as-is.'
        return false
      }
      validation = res.valid ? 'success' : 'failed'
      validationNote = res.valid ? '' : res.error || 'Invalid API key'
      return res.valid
    } catch (err) {
      validation = 'failed'
      validationNote = err instanceof Error ? err.message : String(err)
      return false
    } finally {
      validating = false
    }
  }

  async function handleValidate() {
    await runValidation()
  }

  /**
   * OpenDesign device sign-in: one flow returns the runtime key AND the
   * control key, and the server saves the connection itself with the control
   * key sealed in providerSpecificData (the manual field below covers an
   * out-of-band key). A transient poll error keeps polling; only a terminal
   * answer (authorized / denied / expired) stops the loop.
   */
  async function startOpenDesignSignIn() {
    openDesignSignIn = 'starting'
    openDesignSignInError = ''
    openDesignSignedInAs = ''
    try {
      const res = await api.deviceStart('opendesign')
      openDesignAuthUrl = res.verification_uri_complete || res.verification_uri || ''
      openDesignUserCode = res.user_code || ''
      openDesignSignIn = 'waiting'
      if (typeof window !== 'undefined' && openDesignAuthUrl) {
        window.open(openDesignAuthUrl, '_blank')
      }
      await pollOpenDesignOnce(res.device_code, res.session || {})
      const interval = res.interval && res.interval > 0 ? res.interval : 2
      if (openDesignPollTimer) clearInterval(openDesignPollTimer)
      openDesignPollTimer = setInterval(() => {
        void pollOpenDesignOnce(res.device_code, res.session || {})
      }, interval * 1000)
    } catch (err) {
      openDesignSignIn = 'error'
      openDesignSignInError = err instanceof Error ? err.message : String(err)
    }
  }

  async function pollOpenDesignOnce(deviceCode: string, session: Record<string, unknown>) {
    if (openDesignSignIn !== 'waiting' || !deviceCode) return
    try {
      const res = await api.devicePoll('opendesign', deviceCode, session)
      if (res?.status === 'authorized') {
        stopOpenDesignPoll()
        openDesignSignIn = 'signed-in'
        openDesignSignedInAs = [res.name, res.email].filter(Boolean).join(' · ')
        onSignedIn?.()
      } else if (res?.status === 'error') {
        stopOpenDesignPoll()
        openDesignSignIn = 'error'
        openDesignSignInError = res.error || 'Authorization failed'
      }
    } catch {
      // A transient network failure is not the end of the sign-in: the next
      // poll retries, exactly like the backend treats it as pending.
    }
  }

  function stopOpenDesignPoll() {
    if (openDesignPollTimer) {
      clearInterval(openDesignPollTimer)
      openDesignPollTimer = null
    }
  }

  /**
   * Open a throwaway browser, sign in to Gemini Web there, and take the
   * session it captured.
   *
   * The browser closes and its profile is deleted as soon as the session is
   * read, so nothing is left running that could rotate the same cookies the
   * router is about to use. That is the whole reason this exists: a session
   * taken from a browser that keeps running is a session that expires, and
   * a sign-out that looks unexplained.
   */
  /**
   * Command Code CLI credential (upstream decolua/9router@b114fa9f): the
   * gateway reads ~/.commandcode/auth.json on its own host and returns the
   * apiKey, which lands in the form above for the operator to save.
   */
  async function handleCommandcodeAutoImport() {
    commandcodeImport = 'running'
    commandcodeImportNote = ''
    try {
      const res = await api.commandcodeAutoImport()
      const r = res as { found?: boolean; apiKey?: string; error?: string } | null
      if (!r || r.error || !r.found || !r.apiKey) {
        commandcodeImport = 'failed'
        commandcodeImportNote = r?.error || ''
      } else {
        formApiKey = r.apiKey
        validation = null
        validationNote = ''
        commandcodeImport = 'done'
      }
    } catch (err) {
      commandcodeImport = 'failed'
      commandcodeImportNote = err instanceof Error ? err.message : String(err)
    }
  }

  async function handleBrowserLogin() {
    browserLogin = 'running'
    browserLoginNote = 'A browser window is opening — sign in to Google there. It closes by itself.'
    try {
      const res = await api.geminiWebBrowserLogin()
      formApiKey = res.cookie
      browserLogin = 'done'
      browserLoginNote = 'Signed in. The cookie is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      browserLogin = 'failed'
      browserLoginNote = err instanceof Error ? err.message : String(err)
    }
  }

  /**
   * Open a throwaway browser, sign in to DeepSeek Web there, and take the
   * credential it captured.
   *
   * DeepSeek's credential is two things: the userToken the API authenticates
   * with, and the site's own cookies the WAF reads. Only a real sign-in
   * issues the first, and only a browser running the WAF's JavaScript
   * challenge renews the second — so the browser sign-in is what makes
   * refreshing the credential a button instead of a DevTools ritual.
   *
   * The browser closes and its profile is deleted as soon as the credential
   * is read, so nothing is left running that could rotate the same session
   * the router is about to use.
   */
  async function handleDeepSeekBrowserLogin() {
    browserLogin = 'running'
    browserLoginNote = 'A browser window is opening — sign in to DeepSeek there. It closes by itself.'
    try {
      const res = await api.deepSeekWebBrowserLogin()
      formApiKey = res.userToken
      formDeepSeekCookie = res.cookie
      browserLogin = 'done'
      browserLoginNote = 'Signed in. The credential is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      browserLogin = 'failed'
      browserLoginNote = err instanceof Error ? err.message : String(err)
    }
  }


  /**
   * Read the credential out of a browser that is already signed in to
   * DeepSeek.
   *
   * This is the convenient way in, and it is the one that matches how the
   * credential is actually held: the site keeps the API's userToken in
   * localStorage and the WAF's cookie in the cookie jar, and a browser the
   * operator is already signed in to has both.
   *
   * The trade is the one the server states: a browser that is running keeps
   * the same session the router renews, and the two cancel each other out.
   */
  async function handleDeepSeekChromeImport() {
    chromeImport = 'running'
    chromeImportNote = 'Reading the browser…'
    try {
      const res = await api.deepSeekWebImportChrome()
      formApiKey = res.userToken
      formDeepSeekCookie = res.cookie
      chromeImport = 'done'
      chromeImportNote = res.warning || 'The credential is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      chromeImport = 'failed'
      chromeImportNote = err instanceof Error ? err.message : String(err)
    }
  }
  /**
   * Read the session out of a browser that is already signed in.
   *
   * This is the convenient way in, and it carries a trade the throwaway
   * browser does not: a browser that is running keeps rotating the same
   * session this router renews, and the two cancel each other out. The
   * server says so when it finds one, and the note is shown here.
   */
  async function handleChromeImport() {
    chromeImport = 'running'
    chromeImportNote = 'Reading the browser…'
    try {
      const res = await api.geminiWebImportChrome()
      formApiKey = res.cookie
      chromeImport = 'done'
      chromeImportNote = res.warning || 'The session is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      chromeImport = 'failed'
      chromeImportNote = err instanceof Error ? err.message : String(err)
    }
  }

  /**
   * Save is blocked the same way upstream blocks it. The API key is required except when
   * the provider declares a `profile` stand-in and one was typed: in that mode the key
   * lives in the local AWS config and there is nothing to paste.
   */
  let saveDisabled = $derived(
    saving ||
      openDesignSignIn === 'signed-in' ||
      (!isOllamaLocal && !formName.trim()) ||
      (!credentialIsOptional && !formApiKey.trim()) ||
      (isCompatible && !formDefaultModel.trim()) ||
      (isAzure && (!azureData.azureEndpoint || !azureData.organization || (azureData.deploymentMode === 'pool' ? !azureData.deploymentNames.trim() : !azureData.deployment))) ||
      (isCloudflareAi && !cloudflareAccountId.trim()) ||
      // Static mode needs both halves of the key pair; profile mode needs a name to
      // resolve, and the API key becomes optional there.
      (usesAwsCredentialForm &&
        (credentialIsOptional
          ? !awsData.profile.trim() || !awsData.region.trim()
          : !awsData.accessKeyId.trim() || !awsData.region.trim()))
  )

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault()
    if (saveDisabled) return
    saving = true
    try {
      // Validate before saving so the connection gets a real test status.
      const isValid = await runValidation()
      await onSubmit({
        provider: providerId,
        authType: connectionAuthType,
        name: formName.trim(),
        apiKey: formApiKey,
        priority: formPriority,
        proxyPoolId: formProxyPoolId === NONE_PROXY_POOL_VALUE ? null : formProxyPoolId,
        ignoreRateLimit: formIgnoreRateLimit,
        testStatus: isValid ? 'active' : 'unknown',
        providerSpecificData: providerSpecificDataForSave(),
        ...(isCompatible ? { defaultModel: formDefaultModel.trim() } : {}),
      })
    } finally {
      saving = false
    }
  }

  async function handleBulkSubmit() {
    if (saving || bulkRunning) return
    const plan = planBulkAdd(bulkText.split('\n'), existingNames, { isCloudflareAi })
    if (!plan.length) return
    const provider = providerId
    const authType = connectionAuthType
    const ignoreRateLimit = formIgnoreRateLimit
    const stopped = () => stopBulk || !isOpen || provider !== providerId
    const report = (n: number) => { bulkProgress = `${n} / ${plan.length}` }
    saving = true
    bulkRunning = true
    stopBulk = false
    bulkResult = null
    report(0)
    const saveOne = async ({ name, apiKey, providerSpecificData }: BulkAddEntry) => {
      const res = await api.validateProvider({ provider, apiKey, providerSpecificData })
      await api.createConnection({
        provider, authType, name, apiKey, priority: 1, ignoreRateLimit, providerSpecificData,
        testStatus: res.supported && res.valid ? 'active' : 'unknown',
      })
    }
    const saveSingles = async (entries: BulkAddEntry[], done: number) => {
      let success = 0
      let failed = 0
      for (const entry of entries) {
        if (stopped()) break
        try {
          await saveOne(entry)
          success++
        } catch {
          failed++
        }
        report(done + success + failed)
      }
      return { success, failed, notSent: entries.length - success - failed }
    }
    try {
      if (supportsBulkSave && !checkBeforeSave) {
        // Cloudflare AI lines without an accountId cannot use the bulk
        // endpoint; they keep the single-create path (see splitBulkPlan).
        const [bulkPlan, singlePlan] = splitBulkPlan(plan, provider)
        bulkResult = bulkPlan.length
          ? await saveBulkConnections(bulkPlan, provider, ignoreRateLimit, api.createConnections, report, stopped)
          : { success: 0, failed: 0, unconfirmed: 0, notSent: 0 }
        const singles = await saveSingles(singlePlan, bulkResult.success + bulkResult.failed)
        bulkResult = {
          success: bulkResult.success + singles.success,
          failed: bulkResult.failed + singles.failed,
          unconfirmed: bulkResult.unconfirmed,
          notSent: bulkResult.notSent + singles.notSent,
        }
      } else {
        const singles = await saveSingles(plan, 0)
        bulkResult = { ...singles, unconfirmed: 0 }
      }
      if (bulkResult.success || bulkResult.unconfirmed) onBulkDone?.()
      if (bulkResult.success === plan.length) bulkText = ''
    } finally {
      saving = false
      bulkRunning = false
    }
  }
</script>

{#if isOpen}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in"
      onclick={closeDialog}
      role="presentation"
    ></div>
    <div class="relative w-full bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] fade-in max-w-md">
      <div class="flex items-center justify-between p-2 border-b border-border-subtle">
        <div class="flex items-center">
          <div class="hidden md:flex items-center gap-2 mr-4 ml-2">
            <button
              type="button"
              onclick={closeDialog}
              aria-label="Close"
              title="Close"
              class="w-4 h-4 rounded-full bg-[#FF5F56] hover:brightness-90 transition-all cursor-pointer flex items-center justify-center group/dot"
            >
              <span class="text-[9px] font-bold text-white opacity-0 group-hover/dot:opacity-100 transition-opacity leading-none">✕</span>
            </button>
            <div class="w-4 h-4 rounded-full bg-[#3a3a3a]/20 dark:bg-white/15 cursor-not-allowed"></div>
            <div class="w-4 h-4 rounded-full bg-[#3a3a3a]/20 dark:bg-white/15 cursor-not-allowed"></div>
          </div>
          <h2 class="text-lg font-semibold text-text-main">
            {modalTitle}
          </h2>
        </div>
        <button
          type="button"
          onclick={closeDialog}
          aria-label="Close"
          class="md:hidden p-1.5 rounded-[10px] text-text-muted hover:bg-surface-2 hover:text-text-main transition-colors cursor-pointer"
        >
          <span class="material-symbols-outlined text-[20px]">close</span>
        </button>
      </div>

      <div class="p-6 max-h-[calc(85vh-100px)] overflow-y-auto custom-scrollbar">
      <div class="flex flex-col gap-4">
        <!-- Mode switcher -->
        <div class="flex gap-2">
          <Button
            size="sm"
            disabled={saving}
            variant={mode === 'single' ? 'primary' : 'ghost'}
            onclick={() => {
              mode = 'single'
              bulkResult = null
            }}>Single</Button
          >
          <Button
            size="sm"
            disabled={saving}
            variant={mode === 'bulk' ? 'primary' : 'ghost'}
            onclick={() => {
              mode = 'bulk'
              bulkResult = null
            }}>Bulk Add</Button
          >
        </div>

        {#if mode === 'bulk'}
          <div class="flex flex-col gap-3">
            <p class="text-xs text-text-muted">
              {#if isCloudflareAi}
                One key per line. Format: <code>name|apiKey|accountId</code> or just <code>apiKey</code> (auto-named by index).
              {:else if providerId === 'qoder'}
                One PAT per line. Format: <code>name|pt-...</code> or just <code>pt-...</code> (auto-named by index).
              {:else}
                One key per line. Format: <code>name|apiKey</code> or just <code>apiKey</code> (auto-named by index).
              {/if}
            </p>
            <textarea
              class="w-full rounded border border-accent/30 bg-sidebar p-2 text-sm font-mono resize-y min-h-[140px] text-text-main focus:outline-none focus:ring-1 focus:ring-primary"
              placeholder={bulkPlaceholder}
              bind:value={bulkText}
              aria-label="Keys to import"
              disabled={saving}
              oninput={() => (bulkResult = null)}
            ></textarea>
            {#if supportsBulkSave}
              <label class="flex items-center gap-2 text-sm text-text-main">
                <input type="checkbox" bind:checked={checkBeforeSave} disabled={saving} />
                Check each key with the provider before saving (slower)
              </label>
              {#if !checkBeforeSave}
                <p class="text-xs text-text-muted">Keys are saved enabled and unverified. You can test them in Connections.</p>
              {/if}
            {/if}
            <div role="status" class="text-sm font-medium text-text-main">
              {#if bulkRunning}
                {stopBulk ? 'Stopping after the current request…' : `Saving ${bulkProgress}`}
              {:else if bulkResult}
                {bulkResult.success} added. {bulkResult.failed} failed.
                {#if bulkResult.notSent}{bulkResult.notSent} not sent.{/if}
                {#if bulkResult.unconfirmed}{bulkResult.unconfirmed} could not be confirmed. Check the list before retrying.{/if}
              {/if}
            </div>
            <div class="flex gap-2">
              <Button onclick={handleBulkSubmit} fullWidth disabled={saving || !bulkText.trim() || !!bulkResult}>
                {saving ? 'Adding...' : 'Add All Keys'}
              </Button>
              <Button onclick={closeDialog} variant="ghost" fullWidth disabled={bulkRunning && stopBulk}>
                {bulkRunning ? 'Stop' : bulkResult ? 'Done' : 'Cancel'}
              </Button>
            </div>
          </div>
        {:else}
          <form onsubmit={handleSubmit} class="flex flex-col gap-4">
            {#if isMistral}
              <div class="flex flex-col gap-1.5">
                <span class={labelCls}>Usage Lane / Key Type</span>
                <div class="grid grid-cols-2 gap-2">
                  <button
                    type="button"
                    class="flex flex-col items-start p-2.5 rounded-lg border text-left transition-all {formMistralUsageType === 'vibe' ? 'border-primary bg-primary/10 ring-1 ring-primary' : 'border-accent/20 bg-surface-2 hover:bg-surface-3'}"
                    onclick={() => {
                      formMistralUsageType = 'vibe'
                      if (!formName || formName === 'Mistral API') formName = 'Mistral Vibe'
                    }}
                  >
                    <div class="flex items-center gap-1.5 font-medium text-xs text-text-main">
                      <span class="size-2 rounded-full bg-purple-500"></span>
                      Vibe API Key
                    </div>
                    <span class="text-[11px] text-text-muted mt-0.5">$300/mo quota (Vibe Code)</span>
                  </button>
                  <button
                    type="button"
                    class="flex flex-col items-start p-2.5 rounded-lg border text-left transition-all {formMistralUsageType === 'api' ? 'border-primary bg-primary/10 ring-1 ring-primary' : 'border-accent/20 bg-surface-2 hover:bg-surface-3'}"
                    onclick={() => {
                      formMistralUsageType = 'api'
                      if (!formName || formName === 'Mistral Vibe') formName = 'Mistral API'
                    }}
                  >
                    <div class="flex items-center gap-1.5 font-medium text-xs text-text-main">
                      <span class="size-2 rounded-full bg-blue-500"></span>
                      Standard API Key
                    </div>
                    <span class="text-[11px] text-text-muted mt-0.5">Pay-as-you-go per token (PAYG)</span>
                  </button>
                </div>
                <div class="text-xs text-text-muted mt-0.5">
                  {#if formMistralUsageType === 'vibe'}
                    💡 Get key at: <a href="https://chat.mistral.ai/code/extensions" target="_blank" rel="noopener noreferrer" class="text-primary hover:underline">chat.mistral.ai/code/extensions</a> (Advanced section)
                  {:else}
                    💡 Get key at: <a href="https://console.mistral.ai/api-keys" target="_blank" rel="noopener noreferrer" class="text-primary hover:underline">console.mistral.ai/api-keys</a>
                  {/if}
                </div>
              </div>
            {/if}

            <div>
              <label for="connName" class={labelCls}>
                Name <span class="text-red-500">*</span>
              </label>
              <input
                id="connName"
                type="text"
                required
                bind:value={formName}
                placeholder={isOllamaLocal ? 'Ollama Local' : 'Production Key'}
                class={inputCls}
              />
            </div>

            {#if isOllamaLocal}
              <div class="flex gap-2">
                <div class="flex-1">
                  <label for="ollamaHost" class={labelCls}>Ollama Host URL</label>
                  <input
                    id="ollamaHost"
                    type="text"
                    bind:value={formOllamaHostUrl}
                    placeholder="http://localhost:11434"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div class="pt-8">
                  <Button variant="secondary" onclick={handleValidate} disabled={validating || saving}>
                    {validating ? 'Checking...' : 'Check'}
                  </Button>
                </div>
              </div>
            {:else}
              <div class="flex gap-2">
                <div class="flex-1">
                  <label for="connApiKey" class={labelCls}>
                    {credentialLabel}{#if credentialIsOptional}<span class="text-text-muted text-xs font-normal"> (optional in profile mode)</span>{/if}
                  </label>
                  <input
                    id="connApiKey"
                    type={isCookie ? 'text' : 'password'}
                    required={!credentialIsOptional}
                    bind:value={formApiKey}
                    placeholder={credentialPlaceholder}
                    class="{inputCls} font-mono"
                  />
                </div>
                <div class="pt-8">
                  <Button
                    variant="secondary"
                    onclick={handleValidate}
                    disabled={!formApiKey || validating || saving}
                  >
                    {validating ? 'Checking...' : 'Check'}
                  </Button>
                </div>
              </div>
            {/if}

            {#if providerId === 'commandcode'}
              <div class="flex flex-col gap-1.5">
                <div class="flex gap-2">
                  <Button
                    variant="secondary"
                    onclick={handleCommandcodeAutoImport}
                    disabled={commandcodeImport === 'running' || saving}
                  >
                    {commandcodeImport === 'running' ? 'Reading…' : 'Auto-import from this host'}
                  </Button>
                </div>
                <p class="text-xs {commandcodeImport === 'failed' ? 'text-red-500' : 'text-text-muted'}">
                  {#if commandcodeImport === 'failed'}
                    {commandcodeImportNote || 'Auto-import failed. Run \'commandcode login\' in a terminal on this host first.'}
                  {:else if commandcodeImport === 'done'}
                    Key found in ~/.commandcode/auth.json and filled in above — save the connection.
                  {:else}
                    Reads the Command Code CLI credential from ~/.commandcode/auth.json on the machine running the gateway.
                  {/if}
                </p>
              </div>
            {/if}

            {#if usesAwsCredentialForm}
              <div class="bg-sidebar/50 p-4 rounded-lg border border-accent/20 flex flex-col gap-3">
                <h3 class="font-semibold text-sm">AWS Bedrock Credentials</h3>
                <div>
                  <label for="awsAccessKeyId" class={labelCls}>Access Key ID</label>
                  <input
                    id="awsAccessKeyId"
                    type="text"
                    bind:value={awsData.accessKeyId}
                    placeholder="AKIA… / ASIA…"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div>
                  <label for="awsSessionToken" class={labelCls}>Session Token</label>
                  <input
                    id="awsSessionToken"
                    type="password"
                    bind:value={awsData.sessionToken}
                    placeholder="Only for temporary (ASIA…) keys"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div>
                  <label for="awsProfile" class={labelCls}>Profile</label>
                  <input
                    id="awsProfile"
                    type="text"
                    bind:value={awsData.profile}
                    placeholder="Name from ~/.aws/config"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div>
                  <label for="awsRegion" class={labelCls}>Region</label>
                  <input
                    id="awsRegion"
                    type="text"
                    bind:value={awsData.region}
                    placeholder="us-east-1"
                    class="{inputCls} font-mono"
                  />
                </div>
                <p class="text-xs text-text-muted mt-2">
                  SSO / profile (recommended): fill in Profile and Region, leave the API key empty,
                  then run <code>aws sso login --profile &lt;name&gt;</code> — credentials refresh
                  automatically. Static keys: put the AWS secret access key above and the key id
                  here, adding a Session Token for temporary keys. A profile, if set, takes
                  precedence over static keys.
                </p>
              </div>
            {/if}

            {#if validation === 'success' || validation === 'failed'}
              <div class="flex items-center gap-2 -mt-2">
                <span
                  class="inline-flex items-center gap-1.5 rounded-full font-semibold px-2.5 py-1 text-xs {validation === 'success'
                    ? 'bg-green-500/10 text-green-600 dark:text-green-400'
                    : 'bg-red-500/10 text-red-600 dark:text-red-400'}"
                >
                  {validation === 'success' ? 'Valid' : 'Invalid'}
                </span>
                {#if validationNote}
                  <span class="text-xs {validation === 'success' ? 'text-text-muted' : 'text-red-500'} break-words">{validationNote}</span>
                {/if}
              </div>
            {:else if validationNote}
              <p class="text-xs text-text-muted break-words -mt-2">{validationNote}</p>
            {/if}
            {#if isXaiApiKey}
              <p class="text-xs text-text-muted">
                Use a direct xAI API key from console.x.ai. This is separate from Grok Build OAuth.
              </p>
            {/if}
            {#if isCookie && providerAuthHint}
              <p class="text-xs text-text-muted">
                {providerAuthHint}
                {#if providerWebsite}
                  {' '}
                  <a href={providerWebsite} target="_blank" rel="noopener noreferrer" class="text-primary underline">
                    Open {providerWebsite.replace(/^https?:\/\//, '')}
                  </a>
                {/if}
              </p>
            {/if}

            {#if providerId === 'gemini-web'}
              <!--
                The warning is here rather than only in the catalog hint because
                this is where the credential is pasted, and the mistake it warns
                about is the one that signs the account out.
              -->
              <div class="rounded-[10px] border border-warning/40 bg-warning/10 p-3">
                <p class="text-xs font-semibold text-text-main">
                  Sign in through a throwaway browser
                </p>
                <p class="text-xs text-text-muted mt-1">
                  Google rotates <span class="font-mono">__Secure-1PSIDTS</span> every few minutes, and the
                  session is bound to it. A browser that is still open keeps rotating the same session this
                  router is about to use, and the two cancel each other out — which signs the account out. The
                  button below opens a browser with a profile of its own, reads the session out of it, then
                  closes it and deletes the profile, so nothing is left running that could rotate it.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleBrowserLogin}
                    disabled={browserLogin === 'running'}
                  >
                    {browserLogin === 'running' ? 'Waiting for the sign-in...' : 'Open a throwaway browser'}
                  </Button>
                </div>
                {#if browserLoginNote}
                  <p
                    class="text-xs mt-2 {browserLogin === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {browserLoginNote}
                  </p>
                {/if}
                <p class="text-xs text-text-muted mt-2">
                  No browser to open? Open an Incognito window instead, sign in, copy the whole cookie header
                  (DevTools → Application → Cookies, including
                  <span class="font-mono">__Secure-1PSIDTS</span>), then close the Incognito window
                  <span class="font-semibold">without signing out</span>.
                </p>
                <p class="text-xs text-text-muted mt-2">
                  Already signed in a browser? Read the session out of it instead — that browser is running,
                  so it keeps rotating the same session and the two will cancel each other out. Close it
                  first, or use the throwaway browser above.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleChromeImport}
                    disabled={chromeImport === 'running'}
                  >
                    {chromeImport === 'running' ? 'Reading the browser...' : 'Read it from an open browser'}
                  </Button>
                </div>
                {#if chromeImportNote}
                  <p
                    class="text-xs mt-2 {chromeImport === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {chromeImportNote}
                  </p>
                {/if}
                <p class="text-xs text-text-muted mt-2">
                  To run the router without renewing anything at all, set
                  <span class="font-mono">GEMINI_WEB_ROTATION=off</span> in the environment.
                </p>
              </div>
            {/if}

            {#if providerId === 'deepseek-web'}
              <!--
                DeepSeek's credential is two halves, and only a browser can
                produce them: the userToken the API authenticates with, and
                the site's own cookies the WAF reads. The warning is here
                rather than only in the catalog hint because this is where the
                credential is pasted.
              -->
              <div class="rounded-[10px] border border-warning/40 bg-warning/10 p-3">
                <p class="text-xs font-semibold text-text-main">
                  Sign in through a throwaway browser
                </p>
                <p class="text-xs text-text-muted mt-1">
                  The API authenticates with a <span class="font-mono">userToken</span> that only a real
                  sign-in issues — there is no refresh token to exchange — and the site's WAF reads a cookie
                  that only a browser running its JavaScript challenge renews. The button below opens a
                  browser with a profile of its own, reads both out of it, then closes it and deletes the
                  profile, so nothing is left running that could rotate them.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleDeepSeekBrowserLogin}
                    disabled={browserLogin === 'running'}
                  >
                    {browserLogin === 'running' ? 'Waiting for the sign-in...' : 'Open a throwaway browser'}
                  </Button>
                </div>
                {#if browserLoginNote}
                  <p
                    class="text-xs mt-2 {browserLogin === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {browserLoginNote}
                  </p>
                {/if}
                <p class="text-xs text-text-muted mt-2">
                  No browser to open? Open an Incognito window instead, sign in to
                  chat.deepseek.com, copy the <span class="font-mono">userToken</span> from DevTools →
                  Application → Local Storage, and copy the cookie header from DevTools → Application →
                  Cookies, then close the Incognito window
                  <span class="font-semibold">without signing out</span>.
                </p>
                <p class="text-xs text-text-muted mt-2">
                  Already signed in a browser? Read the credential out of it instead — that browser is
                  running, so it keeps the same session and the two will cancel each other out. Close it
                  first, or use the throwaway browser above.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleDeepSeekChromeImport}
                    disabled={chromeImport === 'running'}
                  >
                    {chromeImport === 'running' ? 'Reading the browser...' : 'Read it from an open browser'}
                  </Button>
                </div>
                {#if chromeImportNote}
                  <p
                    class="text-xs mt-2 {chromeImport === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {chromeImportNote}
                  </p>
                {/if}
              </div>
            {/if}

            {#if providerId === 'deepseek-web'}
              <div>
                <label for="connDeepSeekCookie" class={labelCls}>
                  Session cookie <span class="text-text-muted text-xs font-normal">(the site's own)</span>
                </label>
                <input
                  id="connDeepSeekCookie"
                  type="text"
                  bind:value={formDeepSeekCookie}
                  placeholder="ds_session_id=…; aws-waf-token=…"
                  class="{inputCls} font-mono"
                />
                <p class="text-xs text-text-muted mt-1">
                  The WAF reads this cookie, so a request without it is a request the site does not
                  recognise. It is sealed with the rest of the credential.
                </p>
              </div>
            {/if}
            {#if isOpenDesign}
              <div>
                <span class={labelCls}>Account sign-in</span>
                {#if openDesignSignIn === 'signed-in'}
                  <p class="text-xs text-success break-words">
                    Signed in{openDesignSignedInAs ? ` as ${openDesignSignedInAs}` : ''} — the connection was
                    created with the runtime key, and the control key is stored in provider-specific data.
                    Close this dialog to finish.
                  </p>
                {:else if openDesignSignIn === 'waiting'}
                  <p class="text-xs text-text-muted">
                    Waiting for approval. Open
                    <a href={openDesignAuthUrl} target="_blank" rel="noopener noreferrer" class="text-primary underline"
                      >the activation page</a
                    >
                    {#if openDesignUserCode} and enter code <span class="font-mono text-text-main">{openDesignUserCode}</span>{/if}.
                  </p>
                {:else}
                  <p class="text-xs text-text-muted mb-2">
                    The vendor console only shows the runtime key. Sign in here to obtain the control key
                    (vela_ctrl_…) for the Design Plan allowance read in one step.
                  </p>
                  <Button
                    variant="secondary"
                    size="sm"
                    loading={openDesignSignIn === 'starting'}
                    disabled={openDesignSignIn === 'starting'}
                    onclick={() => void startOpenDesignSignIn()}
                  >
                    Sign in with OpenDesign
                  </Button>
                {/if}
                {#if openDesignSignIn === 'error'}
                  <p class="text-xs text-red-500 break-words mt-1">
                    {openDesignSignInError || 'Sign-in failed.'} You can still paste the control key below.
                  </p>
                {/if}
              </div>
              <div>
                <label for="connOpenDesignControlKey" class={labelCls}>
                  Control key <span class="text-text-muted text-xs font-normal">(vela_ctrl_…)</span>
                </label>
                <input
                  id="connOpenDesignControlKey"
                  type="text"
                  bind:value={formOpenDesignControlKey}
                  placeholder="vela_ctrl_live_…"
                  class="{inputCls} font-mono"
                />
                <p class="text-xs text-text-muted mt-1">
                  Account sign-in key for the Design Plan allowance read. It never touches model
                  traffic; it is stored in provider-specific data only.
                </p>
              </div>
            {/if}

            {#if providerRegions}
              <div>
                <label for="connRegion" class={labelCls}>Region</label>
                <div class={selectWrapCls}>
                  <select
                    id="connRegion"
                    bind:value={region}
                    class={selectCls}
                  >
                    {#each providerRegions as r (r.id)}
                      <option value={r.id}>{r.label}</option>
                    {/each}
                  </select>
                  <div class="absolute inset-y-0 right-0 flex items-center pr-3 pointer-events-none text-text-muted">
                    <span class="material-symbols-outlined text-[20px]">expand_more</span>
                  </div>
                </div>
              </div>
            {/if}

            {#if isCompatible}
              <div>
                <label for="connDefaultModel" class={labelCls}>
                  Default Model <span class="text-red-500">*</span>
                </label>
                <input
                  id="connDefaultModel"
                  type="text"
                  bind:value={formDefaultModel}
                  placeholder={isAnthropic ? 'claude-3-5-sonnet-latest' : 'gpt-4o-mini'}
                  class="{inputCls} font-mono"
                />
              </div>
            {/if}

            {#if isOllamaLocal}
              <p class="text-xs text-text-muted">
                Leave blank to use <code>http://localhost:11434</code>. For remote Ollama, enter the full host URL (e.g. <code>http://192.168.1.10:11434</code>).
              </p>
            {/if}

            {#if isCloudflareAi}
              <div class="bg-sidebar/50 p-4 rounded-lg border border-accent/20 flex flex-col gap-3">
                <h3 class="font-semibold mb-3 text-sm">Cloudflare Workers AI</h3>
                <div>
                  <label for="cfAccountId" class={labelCls}>Account ID</label>
                  <input
                    id="cfAccountId"
                    type="text"
                    bind:value={cloudflareAccountId}
                    placeholder="abc123def456..."
                    class="{inputCls} font-mono"
                  />
                </div>
                <p class="text-xs text-text-muted mt-2">
                  Find your Account ID in the right sidebar of
                  <a href="https://dash.cloudflare.com" target="_blank" rel="noopener noreferrer" class="text-primary underline"
                    >dash.cloudflare.com</a
                  >
                </p>
              </div>
            {/if}

            {#if isAzure}
              <div class="bg-sidebar/50 p-4 rounded-lg border border-accent/20">
                <h3 class="font-semibold mb-3 text-sm">Azure OpenAI Configuration</h3>
                <div class="flex flex-col gap-3">
                  <div>
                    <label for="azureEndpoint" class={labelCls}>Azure Endpoint</label>
                    <input
                      id="azureEndpoint"
                      type="text"
                      bind:value={azureData.azureEndpoint}
                      placeholder="https://your-resource.openai.azure.com"
                      class="{inputCls} font-mono"
                    />
                  </div>
                  <div>
                    <label for="azureDeploymentMode" class={labelCls}>Deployment Routing</label>
                    <select
                      id="azureDeploymentMode"
                      bind:value={azureData.deploymentMode}
                      class="{inputCls}"
                    >
                      <option value="fixed">Single deployment</option>
                      <option value="pool">Deployment pool</option>
                    </select>
                  </div>
                  {#if azureData.deploymentMode === 'pool'}
                    <div>
                      <label for="azureDeploymentNames" class={labelCls}>Deployment Names</label>
                      <input
                        id="azureDeploymentNames"
                        type="text"
                        bind:value={azureData.deploymentNames}
                        placeholder="assistant-a, assistant-b"
                        class="{inputCls} font-mono"
                      />
                      <p class="mt-1 text-xs text-text-muted">Enter the Azure deployment names separated by commas.</p>
                    </div>
                  {:else}
                    <div>
                      <label for="azureDeployment" class={labelCls}>Deployment Name</label>
                      <input
                        id="azureDeployment"
                        type="text"
                        bind:value={azureData.deployment}
                        placeholder="gpt-4"
                        class="{inputCls} font-mono"
                      />
                    </div>
                  {/if}
                  <div>
                    <label for="azureApiVersion" class={labelCls}>API Version</label>
                    <input
                      id="azureApiVersion"
                      type="text"
                      bind:value={azureData.apiVersion}
                      placeholder="2024-10-01-preview"
                      class="{inputCls} font-mono"
                    />
                  </div>
                  <div>
                    <label for="azureOrganization" class={labelCls}>Organization</label>
                    <input
                      id="azureOrganization"
                      type="text"
                      bind:value={azureData.organization}
                      placeholder="Organization ID"
                      class="{inputCls} font-mono"
                    />
                  </div>
                </div>
              </div>
            {/if}

            {#if error}
              <p class="text-xs text-red-500 break-words">{error}</p>
            {/if}

            {#if isCompatible}
              <p class="text-xs text-text-muted">
                Enter the model ID exactly as your compatible endpoint expects it. This model will be saved as the
                connection default.
              </p>
            {/if}

            <div>
              <label for="connPriority" class={labelCls}>Priority</label>
              <input
                id="connPriority"
                type="number"
                min="1"
                bind:value={formPriority}
                class={inputCls}
              />
            </div>

            <div>
              <label for="connProxyPool" class={labelCls}>Proxy Pool</label>
              <div class={selectWrapCls}>
                <select
                  id="connProxyPool"
                  bind:value={formProxyPoolId}
                  class={selectCls}
                >
                  <option value={NONE_PROXY_POOL_VALUE}>None</option>
                  {#each proxyPools as pool (pool.id)}
                    <option value={pool.id}>{pool.name}</option>
                  {/each}
                </select>
                <div class="absolute inset-y-0 right-0 flex items-center pr-3 pointer-events-none text-text-muted">
                  <span class="material-symbols-outlined text-[20px]">expand_more</span>
                </div>
              </div>
            </div>

            {#if proxyPools.length === 0}
              <p class="text-xs text-text-muted">
                No active proxy pools available. Create one in Proxy Pools page first.
              </p>
            {/if}

            <div>
              <label class="flex items-center gap-2 text-xs text-text-main">
                <input
                  type="checkbox"
                  checked={formIgnoreRateLimit}
                  onchange={() => (formIgnoreRateLimit = !formIgnoreRateLimit)}
                  class="accent-primary"
                />
                <span class="font-medium">Ignore rate limit</span>
              </label>
              <p class="mt-1 text-[11px] text-text-subtle">
                Keep serving this connection while its rate-limit cooldown is active, instead of
                waiting the window out. Model locks and OAuth re-login parks still apply.
              </p>
            </div>

            <div class="flex gap-2">
              <Button type="submit" fullWidth disabled={saveDisabled}>
                {saving ? 'Saving...' : 'Save'}
              </Button>
              <Button onclick={closeDialog} variant="ghost" fullWidth>Cancel</Button>
            </div>
          </form>
        {/if}
      </div>
      </div>
    </div>
  </div>
{/if}
