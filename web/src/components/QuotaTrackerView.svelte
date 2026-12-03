<script lang="ts">
  // Port of Next.js ProviderLimits page logic for the Go dashboard quota page.
  // Matches upstream behavior: paginated provider fetch, per-connection quota
  // fetch + localStorage cache, auto-refresh w/ countdown + page visibility,
  // Claude throttling, provider/account filters, codex sort, expiring-first,
  // bulk turn off empty / on available, quota hide/show via settings,
  // and per-connection refresh/toggle/delete actions.
  import { onMount } from 'svelte'
  import ClaudeCacheTtl from './quota/ClaudeCacheTtl.svelte'
  import {
    api,
    type CodexResetCredit,
    type ConnectionUsageResponse,
    type GLMResetCard,
    type MiniMaxCheckinResult,
    type ProviderConnection,
  } from '../api/client'
  import {
    getCodexResetCreditExpiryLabel,
    getResetCreditConfirmation,
    getResetCreditWindowTitle,
    newResetCreditIdempotencyKey,
  } from '../lib/codexResetCredit'
  import { formatPlanExpiry, getPlanBadge, planLabel } from '../lib/planBadge'
  import { PROVIDER_CATALOG } from '../lib/providers'
  import { copyToClipboard } from '../lib/clipboard'
  import { emailPrivacy, formatEmailLabel } from '../lib/privacy'
  import Toggle from '../lib/ui/Toggle.svelte'
  import Menu from '../lib/ui/Menu.svelte'
  import MenuItem from '../lib/ui/MenuItem.svelte'
  import { maxPanelWidth, placePanel, placementStyle } from '../lib/ui/menuPosition'
  import { portal } from '../lib/ui/portal'
  import { getIconPath } from './connections/types'
  import EditConnectionModal, { type ConnectionUpdate } from './connections/EditConnectionModal.svelte'
  import QuotaTable from './quota/QuotaTable.svelte'
  import AutoPingScheduleModal, {
    type AutoPingSaveResult,
    type AutoPingSchedule,
  } from './quota/AutoPingScheduleModal.svelte'
  import {
    ACCOUNT_FILTER_OPTIONS,
    ACCOUNT_PAGE_SIZE_MAX,
    ACCOUNT_PAGE_SIZE_OPTIONS,
    AUTO_REFRESH_STORAGE_KEY,
    CLAUDE_REFRESH_INTERVAL_MS,
    DEPLETED_QUOTA_THRESHOLD,
    QUOTA_SORT_OPTIONS,
    REFRESH_INTERVAL_MS,
    buildLoadingState,
    calculatePercentage,
    filterQuotaStateByConnections,
    filterQuotasByVisibility,
    getConnectionsEmptyMessage,
    getConnectionsPaginationSummary,
    getHiddenQuotaRows,
    groupConnectionsByProvider,
    getProviderOptions,
    getQuotaCache,
    getQuotaVisibilityKey,
    getSafePagination,
    getSafeTotals,
    parseQuotaData,
    setQuotaCache,
    shouldResetPage,
    sortVisibleConnections,
    type Pagination,
    type ProviderConnectionLike,
    type QuotaEntry,
    type QuotaVisibility,
    type Totals,
  } from './quota/types'
  import {
    QUOTA_FETCH_CONCURRENCY,
    runQuotaFetchCycle,
    type QuotaFetchTarget,
  } from './quota/fetch'

  const CONNECTIONS_PAGE_SIZE = 20

  /**
   * The shape one provider's auto-ping settings key holds on the server.
   *
   * Two independent halves, exactly as upstream stores them
   * (src/shared/services/quotaAutoPing.js:289-290): `connections` says which
   * accounts opt into the reactive ping, `schedules` says when each account is
   * pinged on its own wall-clock slots. The dashboard only edits the first
   * half today, so the second is carried along verbatim on every write.
   */
  interface AutoPingSettings {
    connections?: Record<string, boolean>
    schedules?: Record<string, unknown>
  }

  interface Props {
    connections?: ProviderConnection[]
  }

  let { connections: initialConns = [] }: Props = $props()

  // ─── State ─────────────────────────────────────────────────────────────────
  let connections = $state<ProviderConnection[]>([])
  let quotaData = $state<Record<string, QuotaEntry>>({})
  let quotaLoading = $state<Record<string, boolean>>({})
  let quotaErrors = $state<Record<string, string>>({})
  // MiniMax Code daily check-in: last outcome per account + per-row busy flag.
  let minimaxCheckins = $state<Record<string, MiniMaxCheckinResult>>({})
  let minimaxCheckinBusy = $state<Record<string, boolean>>({})
  let autoRefresh = $state(true)
  let hasHydratedAutoRefresh = $state(false)
  let refreshingAll = $state(false)
  let countdown = $state(60)
  let connectionsLoading = $state(true)
  let deletingId = $state<string | null>(null)
  let togglingId = $state<string | null>(null)
  let bulkToggling = $state(false)

  // Filters
  let providerFilter = $state('all')
  let providerOptions = $state<string[]>([])
  let providerMenuOpen = $state(false)
  // The provider panel is `position: fixed` so it cannot be clipped by the
  // page's scroll container; measuring it against the trigger keeps it on
  // screen at phone widths (issue #224).
  let providerDropdownRoot: HTMLDivElement | null = $state(null)
  let providerDropdownPanel: HTMLDivElement | null = $state(null)
  let providerPanelStyle = $state('')

  /** The panel's preferred width, capped against the viewport at placement. */
  const PROVIDER_PANEL_MIN_WIDTH = '16rem'

  function placeProviderPanel(): void {
    const trigger = providerDropdownRoot?.querySelector('button')
    if (!trigger || !providerDropdownPanel) return
    providerPanelStyle = `${placementStyle(
      placePanel({
        align: 'left',
        rect: trigger.getBoundingClientRect(),
        panelWidth: providerDropdownPanel.offsetWidth,
      }),
    )};max-width:${maxPanelWidth()};min-width:min(${PROVIDER_PANEL_MIN_WIDTH}, ${maxPanelWidth()})`
  }

  let accountFilter = $state('all')
  let quotaSortMode = $state('default')
  let expiringFirst = $state(false)

  // The panel's width is only known once it renders, so placement runs on the
  // render that opens it rather than on the click.
  $effect(() => {
    if (providerMenuOpen && providerDropdownPanel) placeProviderPanel()
  })

  // Pagination
  let page = $state(1)
  let pageSize = $state(CONNECTIONS_PAGE_SIZE)
  let customPageSizeInput = $state(String(CONNECTIONS_PAGE_SIZE))
  let pagination = $state<Pagination>({
    page: 1,
    pageSize: CONNECTIONS_PAGE_SIZE,
    total: 0,
    totalPages: 1,
  })
  let totals = $state<Totals>({ eligibleConnections: 0, providerFilteredConnections: 0 })

  // Quota visibility (hidden rows), persisted via /api/settings quotaVisibility
  let quotaVisibility = $state<QuotaVisibility>({})
  type AutoPingProvider = 'claude' | 'codex' | 'commandcode-goat'
  type AutoPingScheduleEntry = AutoPingSchedule | { enabled: false } | unknown
  let autoPingMaps = $state<Record<AutoPingProvider, Record<string, boolean>>>({
    claude: {},
    codex: {},
    'commandcode-goat': {},
  })
  // The schedule half of the same settings key. It is kept apart from
  // autoPingMaps because the two are independent: the switch says "ping this
  // account when its window resets", the schedule says "ping it at 09:30 /
  // 14:30 / 19:30". Writing one must not delete the other.
  let autoPingSchedules = $state<Record<AutoPingProvider, Record<string, AutoPingScheduleEntry>>>({
    claude: {},
    codex: {},
    'commandcode-goat': {},
  })

  // The connection whose auto-ping settings are being edited. Null closes the
  // modal; the modal seeds its own fields from the same two maps the row reads,
  // so opening it twice in a row cannot show a stale schedule.
  let autoPingEditing = $state<ProviderConnection | null>(null)

  // The operator's own zone for the schedule preview. The browser is the only
  // place that knows it, and it must not be the process default: the dashboard
  // and the scheduler can run in different zones (a container in UTC, a browser
  // in Asia/Ho_Chi_Minh), and a preview labelled with the wrong zone is worse
  // than no preview.
  const localTimezone = $derived(
    (() => {
      try {
        return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
      } catch {
        return 'UTC'
      }
    })()
  )

  // Edit modal state. The modal itself owns its fields and payload (issue #158).
  let editingConnection = $state<ProviderConnection | null>(null)
  let copiedArnId = $state<string | null>(null)

  // Timers
  let intervalTimer: ReturnType<typeof setInterval> | null = null
  let countdownTimer: ReturnType<typeof setInterval> | null = null
  let tickCount = 0
  let initialLoadDone = false

  // ─── Helpers ───────────────────────────────────────────────────────────────

  // The controller of the quota cycle currently in flight, if any. Kept out of
  // $state: it is a cancellation handle, not something the view renders, so
  // putting it in the reactive graph would only add renders nobody reads.
  let quotaCycleController: AbortController | null = null

  // Runs one full pass over `targets`. Starting a pass supersedes any pass
  // still running: its reads are aborted and its late answers are dropped, so
  // a page change mid-refresh cannot leave rows blank or overwrite the new page.
  async function fetchQuotasFor(
    targets: QuotaFetchTarget[],
    visible: ProviderConnection[],
    force = false,
  ): Promise<void> {
    quotaErrors = filterQuotaStateByConnections(quotaErrors, visible)
    quotaData = filterQuotaStateByConnections(quotaData, visible)
    quotaLoading = buildLoadingState(targets)

    // Supersede the pass in flight before starting this one. Its reads are
    // aborted, so the browser stops waiting on answers no row will use and the
    // late ones can no longer overwrite the rows below.
    quotaCycleController?.abort()
    const controller = new AbortController()
    quotaCycleController = controller

    await runQuotaFetchCycle<ConnectionUsageResponse>({
      targets,
      signal: controller.signal,
      concurrency: QUOTA_FETCH_CONCURRENCY,
      force,
      fetch: (target, isForced) =>
        api.getConnectionUsage(target.id, isForced, controller.signal),
      onResult: (target, data) => {
        const quotaEntry: QuotaEntry = {
          quotas: parseQuotaData(target.provider, data),
          plan: data?.plan || null,
          message: data?.message || null,
          raw: data,
        }
        quotaData = { ...quotaData, [target.id]: quotaEntry }
        quotaErrors = { ...quotaErrors, [target.id]: '' }
        quotaLoading = { ...quotaLoading, [target.id]: false }
        setQuotaCache(target.id, quotaEntry)
      },
      onError: (target, error) => {
        quotaLoading = { ...quotaLoading, [target.id]: false }
        const message = error instanceof Error ? error.message : String(error)
        // 404-style: the connection was deleted underneath the page, which is
        // not a failure worth showing on a row that is about to disappear.
        if (message.toLowerCase().includes('not found')) return
        quotaErrors = { ...quotaErrors, [target.id]: message || 'Failed to fetch quota' }
      },
      onComplete: () => {
        if (quotaCycleController === controller) quotaCycleController = null
        refreshingAll = false
      },
    })
  }

  const KIRO_METHOD_LABELS: Record<string, string> = {
    'builder-id': 'AWS Builder ID',
    idc: 'IAM Identity Center',
    google: 'Google',
    github: 'GitHub',
    imported: 'Imported Token',
    api_key: 'API Key',
  }

  const AUTO_PING_SETTINGS_KEYS: Record<string, string> = {
    claude: 'claudeAutoPing',
    codex: 'codexAutoPing',
    'commandcode-goat': 'commandcode-goatAutoPing',
  }

  const AUTO_PING_TOOLTIPS: Record<string, string> = {
    claude: 'When your 5h quota runs out, auto-sends a request the moment it resets so a new window starts right away.',
    codex: 'Auto-starts the next 5h Codex window after reset by sending a tiny request. Consumes a small amount of quota.',
    'commandcode-goat':
      'Auto-starts the next 5h Command Code window after reset by sending a tiny request. Consumes a small amount of quota.',
  }

  // Antigravity names every account "Antigravity" in currentTier, so the label
  // comes from paidTier. Free and Plus share baseline quotas: when the provider
  // reports no paid tier the response cannot separate them, and the badge says
  // so instead of picking one.
  const ANTIGRAVITY_AMBIGUOUS_PLAN_TIP =
    'Antigravity reports Free or Plus; this response does not distinguish them.'

  // isAmbiguousPlan reads the server's own flag; the badge never re-derives the
  // uncertainty from the display text.
  function isAmbiguousPlan(raw: unknown): boolean {
    return (raw as { planAmbiguous?: unknown } | undefined)?.planAmbiguous === true
  }

  // Auto-ping was oauth-only because claude and codex are. Command Code
  // authenticates with a bearer key, so its row is eligible without oauth.
  function supportsAutoPing(conn: ProviderConnection): boolean {
    if (conn.provider === 'commandcode-goat') return true
    return (conn.provider === 'claude' || conn.provider === 'codex') && conn.authType === 'oauth'
  }

  function kiroMethodLabel(conn: ProviderConnectionLike): string {
    const m = (conn.providerSpecificData as Record<string, unknown> | undefined)?.authMethod as string | undefined
    if (m && KIRO_METHOD_LABELS[m]) return KIRO_METHOD_LABELS[m]
    return conn.authType === 'api_key' ? 'API Key' : 'OAuth'
  }

  function kiroRegion(conn: ProviderConnectionLike): string {
    const r = (conn.providerSpecificData as Record<string, unknown> | undefined)?.region as string | undefined
    if (r) return r
    const arn = (conn.providerSpecificData as Record<string, unknown> | undefined)?.profileArn
    const seg = typeof arn === 'string' ? arn.split(':')[3] : ''
    return seg || ''
  }

  function getConnectionSecondaryLabel(conn: ProviderConnectionLike): string | null {
    if (conn.name?.trim() && conn.email?.trim() && conn.name.trim() !== conn.email.trim()) {
      return conn.email.trim()
    }
    if (conn.name?.trim() && conn.displayName?.trim() && conn.name.trim() !== conn.displayName.trim()) {
      return conn.displayName.trim()
    }
    return null
  }

  // planBadgeOf reads the plan block off one connection's usage response. The
  // tier and, where the provider reports one, its end date are not quota
  // windows, so they are drawn as a badge in the card header rather than as a
  // row in the table. Only Codex carries an expiry: Anthropic's OAuth profile
  // reports the seat and never when it lapses.
  function planBadgeOf(connectionId: string) {
    return getPlanBadge(quotaData[connectionId]?.raw)
  }
  function getCodexResetCreditCount(quota?: QuotaEntry): number {
    const value = (quota?.raw as { resetCredits?: { availableCount?: unknown } } | undefined)?.resetCredits?.availableCount
    const count = typeof value === 'number' ? value : Number(value)
    return Number.isFinite(count) ? Math.max(0, count) : 0
  }

  // Codex reset credits. The counter on the row only says how many are left;
  // opening the chooser is what lists them, so the button costs nothing until
  // it is used.
  let resetCreditConn = $state<ProviderConnection | null>(null)
  let resetCreditList = $state<CodexResetCredit[]>([])
  let resetCreditSelected = $state('')
  let resetCreditLoading = $state(false)
  let resetCreditConsuming = $state(false)
  let resetCreditError = $state('')
  // One key per open session, reused across a retry so a double submit or a
  // retried request cannot redeem the same credit twice.
  let resetCreditIdempotencyKey = $state('')
  // availableCount drives the empty-state wording: a positive count with an
  // empty list means the details could not be read, which is a different
  // situation from having no credits at all.
  let resetCreditCount = $state(0)
  let resetCreditConfirming = $state(false)
  let resetCreditPending = $state<CodexResetCredit | null>(null)

  // GLM Reset Cards (Z.ai international). Mirrors the Codex reset credits flow.
  let glmResetCardConn = $state<ProviderConnection | null>(null)
  let glmResetCardList = $state<GLMResetCard[]>([])
  let glmResetCardSelected = $state('')
  let glmResetCardLoading = $state(false)
  let glmResetCardConsuming = $state(false)
  let glmResetCardError = $state('')
  let glmResetCardCount = $state(0)
  let glmResetCardConfirming = $state(false)
  let glmResetCardPending = $state<GLMResetCard | null>(null)

  // Redeeming spends the credit for good, so the chooser is two-step: pick a
  // credit, then confirm the irreversible action. Ported from OmniRoute's
  // CodexResetCreditsModal.
  function requestResetCredit(credit: CodexResetCredit) {
    if (resetCreditConsuming) return
    resetCreditPending = credit
    resetCreditConfirming = true
    resetCreditError = ''
  }

  function backToResetCreditList() {
    if (resetCreditConsuming) return
    resetCreditConfirming = false
    resetCreditPending = null
    resetCreditError = ''
  }


  function closeResetCredits() {
    if (resetCreditConsuming) return
    resetCreditConn = null
    resetCreditList = []
    resetCreditSelected = ''
    resetCreditError = ''
    resetCreditCount = 0
    resetCreditConfirming = false
    resetCreditPending = null
    resetCreditIdempotencyKey = ''
  }

  async function openResetCredits(conn: ProviderConnection) {
    resetCreditConn = conn
    resetCreditList = []
    resetCreditSelected = ''
    resetCreditError = ''
    resetCreditCount = 0
    resetCreditConfirming = false
    resetCreditPending = null
    // Mint here, not at declare time: an empty key is not "no key", it is a
    // key the server replaces with a fresh one per request, which is exactly
    // the double-redeem this was meant to prevent. Every attempt within one
    // open session then shares a key, so a retried or double-submitted confirm
    // cannot spend a second credit.
    resetCreditIdempotencyKey = newResetCreditIdempotencyKey()
    resetCreditLoading = true
    try {
      const res = conn.provider === 'claude'
        ? await api.listClaudeResetCredits(conn.id)
        : await api.listCodexResetCredits(conn.id)
      if (res?.error) {
        resetCreditError = res.error
        resetCreditList = []
        return
      }
      resetCreditList = res?.credits ?? []
      resetCreditCount = res?.availableCount ?? 0
      // The server returns them soonest-expiry first, so the default choice is
      // the one that frees the quota soonest.
      resetCreditSelected = resetCreditList[0]?.selectionToken ?? ''
    } catch (err) {
      resetCreditError = err instanceof Error ? err.message : 'Failed to load reset credits.'
    } finally {
      resetCreditLoading = false
    }
  }

  async function confirmResetCredit() {
    const conn = resetCreditConn
    const credit = resetCreditPending
    // The token is carried from the confirm step, not the radio selection, so
    // exactly the credit the warning was shown for is the one that gets spent.
    // An empty key would let the server mint a fresh one per request, which is
    // the double-spend this guard exists to prevent — refuse rather than send one.
    if (!conn || !credit || resetCreditConsuming || !resetCreditIdempotencyKey) return
    resetCreditConsuming = true
    resetCreditError = ''
    try {
      const res = conn.provider === 'claude'
        ? await api.consumeClaudeResetCredit(conn.id, credit.selectionToken, resetCreditIdempotencyKey)
        : await api.consumeCodexResetCredit(conn.id, credit.selectionToken, resetCreditIdempotencyKey)
      if (res?.error) {
        resetCreditError = res.error
        return
      }
      resetCreditConn = null
      resetCreditList = []
      resetCreditSelected = ''
      // The quota windows are what the user reset, so re-read them rather than
      // leaving a stale reading on screen.
      await refreshProvider(conn.id, conn.provider)
    } catch (err) {
      resetCreditError = err instanceof Error ? err.message : 'Failed to redeem the reset credit.'
    } finally {
      resetCreditConsuming = false
    }
  }

  // GLM Reset Cards handlers
  function requestGlmResetCard(credit: GLMResetCard) {
    if (glmResetCardConsuming) return
    glmResetCardPending = credit
    glmResetCardConfirming = true
    glmResetCardError = ''
  }

  function backToGlmResetCardList() {
    if (glmResetCardConsuming) return
    glmResetCardConfirming = false
    glmResetCardPending = null
    glmResetCardError = ''
  }

  function closeGlmResetCards() {
    if (glmResetCardConsuming) return
    glmResetCardConn = null
    glmResetCardList = []
    glmResetCardSelected = ''
    glmResetCardError = ''
    glmResetCardCount = 0
    glmResetCardConfirming = false
    glmResetCardPending = null
  }

  async function openGlmResetCards(conn: ProviderConnection) {
    glmResetCardConn = conn
    glmResetCardList = []
    glmResetCardSelected = ''
    glmResetCardError = ''
    glmResetCardCount = 0
    glmResetCardConfirming = false
    glmResetCardPending = null
    glmResetCardLoading = true
    try {
      const res = await api.getGlmResetCards(conn.id)
      if (res?.error) {
        glmResetCardError = res.error
        glmResetCardList = []
        return
      }
      glmResetCardList = res?.cards ?? []
      glmResetCardCount = res?.availableCount ?? 0
      // The server returns them soonest-expiry first, so the default choice is
      // the one that frees the quota soonest.
      glmResetCardSelected = glmResetCardList[0]?.recordId ?? ''
    } catch (err) {
      glmResetCardError = err instanceof Error ? err.message : 'Failed to load GLM reset cards.'
    } finally {
      glmResetCardLoading = false
    }
  }

  async function confirmGlmResetCard() {
    const conn = glmResetCardConn
    const credit = glmResetCardPending
    if (!conn || !credit || glmResetCardConsuming) return
    glmResetCardConsuming = true
    glmResetCardError = ''
    try {
      const res = await api.redeemGlmResetCard(conn.id, { recordId: credit.recordId, type: credit.type })
      if (res?.error) {
        glmResetCardError = res.error
        return
      }
      if (!res?.reset) {
        glmResetCardError = res?.message || 'Failed to redeem the reset card.'
        return
      }
      glmResetCardConn = null
      glmResetCardList = []
      glmResetCardSelected = ''
      // The quota windows are what the user reset, so re-read them rather than
      // leaving a stale reading on screen.
      await refreshProvider(conn.id, conn.provider)
    } catch (err) {
      glmResetCardError = err instanceof Error ? err.message : 'Failed to redeem the GLM reset card.'
    } finally {
      glmResetCardConsuming = false
    }
  }

  async function toggleAutoPing(connId: string, provider: string, enabled: boolean) {
    const key = AUTO_PING_SETTINGS_KEYS[provider]
    if (!key) return

    const currentConnections = autoPingMaps[provider as AutoPingProvider] || {}
    const nextConnections = { ...currentConnections, [connId]: enabled }
    const nextSchedules = autoPingSchedules[provider as AutoPingProvider] || {}

    autoPingMaps = {
      ...autoPingMaps,
      [provider]: nextConnections,
    }

    // Nested shape, Node parity (upstream quotaAutoPing.js:289-290): the
    // connections switch and the schedule map are two independent halves of
    // one settings key. The schedule half is carried along verbatim so
    // flipping a switch never deletes the schedule configured for that
    // account — and the server merges the two halves the same way.
    const payload = {
      [key]: {
        connections: nextConnections,
        schedules: nextSchedules,
      },
    }

    try {
      await api.updateSettings(payload)
    } catch (err) {
      console.error('Failed to update autoPing:', err)
    }
  }

  // Saving the schedule modal writes BOTH halves in one payload: the mode radio
  // decides the reactive switch and the schedule entry together, so a save that
  // only sent `schedules` would leave the switch on and let the reactive ping
  // keep firing alongside the schedule the operator just chose.
  async function saveAutoPingSchedule(result: AutoPingSaveResult) {
    const conn = autoPingEditing
    autoPingEditing = null
    if (!conn) return

    const provider = conn.provider as AutoPingProvider
    const key = AUTO_PING_SETTINGS_KEYS[provider]
    if (!key) return

    const nextConnections = { ...(autoPingMaps[provider] || {}), [conn.id]: result.reactive }
    const nextSchedules = { ...(autoPingSchedules[provider] || {}), [conn.id]: result.schedule }

    autoPingMaps = { ...autoPingMaps, [provider]: nextConnections }
    autoPingSchedules = { ...autoPingSchedules, [provider]: nextSchedules }

    try {
      await api.updateSettings({
        [key]: { connections: nextConnections, schedules: nextSchedules },
      })
    } catch (err) {
      console.error('Failed to update autoPing schedule:', err)
    }
  }

  // Edit modal. Fields, probe and payload live in EditConnectionModal (issue
  // #158); this only decides when it opens and who refreshes the list.
  function openEditModal(conn: ProviderConnection) {
    editingConnection = conn
  }

  async function saveEditingConnection(payload: ConnectionUpdate) {
    if (!editingConnection) return
    await api.updateConnection(editingConnection.id, payload)
    editingConnection = null
    await fetchConnections(page)
  }

  function copyArn(text?: string, id?: string) {
    if (!text || !id) return
    copyToClipboard(text)
    copiedArnId = id
    setTimeout(() => {
      if (copiedArnId === id) copiedArnId = null
    }, 2000)
  }

  function providerLabel(providerId: string): string {
    const cat = PROVIDER_CATALOG.find((p) => p.id === providerId || p.alias === providerId)
    return cat?.name || providerId
  }

  function isConnectionDepleted(conn: ProviderConnection): boolean {
    const quotas = quotaData[conn.id]?.quotas
    if (!quotas?.length) return false
    return quotas.some((q) => {
      if (!q.total || q.total <= 0) return false
      return calculatePercentage(q.used, q.total) <= DEPLETED_QUOTA_THRESHOLD
    })
  }

  function isActiveConn(conn: ProviderConnection): boolean {
    return conn.isActive === 1
  }

  function getConnectionLabel(conn: ProviderConnectionLike): string | null {
    return conn.name?.trim() || conn.email?.trim() || conn.displayName?.trim() || null
  }
  // ─── Data loading ──────────────────────────────────────────────────────────
  async function fetchConnections(targetPage = page): Promise<ProviderConnection[]> {
    try {
      const params = new URLSearchParams({
        page: String(targetPage),
        pageSize: String(pageSize),
        accountStatus: accountFilter,
        sort: 'priority',
      })
      if (providerFilter !== 'all') {
        params.set('provider', providerFilter)
      }
      const data = await api.getProvidersClientPage(params.toString())
      const connectionList = data.connections || []
      connections = connectionList
      providerOptions = getProviderOptions(data.providerOptions)
      pagination = getSafePagination(data.pagination, pageSize)
      totals = getSafeTotals(data.totals, connectionList.length, pagination.total)
      page = data.pagination?.page || targetPage
      return connectionList
    } catch (error) {
      console.error('Error fetching connections:', error)
      connections = []
      providerOptions = []
      pagination = { page: 1, pageSize, total: 0, totalPages: 1 }
      totals = { eligibleConnections: 0, providerFilteredConnections: 0 }
      return []
    }
  }

  // Refreshes one connection on its own. The per-row button must not cancel the
  // page-wide pass still working through the other rows, so this read owns its
  // controller and nothing else aborts it.
  async function fetchQuota(
    connectionId: string,
    provider: string,
    { force = false }: { force?: boolean } = {},
  ): Promise<void> {
    quotaLoading = { ...quotaLoading, [connectionId]: true }
    quotaErrors = { ...quotaErrors, [connectionId]: '' }
    const controller = new AbortController()

    await runQuotaFetchCycle<ConnectionUsageResponse>({
      targets: [{ id: connectionId, provider }],
      signal: controller.signal,
      force,
      fetch: (target, isForced) =>
        api.getConnectionUsage(target.id, isForced, controller.signal),
      onResult: (target, data) => {
        const quotaEntry: QuotaEntry = {
          quotas: parseQuotaData(target.provider, data),
          plan: data?.plan || null,
          message: data?.message || null,
          raw: data,
        }
        quotaData = { ...quotaData, [target.id]: quotaEntry }
        quotaErrors = { ...quotaErrors, [target.id]: '' }
        quotaLoading = { ...quotaLoading, [target.id]: false }
        setQuotaCache(target.id, quotaEntry)
      },
      onError: (target, error) => {
        quotaLoading = { ...quotaLoading, [target.id]: false }
        const message = error instanceof Error ? error.message : String(error)
        // 404-style: the connection is gone, which is not a failure worth
        // showing on a row that is about to disappear.
        if (message.toLowerCase().includes('not found')) return
        quotaErrors = { ...quotaErrors, [target.id]: message || 'Failed to fetch quota' }
      },
    })
  }

  async function refreshProvider(connectionId: string, provider: string): Promise<void> {
    await fetchQuota(connectionId, provider, { force: true })
  }

  // MiniMax Code daily check-in (magpie's /checkin). The background loop claims
  // every 30 minutes when enabled; this reads the last outcome and lets the
  // operator claim one account right away.
  async function loadMiniMaxCheckins(): Promise<void> {
    try {
      const res = await api.getMiniMaxCheckins()
      minimaxCheckins = res.checkins || {}
    } catch {
      // The ledger is best-effort; a missing file just means no outcome yet.
    }
  }

  async function checkInMiniMaxNow(conn: ProviderConnection): Promise<void> {
    if (minimaxCheckinBusy[conn.id]) return
    minimaxCheckinBusy = { ...minimaxCheckinBusy, [conn.id]: true }
    try {
      const result = await api.miniMaxCheckinNow(conn.id)
      minimaxCheckins = { ...minimaxCheckins, [conn.id]: result }
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      minimaxCheckins = {
        ...minimaxCheckins,
        [conn.id]: {
          outcome: 'failed',
          credit: 0,
          streak: 0,
          message,
          provider: conn.provider,
          account: conn.name || conn.email || conn.id,
          accountId: conn.id,
          checkedAt: new Date().toISOString(),
        },
      }
    } finally {
      minimaxCheckinBusy = { ...minimaxCheckinBusy, [conn.id]: false }
    }
  }

  async function refreshAll(force = false): Promise<void> {
    if (refreshingAll) return
    refreshingAll = true
    countdown = REFRESH_INTERVAL_MS / 1000

    // Throttle Claude: poll its quota every Nth auto-tick (manual force bypasses)
    const tick = ++tickCount
    const claudeEvery = Math.round(CLAUDE_REFRESH_INTERVAL_MS / REFRESH_INTERVAL_MS)
    const shouldFetch = (conn: ProviderConnection) =>
      force || conn.provider !== 'claude' || tick % claudeEvery === 0

    try {
      const visibleConnections = await fetchConnections(page)
      await fetchQuotasFor(visibleConnections.filter(shouldFetch), visibleConnections, force)
    } catch (error) {
      console.error('Error refreshing all providers:', error)
      refreshingAll = false
    }
  }

  // ─── Connection actions ────────────────────────────────────────────────────
  async function handleDeleteConnection(id: string): Promise<void> {
    if (!window.confirm('Delete this connection?')) return
    deletingId = id
    try {
      await api.deleteConnection(id)
      const cache = getQuotaCache()
      if (cache[id]) {
        delete cache[id]
        try {
          window.localStorage.setItem('quotaCacheData', JSON.stringify(cache))
        } catch (e) {
          console.error('Error deleting cache entry:', e)
        }
      }
      // Reconcile page after delete (stay on page or move back if empty)
      await fetchConnections(page)
    } catch (error) {
      console.error('Error deleting connection:', error)
    } finally {
      deletingId = null
    }
  }

  async function handleToggleConnectionActive(id: string, nextActive: boolean): Promise<void> {
    togglingId = id
    try {
      await api.updateConnection(id, { isActive: nextActive ? 1 : 0 })
      connections = connections.map((c) =>
        c.id === id ? { ...c, isActive: nextActive ? 1 : 0 } : c,
      )
    } catch (error) {
      console.error('Error updating connection status:', error)
    } finally {
      togglingId = null
    }
  }

  async function bulkSetActive(targetIds: string[], nextActive: boolean): Promise<void> {
    if (!targetIds.length || bulkToggling) return
    bulkToggling = true
    try {
      await Promise.allSettled(
        targetIds.map((id) =>
          api.updateConnection(id, { isActive: nextActive ? 1 : 0 }).then(() => {
            connections = connections.map((c) =>
              c.id === id ? { ...c, isActive: nextActive ? 1 : 0 } : c,
            )
          }),
        ),
      )
    } catch (error) {
      console.error('Error bulk toggling connections:', error)
    } finally {
      bulkToggling = false
    }
  }

  function handleDisableDepleted(): void {
    const ids = connections
      .filter((c) => isActiveConn(c) && isConnectionDepleted(c))
      .map((c) => c.id)
    void bulkSetActive(ids, false)
  }

  function handleEnableAvailable(): void {
    const ids = connections
      .filter((c) => !isActiveConn(c) && !isConnectionDepleted(c))
      .map((c) => c.id)
    void bulkSetActive(ids, true)
  }

  // ─── Quota visibility ──────────────────────────────────────────────────────
  async function updateQuotaVisibility(
    nextVisibility: QuotaVisibility,
    previousVisibility: QuotaVisibility,
  ): Promise<void> {
    quotaVisibility = nextVisibility
    try {
      await api.patchSettings({ quotaVisibility: nextVisibility })
    } catch (error) {
      console.error('Error updating quota visibility:', error)
      quotaVisibility = previousVisibility
    }
  }

  function antigravityFamilyUnhide(hidden: Set<string>, key: string): void {
    // Hiding an antigravity family row unhides its member rows
    if (key === 'gemini') {
      for (const k of hidden) {
        if (k.startsWith('gemini-') && !k.includes('image')) hidden.delete(k)
      }
    } else if (key === 'claude') {
      for (const k of hidden) {
        if (k.startsWith('claude-')) hidden.delete(k)
      }
    }
  }

  function handleHideQuota(provider: string, quotaRow: { modelKey?: string; name?: string }): void {
    const key = getQuotaVisibilityKey(quotaRow)
    if (!provider || !key) return
    const previous = quotaVisibility
    const providerVisibility = previous[provider] || {}
    const hidden = new Set(providerVisibility.hidden || [])
    hidden.add(key)
    antigravityFamilyUnhide(hidden, key)
    const next: QuotaVisibility = {
      ...previous,
      [provider]: { ...providerVisibility, hidden: [...hidden] },
    }
    void updateQuotaVisibility(next, previous)
  }

  function handleShowQuota(provider: string, quotaRow: { modelKey?: string; name?: string }): void {
    const key = getQuotaVisibilityKey(quotaRow)
    if (!provider || !key) return
    const previous = quotaVisibility
    const providerVisibility = previous[provider] || {}
    const hidden = new Set(providerVisibility.hidden || [])
    hidden.delete(key)
    antigravityFamilyUnhide(hidden, key)
    const next: QuotaVisibility = {
      ...previous,
      [provider]: { ...providerVisibility, hidden: [...hidden] },
    }
    void updateQuotaVisibility(next, previous)
  }

  // ─── Derived ───────────────────────────────────────────────────────────────
  let sortedConnections = $derived.by<ProviderConnection[]>(() =>
    sortVisibleConnections(
      connections,
      quotaData,
      expiringFirst,
      providerFilter,
      quotaSortMode,
    ),
  )

  // Group the sorted rows by provider so the tracker reads as collapsible
  // sections instead of one long flat list. Until the operator toggles a
  // section, the first provider opens and the rest start collapsed.
  let groupedConnections = $derived(groupConnectionsByProvider(sortedConnections))
  let collapsedProviders = $state<Record<string, boolean> | null>(null)
  let groupCollapsed = $derived.by<Record<string, boolean>>(() => {
    if (collapsedProviders !== null) return collapsedProviders
    const initial: Record<string, boolean> = {}
    groupedConnections.forEach((group, index) => {
      initial[group.provider] = index !== 0
    })
    return initial
  })
  function toggleProviderGroup(provider: string): void {
    const base = groupCollapsed
    collapsedProviders = { ...base, [provider]: !base[provider] }
  }

  let hasEligibleConnections = $derived(totals.eligibleConnections > 0)
  let hasVisibleConnections = $derived(sortedConnections.length > 0)
  let emptyState = $derived(getConnectionsEmptyMessage(totals, providerFilter, accountFilter))
  let connectionsPageSummary = $derived(getConnectionsPaginationSummary(pagination))
  let isCustomPageSize = $derived(!ACCOUNT_PAGE_SIZE_OPTIONS.includes(pageSize))
  let selectedProviderLabel = $derived(
    providerFilter === 'all' ? 'All providers' : providerLabel(providerFilter),
  )

  // ─── Auto-refresh lifecycle ────────────────────────────────────────────────
  function stopTimers(): void {
    if (intervalTimer) {
      clearInterval(intervalTimer)
      intervalTimer = null
    }
    if (countdownTimer) {
      clearInterval(countdownTimer)
      countdownTimer = null
    }
  }

  function startTimers(): void {
    stopTimers()
    intervalTimer = setInterval(() => {
      void refreshAll()
    }, REFRESH_INTERVAL_MS)
    countdownTimer = setInterval(() => {
      countdown = countdown <= 1 ? REFRESH_INTERVAL_MS / 1000 : countdown - 1
    }, 1000)
  }

  // Persist auto-refresh preference
  $effect(() => {
    if (!hasHydratedAutoRefresh) return
    window.localStorage.setItem(AUTO_REFRESH_STORAGE_KEY, String(autoRefresh))
  })

  // Start/stop timers on auto-refresh changes
  $effect(() => {
    if (!hasHydratedAutoRefresh) return
    if (autoRefresh) {
      startTimers()
    } else {
      stopTimers()
    }
    return () => stopTimers()
  })

  // Refetch connections when pagination/filter inputs change (skip first run;
  // the initial load happens in onMount)
  $effect(() => {
    void page
    void pageSize
    void accountFilter
    void providerFilter
    if (!initialLoadDone) return
    void fetchConnections(page)
  })

  onMount(() => {
    // Seed from props to avoid a flash of empty state
    if (initialConns.length > 0 && connections.length === 0) {
      connections = initialConns
    }

  // A filter is not navigation, so the URL is rewritten rather than pushed:
  // the back button must not walk through every provider the operator clicked
  // through. 'all' removes the parameter instead of pinning it.
  $effect(() => {
    void providerFilter
    if (!initialLoadDone || typeof window === 'undefined') return
    const url = new URL(window.location.href)
    if (providerFilter && providerFilter !== 'all') {
      url.searchParams.set('provider', providerFilter)
    } else {
      url.searchParams.delete('provider')
    }
    if (url.href !== window.location.href) {
      window.history.replaceState(window.history.state, '', url)
    }
  })

  // An unknown provider yields an empty list and an empty dropdown, so the
  // deep link is released once the real option list is known.
  $effect(() => {
    if (!initialLoadDone || providerFilter === 'all') return
    if (providerOptions.length === 0) return
    if (providerOptions.includes(providerFilter)) return
    providerFilter = 'all'
  })

    // A ?provider= deep link must survive a reload and be shareable, so the
    // filter starts from the URL rather than always 'all'. An unknown value is
    // kept until the option list arrives, then dropped — ignoring it up front
    // would silently un-filter the page for anyone holding an old bookmark.
    const deepLinkProvider = new URLSearchParams(window.location.search).get('provider')
    if (deepLinkProvider) providerFilter = deepLinkProvider

    // Hydrate auto-refresh preference
    const stored = window.localStorage.getItem(AUTO_REFRESH_STORAGE_KEY)
    autoRefresh = stored === null ? true : stored === 'true'
    hasHydratedAutoRefresh = true

    // Load quota visibility settings
    api
      .getSettings()
      .then((s) => {
        const raw = s as unknown as Record<string, unknown>
        quotaVisibility = (raw?.quotaVisibility as QuotaVisibility) || {}
        // Nested shape from the server (Node parity): the settings key holds
        // two independent halves — the connections switch and the schedule map.
        const claudeConfig = raw?.claudeAutoPing as AutoPingSettings | undefined
        const codexConfig = raw?.codexAutoPing as AutoPingSettings | undefined
        const commandCodeConfig = raw?.['commandcode-goatAutoPing'] as AutoPingSettings | undefined

        autoPingMaps = {
          claude: claudeConfig?.connections || {},
          codex: codexConfig?.connections || {},
          'commandcode-goat': commandCodeConfig?.connections || {},
        }
        autoPingSchedules = {
          claude: claudeConfig?.schedules || {},
          codex: codexConfig?.schedules || {},
          'commandcode-goat': commandCodeConfig?.schedules || {},
        }
      })
      .catch(() => {})

    // Initial data load
    void (async () => {
      connectionsLoading = true
      const visibleConnections = await fetchConnections(page)
      connectionsLoading = false
      initialLoadDone = true
      await fetchQuotasFor(visibleConnections, visibleConnections)
      void loadMiniMaxCheckins()
    })()

    // Pause auto-refresh when tab hidden (Page Visibility API)
    function handleVisibilityChange(): void {
      if (document.hidden) {
        stopTimers()
      } else if (autoRefresh && hasHydratedAutoRefresh) {
        startTimers()
      }
    }
    document.addEventListener('visibilitychange', handleVisibilityChange)

    // The provider filter closes when a click lands outside either the trigger
    // or the panel. The panel is `position: fixed` and detached from the
    // trigger's subtree, so `closest()` on an ancestor id would no longer
    // cover it (issue #224).
    function handleDocClick(e: MouseEvent): void {
      const target = e.target as HTMLElement | null
      if (
        !providerDropdownRoot?.contains(target) &&
        !providerDropdownPanel?.contains(target)
      ) {
        providerMenuOpen = false
      }
    }
    document.addEventListener('click', handleDocClick)

    function repositionProviderPanel(): void {
      placeProviderPanel()
    }
    window.addEventListener('resize', repositionProviderPanel)
    window.addEventListener('scroll', repositionProviderPanel, true)

    return () => {
      stopTimers()
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      document.removeEventListener('click', handleDocClick)
      window.removeEventListener('resize', repositionProviderPanel)
      window.removeEventListener('scroll', repositionProviderPanel, true)
    }
  })

  // ─── Page-size handlers ────────────────────────────────────────────────────
  function handlePageSizeChange(nextPageSize: number): void {
    page = 1
    pageSize = nextPageSize
    customPageSizeInput = String(nextPageSize)
  }

  function commitCustomPageSize(): void {
    const parsed = Number.parseInt(customPageSizeInput, 10)
    if (!Number.isFinite(parsed)) {
      customPageSizeInput = String(pageSize)
      return
    }
    const next = Math.min(ACCOUNT_PAGE_SIZE_MAX, Math.max(1, parsed))
    page = 1
    pageSize = next
    customPageSizeInput = String(next)
  }

  function handleCustomPageSizeKeydown(event: KeyboardEvent): void {
    if (event.key !== 'Enter') return
    commitCustomPageSize()
  }

  function handleAccountFilterChange(): void {
    page = 1
  }

  function selectProviderFilter(next: string): void {
    if (shouldResetPage(providerFilter, next)) page = 1
    providerFilter = next
    providerMenuOpen = false
  }
</script>

<div class="space-y-6">
  <!-- Header Controls -->
  <!-- Header Controls: what the operator filters by stays visible, and every
       verb moves into one menu. Email masking, expiring-first ordering, both
       bulk toggles, auto-refresh and refresh were six more controls in this
       row, which is what made it wrap onto a second line (issue #224). -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-end">
    <div class="flex flex-wrap items-center gap-1.5">
      <!-- Provider filter dropdown -->
      <div class="relative" bind:this={providerDropdownRoot}>
        <button
          type="button"
          onclick={() => (providerMenuOpen = !providerMenuOpen)}
          class="flex h-11 sm:h-8 items-center justify-between gap-1 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main transition-colors hover:bg-surface-3"
          aria-haspopup="menu"
          aria-expanded={providerMenuOpen}
          title="Filter quota providers"
        >
          <span class="flex min-w-0 items-center gap-1.5">
            {#if providerFilter === 'all'}
              <span class="material-symbols-outlined text-[14px] text-text-muted">apps</span>
            {:else}
              <img
                src={getIconPath(providerFilter)}
                alt={providerFilter}
                class="size-[18px] rounded object-contain"
                onerror={(e) => {
                  ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                }}
              />
            {/if}
            <span class="hidden truncate lg:inline">{selectedProviderLabel}</span>
          </span>
          <span class="material-symbols-outlined text-[14px] text-text-muted">expand_more</span>
        </button>

        {#if providerMenuOpen}
          <div
            use:portal
            bind:this={providerDropdownPanel}
            role="menu"
            aria-label="Filter quota providers"
            tabindex="-1"
            style={providerPanelStyle}
            class="fixed z-50 w-max rounded-xl border border-border bg-surface p-1.5 shadow-[var(--shadow-elev)]"
          >
            <button
              type="button"
              onclick={() => selectProviderFilter('all')}
              class="flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-sm transition-colors {providerFilter ===
              'all'
                ? 'bg-brand-500/10 text-brand-500'
                : 'text-text-main hover:bg-surface-2'}"
            >
              <span class="material-symbols-outlined text-[22px]">apps</span>
              <span class="font-medium">All providers</span>
              {#if providerFilter === 'all'}
                <span class="material-symbols-outlined ml-auto text-[20px]">check</span>
              {/if}
            </button>
            <div class="my-1 h-px bg-border-subtle"></div>
            <div class="max-h-72 overflow-y-auto pr-1">
              {#each providerOptions as prov (prov)}
                <button
                  type="button"
                  onclick={() => selectProviderFilter(prov)}
                  class="flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-sm transition-colors {providerFilter ===
                  prov
                    ? 'bg-brand-500/10 text-brand-500'
                    : 'text-text-main hover:bg-surface-2'}"
                >
                  <img
                    src={getIconPath(prov)}
                    alt={prov}
                    class="size-6 rounded-md object-contain"
                    onerror={(e) => {
                      ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                    }}
                  />
                  <span class="font-medium">{providerLabel(prov)}</span>
                  {#if providerFilter === prov}
                    <span class="material-symbols-outlined ml-auto text-[20px]">check</span>
                  {/if}
                </button>
              {/each}
            </div>
          </div>
        {/if}
      </div>

      <!-- Account status filter -->
      <select
        bind:value={accountFilter}
        onchange={handleAccountFilterChange}
        class="h-11 sm:h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
        aria-label="Filter accounts by status"
      >
        {#each ACCOUNT_FILTER_OPTIONS as option (option.value)}
          <option value={option.value}>{option.label}</option>
        {/each}
      </select>

      <!-- Codex quota sort -->
      {#if providerFilter === 'codex'}
        <select
          bind:value={quotaSortMode}
          class="h-11 sm:h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
          aria-label="Sort Codex quotas by remaining"
        >
          {#each QUOTA_SORT_OPTIONS as option (option.value)}
            <option value={option.value}>{option.label}</option>
          {/each}
        </select>
      {/if}

      <Menu label="Quota tracker actions" triggerIcon="tune" minWidth="17rem">
        <MenuItem
          label={$emailPrivacy ? 'Show full emails' : 'Mask emails'}
          icon={$emailPrivacy ? 'visibility' : 'visibility_off'}
          onSelect={() => emailPrivacy.toggle()}
        />
        <MenuItem
          label="Expiring first"
          icon="hourglass_top"
          checkbox
          pressed={expiringFirst}
          onSelect={() => (expiringFirst = !expiringFirst)}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Disable depleted accounts"
          icon="block"
          disabled={bulkToggling}
          onSelect={handleDisableDepleted}
        />
        <MenuItem
          label="Enable accounts with quota"
          icon="check_circle"
          disabled={bulkToggling}
          onSelect={handleEnableAvailable}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Auto-refresh"
          icon="sync"
          checkbox
          pressed={autoRefresh}
          note={autoRefresh ? `${countdown}s` : ''}
          onSelect={() => (autoRefresh = !autoRefresh)}
        />
        <MenuItem
          label="Refresh all"
          icon="refresh"
          disabled={refreshingAll}
          onSelect={() => refreshAll(true)}
        />
      </Menu>
    </div>
  </div>

  <!-- Expiring-first notice -->
  {#if expiringFirst}
    <div
      class="rounded-xl border border-amber-500/20 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300"
    >
      Expiring-first currently reorders accounts inside the current page. Cross-page ordering still
      follows backend pagination.
    </div>
  {/if}

  <!-- Empty states -->
  {#if !connectionsLoading && !hasEligibleConnections}
    <div
      class="rounded-xl border border-border-subtle bg-surface p-12 text-center shadow-[var(--shadow-soft)]"
    >
      <span class="material-symbols-outlined text-[64px] text-text-muted opacity-20">
        {emptyState.icon}
      </span>
      <h3 class="mt-4 text-lg font-semibold text-text-main">{emptyState.title}</h3>
      <p class="mx-auto mt-2 max-w-md text-sm text-text-muted">{emptyState.description}</p>
    </div>
  {:else if !connectionsLoading && !hasVisibleConnections}
    <div
      class="rounded-xl border border-border-subtle bg-surface p-12 text-center shadow-[var(--shadow-soft)]"
    >
      <span class="material-symbols-outlined text-[64px] text-text-muted opacity-20">
        {emptyState.icon}
      </span>
      <h3 class="mt-4 text-lg font-semibold text-text-main">{emptyState.title}</h3>
      <p class="mx-auto mt-2 max-w-md text-sm text-text-muted">{emptyState.description}</p>
    </div>
  {:else}
    <!-- Provider groups: collapsible sections, two columns per section -->
    <div class="space-y-5">
      {#each groupedConnections as group (group.provider)}
        <section>
          <button
            type="button"
            onclick={() => toggleProviderGroup(group.provider)}
            aria-expanded={!groupCollapsed[group.provider]}
            class="mb-3 flex w-full items-center gap-2 rounded-lg px-1 py-1 text-left transition-colors hover:text-primary"
          >
            <span
              class="material-symbols-outlined text-lg text-text-muted transition-transform {groupCollapsed[
                group.provider
              ]
                ? ''
                : 'rotate-90'}"
            >
              chevron_right
            </span>
            <img src={getIconPath(group.provider)} alt="" class="h-5 w-5 rounded" />
            <span class="text-sm font-semibold text-text-main">{providerLabel(group.provider)}</span>
            <span
              class="rounded-full bg-surface-2 px-2 py-0.5 text-[11px] font-medium text-text-muted"
            >
              {group.connections.length}
            </span>
          </button>
          {#if !groupCollapsed[group.provider]}
            {#if group.provider === 'claude'}
              <div class="mb-3">
                <ClaudeCacheTtl />
              </div>
            {/if}
            <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
              {#each group.connections as conn (conn.id)}
        {@const isActive = isActiveConn(conn)}
        {@const quota = quotaData[conn.id]}
        {@const isLoading = quotaLoading[conn.id]}
        {@const error = quotaErrors[conn.id]}
        {@const rowBusy = deletingId === conn.id || togglingId === conn.id}
        {@const rawQuotas = quota?.quotas || []}
        {@const visibleQuotas = filterQuotasByVisibility(conn.provider, rawQuotas, quotaVisibility)}
        {@const hiddenQuotaRows = getHiddenQuotaRows(conn.provider, rawQuotas, quotaVisibility)}

        <div
          class="flex min-w-0 flex-col overflow-hidden rounded-[14px] border border-border-subtle bg-surface shadow-[var(--shadow-soft)] {isActive
            ? ''
            : 'opacity-60'}"
        >
          <!-- Card header -->
          <div class="border-b border-border-subtle px-3 py-2">
            <div class="flex items-center justify-between gap-2">
              <div class="flex min-w-0 items-center gap-2">
                <div
                  class="flex h-8 w-8 shrink-0 items-center justify-center overflow-hidden rounded-md"
                >
                  <img
                    src={getIconPath(conn.provider)}
                    alt={conn.provider}
                    class="size-8 object-contain"
                    onerror={(e) => {
                      ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                    }}
                  />
                </div>
                <div class="min-w-0">
                  <h3 class="truncate text-sm font-semibold text-text-main">
                    {providerLabel(conn.provider)}
                  </h3>
                  {#if getConnectionLabel(conn)}
                    <p class="truncate text-xs text-text-muted">{formatEmailLabel(getConnectionLabel(conn), $emailPrivacy)}</p>
                  {/if}
                  {#if getConnectionSecondaryLabel(conn)}
                    <p class="truncate text-[11px] text-text-muted/80">{formatEmailLabel(getConnectionSecondaryLabel(conn), $emailPrivacy)}</p>
                  {/if}
                  {#if conn.provider === 'codex' || conn.provider === 'claude' || conn.provider === 'antigravity' || conn.provider === 'agy-acp'}
                    {@const badge = planBadgeOf(conn.id)}
                    {@const tierLabel = planLabel(badge?.plan)}
                    {@const expiry = formatPlanExpiry(badge?.expiresAt)}
                    {@const tierAmbiguous = isAmbiguousPlan(quotaData[conn.id]?.raw)}
                    {#if tierLabel || expiry.absolute}
                      <p
                        data-plan-badge
                        class="mt-0.5 flex flex-wrap items-center gap-x-1.5 text-[11px] text-text-muted/80"
                      >
                        {#if tierLabel}
                          {#if tierAmbiguous}
                            <!-- A button, not a focusable span: the explanation
                                 must be reachable by keyboard and screen reader
                                 without a pointer, and the trigger says so. -->
                            <button
                              type="button"
                              class="rounded-full bg-violet-500/10 px-2 py-0.5 text-[10px] font-semibold text-violet-600 dark:text-violet-300 transition-colors hover:bg-violet-500/20 focus:outline-none focus-visible:ring-2 focus-visible:ring-brand-500/50"
                              title={ANTIGRAVITY_AMBIGUOUS_PLAN_TIP}
                              data-plan-ambiguous
                              aria-describedby="agy-plan-tip-{conn.id}"
                            >
                              {tierLabel}
                            </button>
                            <span id="agy-plan-tip-{conn.id}" role="tooltip" class="sr-only">
                              {ANTIGRAVITY_AMBIGUOUS_PLAN_TIP}
                            </span>
                          {:else}
                            <span
                              class="rounded-full bg-violet-500/10 px-2 py-0.5 text-[10px] font-semibold text-violet-600 dark:text-violet-300"
                              title="Plan tier"
                            >
                              {tierLabel}
                            </span>
                          {/if}
                        {/if}
                        {#if expiry.absolute}
                          <span title={expiry.expired ? 'This plan has ended' : 'Plan end date'}>
                            {expiry.expired ? 'Ended' : 'Renews by'} {expiry.absolute}
                            {#if expiry.relative}
                              <span class="text-text-muted/60">· in {expiry.relative}</span>
                            {/if}
                          </span>
                        {/if}
                      </p>
                    {/if}
                  {/if}
                  {#if conn.provider === 'kiro'}
                    <div class="mt-1 flex flex-wrap items-center gap-1">
                      <span class="rounded-full bg-brand-500/10 px-2 py-0.5 text-[10px] font-semibold text-brand-600 dark:text-brand-300">
                        {kiroMethodLabel(conn)}
                      </span>
                      {#if kiroRegion(conn)}
                        <span class="rounded-full bg-blue-500/10 px-2 py-0.5 text-[10px] font-semibold text-blue-600 dark:text-blue-400">
                          {kiroRegion(conn)}
                        </span>
                      {/if}
                      <span
                        class="rounded-full px-2 py-0.5 text-[10px] font-semibold {!isActive
                          ? 'bg-surface-3 text-text-muted'
                          : conn.testStatus === 'active' || conn.testStatus === 'success'
                            ? 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                            : conn.testStatus === 'error' ||
                                conn.testStatus === 'expired' ||
                                conn.testStatus === 'unavailable'
                              ? 'bg-red-500/10 text-red-600 dark:text-red-400'
                              : 'bg-surface-3 text-text-muted'}"
                      >
                        {!isActive ? 'disabled' : conn.testStatus || 'unknown'}
                      </span>
                      {#if (conn.providerSpecificData as Record<string, unknown> | undefined)?.profileArn}
                        {@const profileArn = String((conn.providerSpecificData as Record<string, unknown>).profileArn)}
                        <button
                          type="button"
                          onclick={() => copyArn(profileArn, conn.id)}
                          title={profileArn}
                          class="inline-flex max-w-full items-center gap-1 rounded-full border border-border-subtle px-2.5 py-2 sm:py-0.5 text-[10px] text-text-muted transition-colors hover:text-primary cursor-pointer"
                        >
                          <span class="material-symbols-outlined text-[12px]">
                            {copiedArnId === conn.id ? 'check' : 'content_copy'}
                          </span>
                          <code class="truncate font-mono">{profileArn}</code>
                        </button>
                      {/if}
                    </div>
                  {/if}
                </div>
              </div>

              <div class="flex shrink-0 items-center gap-2 sm:gap-1">
                {#if conn.provider === 'codex' || conn.provider === 'claude'}
                  {@const resetCreditCount = getCodexResetCreditCount(quota)}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || resetCreditConsuming}
                    onclick={() => openResetCredits(conn)}
                    aria-label="Redeem a {conn.provider === 'claude' ? 'Claude' : 'Codex'} reset credit"
                    title={resetCreditCount > 0
                      ? `Redeem a ${conn.provider === 'claude' ? 'Claude' : 'Codex'} reset credit (${resetCreditCount} available)`
                      : `Check ${conn.provider === 'claude' ? 'Claude' : 'Codex'} reset credits`}
                    class="flex h-11 sm:h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {resetCreditCount > 0 ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10' : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px]">restart_alt</span>
                    <span>{resetCreditCount}</span>
                  </button>
                {/if}

                {#if conn.provider === 'glm'}
                  {@const resetCardsObj = (quota?.raw as { resetCards?: { availableCount?: number } } | undefined)?.resetCards}
                  {@const resetCardCount = resetCardsObj?.availableCount ?? 0}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || glmResetCardConsuming}
                    onclick={() => openGlmResetCards(conn)}
                    aria-label="Redeem a GLM reset card"
                    title={resetCardCount > 0
                      ? `Redeem a GLM reset card (${resetCardCount} available)`
                      : 'Check GLM reset cards'}
                    class="flex h-11 sm:h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {resetCardCount > 0 ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10' : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px]">restart_alt</span>
                    <span>{resetCardCount}</span>
                  </button>
                {/if}

                {#if (conn.provider === 'minimax-code' || conn.provider === 'minimax-code-global') && conn.authType === 'oauth'}
                  {@const ci = minimaxCheckins[conn.id]}
                  {@const ciBusy = minimaxCheckinBusy[conn.id] === true}
                  {@const ciLabel = ci
                    ? ci.outcome === 'claimed' || ci.outcome === 'done'
                      ? `+${ci.credit}`
                      : ci.outcome
                    : 'Check in'}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || ciBusy}
                    onclick={() => checkInMiniMaxNow(conn)}
                    aria-label="MiniMax Code daily check-in"
                    title={ci
                      ? `Daily check-in: ${ci.outcome}${ci.streak ? `, streak ${ci.streak}` : ''}${ci.message ? ` — ${ci.message}` : ''}`
                      : "Claim today's MiniMax Code check-in"}
                    class="flex h-11 sm:h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {ci && (ci.outcome === 'claimed' || ci.outcome === 'done')
                      ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10'
                      : ci && ci.outcome === 'failed'
                        ? 'border-red-500/30 bg-red-500/5 text-red-600 dark:text-red-400'
                        : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px] {ciBusy ? 'animate-spin' : ''}">
                      {ciBusy ? 'progress_activity' : 'event_available'}
                    </span>
                    <span>{ciLabel}</span>
                  </button>
                {/if}

                {#if supportsAutoPing(conn)}
                  {@const autoPingProvider = conn.provider as AutoPingProvider}
                  {@const isAutoPingActive = autoPingMaps[autoPingProvider]?.[conn.id] === true}
                  {@const hasSchedule =
                    (
                      autoPingSchedules[autoPingProvider]?.[conn.id] as
                        | { enabled?: boolean }
                        | undefined
                    )?.enabled === true}
                  <button
                    type="button"
                    onclick={() => toggleAutoPing(conn.id, conn.provider, !isAutoPingActive)}
                    title={AUTO_PING_TOOLTIPS[conn.provider]}
                    aria-label="Toggle auto-ping"
                    class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg transition-colors hover:bg-surface-3 cursor-pointer {isAutoPingActive ? 'text-primary' : 'text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[18px]">bolt</span>
                  </button>
                  <button
                    type="button"
                    onclick={() => (autoPingEditing = conn)}
                    title="Auto-ping schedule"
                    aria-label="Configure auto-ping schedule"
                    class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg transition-colors hover:bg-surface-3 cursor-pointer {hasSchedule
                      ? 'text-primary'
                      : 'text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[18px]">schedule</span>
                  </button>
                {/if}

                <!-- Refresh quota -->
                <button
                  type="button"
                  onclick={() => refreshProvider(conn.id, conn.provider)}
                  disabled={isLoading || rowBusy}
                  aria-label="Refresh quota"
                  title="Refresh quota"
                  class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:opacity-50 cursor-pointer"
                >
                  <span
                    class="material-symbols-outlined text-[18px] {isLoading
                      ? 'animate-spin'
                      : ''}">refresh</span
                  >
                </button>

                <!-- Edit connection -->
                <button
                  type="button"
                  onclick={() => openEditModal(conn)}
                  disabled={rowBusy}
                  aria-label="Edit connection"
                  title="Edit connection"
                  class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-surface-3 hover:text-primary disabled:opacity-50 cursor-pointer"
                >
                  <span class="material-symbols-outlined text-[18px]">edit</span>
                </button>

                <!-- Delete connection -->
                <button
                  type="button"
                  onclick={() => handleDeleteConnection(conn.id)}
                  disabled={rowBusy}
                  aria-label="Delete connection"
                  title="Delete connection"
                  class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-red-500/10 hover:text-red-500 disabled:opacity-50 cursor-pointer"
                >
                  <span
                    class="material-symbols-outlined text-[18px] {deletingId === conn.id
                      ? 'animate-pulse'
                      : ''}">delete</span
                  >
                </button>

                <div
                  class="inline-flex items-center pl-0.5"
                  title={isActive ? 'Disable connection' : 'Enable connection'}
                >
                  <Toggle
                    size="sm"
                    checked={isActive}
                    disabled={rowBusy}
                    onChange={(nextActive) => handleToggleConnectionActive(conn.id, nextActive)}
                  />
                </div>
              </div>
            </div>
          </div>

          <!-- Card body: quota rows -->
          <div class="px-2 py-1.5">
            {#if isLoading}
              <div class="py-5 text-center text-text-muted">
                <span class="material-symbols-outlined text-[28px] animate-spin">
                  progress_activity
                </span>
              </div>
            {:else if error}
              <div class="py-5 text-center">
                <p class="text-xs text-text-muted">{error}</p>
              </div>
            {:else if quota?.message}
              <div class="py-5 text-center">
                <p class="text-xs text-text-muted">{quota.message}</p>
              </div>
            {:else}
              <QuotaTable
                quotas={visibleQuotas}
                compact
                sortMode={conn.provider === 'codex' && quotaSortMode !== 'default'
                  ? (quotaSortMode as 'remaining-asc' | 'remaining-desc')
                  : 'default'}
                showSortLabel={conn.provider === 'codex' && quotaSortMode !== 'default'}
                onHideQuota={(quotaRow) => handleHideQuota(conn.provider, quotaRow)}
              />
              {#if visibleQuotas.length === 0 && rawQuotas.length === 0}
                <div class="py-3 text-center text-xs text-text-muted">
                  Account active. No quota limits tracked.
                </div>
              {/if}
            {/if}
            {#if hiddenQuotaRows.length > 0}
              <div
                class="mt-2 flex min-w-0 items-center gap-1 border-t border-border-subtle/60 pt-2 text-[10px] text-text-muted"
              >
                <span class="material-symbols-outlined shrink-0 text-[14px]">visibility_off</span>
                <span class="shrink-0">Hidden:</span>
                <div
                  class="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto whitespace-nowrap pb-2"
                >
                  {#each hiddenQuotaRows as quotaRow (getQuotaVisibilityKey(quotaRow))}
                    <button
                      type="button"
                      onclick={() => handleShowQuota(conn.provider, quotaRow)}
                      class="shrink-0 rounded-md border border-border-subtle px-1.5 py-0.5 transition-colors hover:bg-surface-3 hover:text-text-main"
                      title="Show this quota row"
                    >
                      {quotaRow.name}
                    </button>
                  {/each}
                </div>
              </div>
            {/if}
          </div>
        </div>
              {/each}
            </div>
          {/if}
        </section>
      {/each}
    </div>

    <!-- Pagination footer -->
    <div class="rounded-xl border border-border-subtle bg-surface-2/60 px-3 py-2">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span class="text-xs text-text-muted">{connectionsPageSummary}</span>
        <div class="flex flex-wrap items-center gap-2">
          <select
            value={isCustomPageSize ? 'custom' : String(pageSize)}
            onchange={(e) => {
              const nextValue = (e.currentTarget as HTMLSelectElement).value
              if (nextValue === 'custom') return
              const nextPageSize = Number.parseInt(nextValue, 10)
              if (Number.isFinite(nextPageSize)) handlePageSizeChange(nextPageSize)
            }}
            class="h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
            aria-label="Accounts per page"
          >
            {#each ACCOUNT_PAGE_SIZE_OPTIONS as option (option)}
              <option value={String(option)}>{option} / page</option>
            {/each}
            <option value="custom">Custom</option>
          </select>
          <input
            type="number"
            min="1"
            max={String(ACCOUNT_PAGE_SIZE_MAX)}
            inputmode="numeric"
            bind:value={customPageSizeInput}
            onblur={commitCustomPageSize}
            onkeydown={handleCustomPageSizeKeydown}
            class="h-8 w-20 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
            aria-label="Custom accounts per page"
            placeholder="Custom"
          />
          <span class="text-xs text-text-muted">
            Page {pagination.page} / {pagination.totalPages}
          </span>
        </div>
        <div class="flex items-center gap-1.5">
          <button
            type="button"
            onclick={() => (page = 1)}
            disabled={pagination.page <= 1 || connectionsLoading || refreshingAll}
            class="flex h-11 sm:h-8 items-center rounded-lg border border-border-subtle px-3 text-xs text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            First Page
          </button>
          <button
            type="button"
            onclick={() => (page = Math.max(1, page - 1))}
            disabled={pagination.page <= 1 || connectionsLoading || refreshingAll}
            aria-label="Previous accounts page"
            class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg border border-border-subtle text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            <span class="material-symbols-outlined text-[16px]">chevron_left</span>
          </button>
          <button
            type="button"
            onclick={() => (page = Math.min(pagination.totalPages, page + 1))}
            disabled={pagination.page >= pagination.totalPages || connectionsLoading || refreshingAll}
            aria-label="Next accounts page"
            class="tap-target flex h-11 sm:h-8 w-8 items-center justify-center rounded-lg border border-border-subtle text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            <span class="material-symbols-outlined text-[16px]">chevron_right</span>
          </button>
          <button
            type="button"
            onclick={() => (page = pagination.totalPages)}
            disabled={pagination.page >= pagination.totalPages || connectionsLoading || refreshingAll}
            class="flex h-11 sm:h-8 items-center rounded-lg border border-border-subtle px-3 text-xs text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            Last Page
          </button>
        </div>
      </div>
    </div>
  {/if}
</div>

{#if editingConnection}
  <EditConnectionModal
    connection={editingConnection}
    onClose={() => (editingConnection = null)}
    onSave={saveEditingConnection}
    onSaveError={(message) => alert(message)}
    testLabel="Test"
  />
{/if}

{#if autoPingEditing}
  <AutoPingScheduleModal
    open
    connectionName={autoPingEditing.name ?? undefined}
    reactive={autoPingMaps[autoPingEditing.provider as AutoPingProvider]?.[autoPingEditing.id] ===
      true}
    schedule={(autoPingSchedules[autoPingEditing.provider as AutoPingProvider]?.[
      autoPingEditing.id
    ] as AutoPingSchedule | null) ?? null}
    timezone={localTimezone}
    onClose={() => (autoPingEditing = null)}
    onSave={saveAutoPingSchedule}
  />
{/if}

{#if resetCreditConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px]"
      onclick={closeResetCredits}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Redeem a {resetCreditConn?.provider === 'claude' ? 'Claude' : 'Codex'} reset credit</h2>
        <button
          type="button"
          onclick={closeResetCredits}
          disabled={resetCreditConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if resetCreditConfirming && resetCreditPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Redeem this reset credit?</p>
              <p class="mt-1 text-sm text-text-muted">{getResetCreditConfirmation(resetCreditPending)}</p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">{getResetCreditWindowTitle(resetCreditPending)}</p>
          {#if getCodexResetCreditExpiryLabel(resetCreditPending.expiresAt).relative}
            <p class="mt-0.5 text-[11px] text-text-muted">
              Expires in {getCodexResetCreditExpiryLabel(resetCreditPending.expiresAt).relative}
            </p>
          {/if}
        </div>
        {#if resetCreditError}
          <p class="mt-3 text-xs text-red-500">{resetCreditError}</p>
        {/if}
      {:else}
      <p class="text-xs text-text-muted mb-4">
        Redeeming a credit resets the {resetCreditConn?.provider === 'claude' ? 'Claude' : 'Codex'} usage window immediately instead of waiting for the
        countdown to run out.
      </p>

      {#if resetCreditLoading}
        <p class="text-sm text-text-muted py-4 text-center">Loading reset credits…</p>
      {:else if resetCreditError && resetCreditList.length === 0}
        <p class="text-sm text-red-500 py-4 text-center">{resetCreditError}</p>
      {:else if resetCreditList.length === 0 && resetCreditCount > 0}
        <p class="text-sm text-text-muted py-4 text-center">
          Credit details are currently unavailable. Refresh and try again.
        </p>
      {:else if resetCreditList.length === 0}
        <p class="text-sm text-text-muted py-4 text-center">No reset credits are available on this account.</p>
      {:else}
        <div class="space-y-2 max-h-64 overflow-y-auto">
          {#each resetCreditList as credit, index (credit.selectionToken)}
            <div
              class="flex flex-col gap-3 rounded-lg border px-3 py-2.5 sm:flex-row sm:items-center {resetCreditSelected ===
              credit.selectionToken
                ? 'border-primary/40 bg-primary/5'
                : 'border-border-subtle'}"
            >
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium text-text-main">
                  {getResetCreditWindowTitle(credit)}
                  {#if index === 0}
                    <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                  {/if}
                </span>
                {#if getCodexResetCreditExpiryLabel(credit.expiresAt).relative}
                  <span class="block text-[11px] text-text-muted">
                    Expires in {getCodexResetCreditExpiryLabel(credit.expiresAt).relative} · {getCodexResetCreditExpiryLabel(credit.expiresAt).absolute}
                  </span>
                {:else}
                  <span class="block text-[11px] text-text-muted">No expiry date</span>
                {/if}
                {#if credit.description}
                  <span class="block text-[11px] text-text-subtle mt-0.5">{credit.description}</span>
                {/if}
              </span>
              <button
                type="button"
                onclick={() => requestResetCredit(credit)}
                disabled={resetCreditConsuming}
                class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
              >
                Redeem
              </button>
            </div>
          {/each}
        </div>

        {#if resetCreditError}
          <p class="mt-3 text-xs text-red-500">{resetCreditError}</p>
        {/if}
      {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if resetCreditConfirming && resetCreditPending}
          <button
            type="button"
            onclick={backToResetCreditList}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmResetCredit}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {resetCreditConsuming ? 'Redeeming…' : 'Redeem credit'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeResetCredits}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}

{#if glmResetCardConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px]"
      onclick={closeGlmResetCards}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Redeem a GLM reset card</h2>
        <button
          type="button"
          onclick={closeGlmResetCards}
          disabled={glmResetCardConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if glmResetCardConfirming && glmResetCardPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Redeem this reset card?</p>
              <p class="mt-1 text-sm text-text-muted">
                This will immediately reset your GLM quota window. The card will be consumed permanently.
              </p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">
            {glmResetCardPending.type === 'FIVE_HOUR' ? '5-Hour Reset' : 'Weekly Reset'}
          </p>
          <p class="mt-0.5 text-[11px] text-text-muted">
            Expires {new Date(glmResetCardPending.expiresAt).toLocaleString()}
          </p>
        </div>
        {#if glmResetCardError}
          <p class="mt-3 text-xs text-red-500">{glmResetCardError}</p>
        {/if}
      {:else}
      <p class="text-xs text-text-muted mb-4">
        Redeeming a card resets the GLM usage window immediately instead of waiting for the
        countdown to run out. FIVE_HOUR cards reset the 5-hour window; WEEK cards reset the weekly quota.
      </p>

      {#if glmResetCardLoading}
        <p class="text-sm text-text-muted py-4 text-center">Loading reset cards…</p>
      {:else if glmResetCardError && glmResetCardList.length === 0}
        <p class="text-sm text-red-500 py-4 text-center">{glmResetCardError}</p>
      {:else if glmResetCardList.length === 0 && glmResetCardCount > 0}
        <p class="text-sm text-text-muted py-4 text-center">
          Card details are currently unavailable. Refresh and try again.
        </p>
      {:else if glmResetCardList.length === 0}
        <p class="text-sm text-text-muted py-4 text-center">No reset cards are available on this account.</p>
      {:else}
        <div class="space-y-2 max-h-64 overflow-y-auto">
          {#each glmResetCardList as credit, index (credit.recordId)}
            <div
              class="flex flex-col gap-3 rounded-lg border px-3 py-2.5 sm:flex-row sm:items-center {glmResetCardSelected ===
              credit.recordId
                ? 'border-primary/40 bg-primary/5'
                : 'border-border-subtle'}"
            >
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium text-text-main">
                  {credit.type === 'FIVE_HOUR' ? '5-Hour Reset' : 'Weekly Reset'}
                  {#if index === 0}
                    <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                  {/if}
                </span>
                <span class="block text-[11px] text-text-muted">
                  Expires {new Date(credit.expiresAt).toLocaleString()}
                </span>
              </span>
              <button
                type="button"
                onclick={() => requestGlmResetCard(credit)}
                disabled={glmResetCardConsuming}
                class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
              >
                Redeem
              </button>
            </div>
          {/each}
        </div>

        {#if glmResetCardError}
          <p class="mt-3 text-xs text-red-500">{glmResetCardError}</p>
        {/if}
      {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if glmResetCardConfirming && glmResetCardPending}
          <button
            type="button"
            onclick={backToGlmResetCardList}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmGlmResetCard}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {glmResetCardConsuming ? 'Redeeming…' : 'Redeem card'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeGlmResetCards}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}
