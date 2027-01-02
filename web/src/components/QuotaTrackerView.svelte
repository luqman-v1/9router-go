<script lang="ts">
  // Port of Next.js ProviderLimits page logic for the Go dashboard quota page.
  // Matches upstream behavior: paginated provider fetch, per-connection quota
  // fetch + localStorage cache, auto-refresh w/ countdown + page visibility,
  // Claude throttling, provider/account filters, codex sort, expiring-first,
  // bulk turn off empty / on available, quota hide/show via settings,
  // and per-connection refresh/toggle/delete actions.
  import { onMount, untrack } from 'svelte'
  import ClaudeCacheTtl from './quota/ClaudeCacheTtl.svelte'
  import {
    api,
    type AutoClawCheckinResult,
    type ConnectionUsageResponse,
    type MiniMaxCheckinResult,
    type ProviderConnection,
  } from '../api/client'
  import { formatPlanExpiry, getPlanBadge, planLabel } from '../lib/planBadge'
  import { PROVIDER_CATALOG } from '../lib/providers'
  import { copyToClipboard } from '../lib/clipboard'
  import { emailPrivacy, formatEmailLabel } from '../lib/privacy'
  import { moveBeforeInList, moveInList } from '../lib/orderList'
  import Toggle from '../lib/ui/Toggle.svelte'
  import { getIconPath } from './connections/types'
  import EditConnectionModal, { type ConnectionUpdate } from './connections/EditConnectionModal.svelte'
  import QuotaTable from './quota/QuotaTable.svelte'
  import QuotaTrackerControls from './quota/QuotaTrackerControls.svelte'
  import AutoClawCreditsCard from './analytics/AutoClawCreditsCard.svelte'
  import AutoPingScheduleModal, {
    type AutoPingSaveResult,
    type AutoPingSchedule,
  } from './quota/AutoPingScheduleModal.svelte'
  import QuotaResetModals from './QuotaResetModals.svelte'
  import {
    ACCOUNT_PAGE_SIZE_MAX,
    ACCOUNT_PAGE_SIZE_OPTIONS,
    isConnectionEligibleForBulkEnable,
    ANTIGRAVITY_AMBIGUOUS_PLAN_TIP,
    AUTO_REFRESH_STORAGE_KEY,
    CLAUDE_REFRESH_INTERVAL_MS,
    DEPLETED_QUOTA_THRESHOLD,
    PROVIDER_ORDER_STORAGE_KEY,
    REFRESH_INTERVAL_MS,
    buildLoadingState,
    calculatePercentage,
    filterQuotaStateByConnections,
    filterQuotasByVisibility,
    getCodexResetCreditCount,
    getConnectionsEmptyMessage,
    getConnectionsPaginationSummary,
    getConnectionLabel,
    getConnectionSecondaryLabel,
    getHiddenQuotaRows,
    groupConnectionsByProvider,
    orderProviderGroups,
    getProviderOptions,
    getQuotaCache,
    getQuotaVisibilityKey,
    getSafePagination,
    getSafeTotals,
    isAmbiguousPlan,
    kiroMethodLabel,
    kiroRegion,
    parseQuotaData,
    setQuotaCache,
    shouldResetPage,
    sortVisibleConnections,
    supportsAutoPing,
    type Pagination,
    type QuotaEntry,
    type QuotaVisibility,
    type Totals,
  } from './quota/types'
  import {
    QUOTA_FETCH_CONCURRENCY,
    runQuotaFetchCycle,
    type QuotaFetchTarget,
  } from './quota/fetch'
  import {
    describeOffQuota,
    getOfflineQuotaView,
    isQuotaReadAllowed,
  } from './quota/connections'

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
    model?: string
  }

  interface Props {
    connections?: ProviderConnection[]
  }

  let { connections: initialConns = [] }: Props = $props()

  // ─── State ─────────────────────────────────────────────────────────────────
  let connections = $state<ProviderConnection[]>([])
  let quotaData = $state<Record<string, QuotaEntry>>({})
  let quotaCache = $state<Record<string, QuotaEntry>>({})
  function readQuotaCache(): Record<string, QuotaEntry> {
    try {
      return getQuotaCache()
    } catch {
      return {}
    }
  }
  let quotaLoading = $state<Record<string, boolean>>({})
  let quotaErrors = $state<Record<string, string>>({})
  // MiniMax Code daily check-in: last outcome per account + per-row busy flag.
  let minimaxCheckins = $state<Record<string, MiniMaxCheckinResult>>({})
  let minimaxCheckinBusy = $state<Record<string, boolean>>({})
  // AutoClaw daily sign-in: last manually-claimed outcome per account + busy flag.
  // Reactive, but written ONLY by the operator's own click below — never by a
  // mount-time load. The mount load's extra request disturbed the quota fetch
  // cycle and detached every card button (autoPingSchedule failed 5/5 with
  // it, passed 5/5 without); a click happens after the cycle settles, so
  // updating the label then is safe.
  let autoclawCheckins = $state<Record<string, AutoClawCheckinResult>>({})
  let autoclawCheckinBusy = $state<Record<string, boolean>>({})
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

  let accountFilter = $state('all')
  let quotaSortMode = $state('default')
  let expiringFirst = $state(false)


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
  // Provider section order, kept per-browser: which provider the operator cares
  // about first is a reading preference for this screen, not a gateway policy.
  // Unknown ids are ignored at render time and new providers append, so a stale
  // list degrades instead of hiding a section.
  let providerOrder = $state<string[]>(readProviderOrder())
  let dragProvider = $state<string | null>(null)
  let dragTargetProvider = $state<{ id: string; before: boolean } | null>(null)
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
  let autoPingModels = $state<Record<AutoPingProvider, string>>({
    claude: '',
    codex: '',
    'commandcode-goat': '',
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
  let mounted = $state(false)

  // ─── Helpers ───────────────────────────────────────────────────────────────

  // One controller covers both the connection list and its quota requests.
  let quotaCycleController: AbortController | null = null

  async function fetchQuotasFor(
    targets: QuotaFetchTarget[],
    visible: ProviderConnection[],
    force: boolean,
    signal: AbortSignal,
  ): Promise<void> {
    const targetsToFetch = targets.filter((t) => isQuotaReadAllowed(t))
    quotaErrors = filterQuotaStateByConnections(quotaErrors, visible)
    quotaData = filterQuotaStateByConnections(quotaData, visible)
    quotaLoading = buildLoadingState(targetsToFetch)

    await runQuotaFetchCycle<ConnectionUsageResponse>({
      targets: targetsToFetch,
      signal,
      concurrency: QUOTA_FETCH_CONCURRENCY,
      force,
      fetch: (target, isForced) =>
        api.getConnectionUsage(target.id, isForced, signal),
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
        quotaCache = readQuotaCache()
      },
      onError: (target, error) => {
        quotaLoading = { ...quotaLoading, [target.id]: false }
        const message = error instanceof Error ? error.message : String(error)
        // 404-style: the connection was deleted underneath the page, which is
        // not a failure worth showing on a row that is about to disappear.
        if (message.toLowerCase().includes('not found')) return
        // A turned-off connection is refused by the backend (PR #2538); that
        // is operator state, not a quota failure. Keep the retained reading.
        if (/turned off/i.test(message)) return
        quotaErrors = { ...quotaErrors, [target.id]: message || 'Failed to fetch quota' }
      },
    })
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


  // planBadgeOf reads the plan block off one connection's usage response. The
  // tier and, where the provider reports one, its end date are not quota
  // windows, so they are drawn as a badge in the card header rather than as a
  // row in the table. Only Codex carries an expiry: Anthropic's OAuth profile
  // reports the seat and never when it lapses.
  function planBadgeOf(connectionId: string) {
    return getPlanBadge(quotaData[connectionId]?.raw)
  }

  let resetRequest = $state<{ kind: 'codex' | 'glm' | 'zcode'; conn: ProviderConnection | null; n: number }>({
    kind: 'codex',
    conn: null,
    n: 0,
  })

  let resetCreditConsuming = $state(false)
  let glmResetCardConsuming = $state(false)
  let zcodeClaimConsuming = $state(false)

  function openResetCredits(conn: ProviderConnection) {
    resetRequest = { kind: 'codex', conn, n: resetRequest.n + 1 }
  }

  function openGlmResetCards(conn: ProviderConnection) {
    resetRequest = { kind: 'glm', conn, n: resetRequest.n + 1 }
  }

  function openZcodeClaims(conn: ProviderConnection) {
    resetRequest = { kind: 'zcode', conn, n: resetRequest.n + 1 }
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
    const nextModel = result.model?.trim() ?? ''
    if (nextModel !== (autoPingModels[provider] ?? '')) {
      autoPingModels = { ...autoPingModels, [provider]: nextModel }
    }

    autoPingMaps = { ...autoPingMaps, [provider]: nextConnections }
    autoPingSchedules = { ...autoPingSchedules, [provider]: nextSchedules }

    try {
      await api.updateSettings({
        [key]: {
          connections: nextConnections,
          schedules: nextSchedules,
          model: nextModel,
        },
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
    await loadQuotaPage()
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
  // ─── Data loading ──────────────────────────────────────────────────────────
  async function fetchConnections(targetPage: number, signal: AbortSignal): Promise<ProviderConnection[]> {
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
      const data = await api.getProvidersClientPage(params.toString(), signal)
      if (signal.aborted) return []
      const connectionList = data.connections || []
      connections = connectionList
      providerOptions = getProviderOptions(data.providerOptions)
      pagination = getSafePagination(data.pagination, pageSize)
      totals = getSafeTotals(data.totals, connectionList.length, pagination.total)
      page = data.pagination?.page || targetPage
      return connectionList
    } catch (error) {
      if (signal.aborted) return []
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
    const target = { id: connectionId, provider }
    const conn = connections.find((c) => c.id === connectionId)
    if (!conn || !isQuotaReadAllowed(conn)) {
      quotaLoading = { ...quotaLoading, [connectionId]: false }
      return
    }
    quotaLoading = { ...quotaLoading, [connectionId]: true }
    quotaErrors = { ...quotaErrors, [connectionId]: '' }
    const controller = new AbortController()

    await runQuotaFetchCycle<ConnectionUsageResponse>({
      targets: [target],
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
        quotaCache = readQuotaCache()
      },
      onError: (target, error) => {
        quotaLoading = { ...quotaLoading, [target.id]: false }
        const message = error instanceof Error ? error.message : String(error)
        if (message.toLowerCase().includes('not found')) return
        if (/turned off/i.test(message)) return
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

  // AutoClaw daily sign-in claim. Manual by design (see the endpoints
  // comment): the operator claims one account with one click — no
  // background polling reaches the vendor, and no mount-time ledger read
  // either (it disturbed the quota cycle; see the state comment above).
  async function checkInAutoClawNow(conn: ProviderConnection): Promise<void> {
    if (autoclawCheckinBusy[conn.id]) return
    autoclawCheckinBusy = { ...autoclawCheckinBusy, [conn.id]: true }
    try {
      const result = await api.autoClawCheckinNow(conn.id)
      autoclawCheckins = { ...autoclawCheckins, [conn.id]: result }
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      autoclawCheckins = {
        ...autoclawCheckins,
        [conn.id]: {
          outcome: 'failed',
          credit: 0,
          message,
          provider: conn.provider,
          account: conn.name || conn.email || conn.id,
          accountId: conn.id,
          checkedAt: new Date().toISOString(),
        },
      }
    } finally {
      autoclawCheckinBusy = { ...autoclawCheckinBusy, [conn.id]: false }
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

  async function loadQuotaPage(
    force = false,
    shouldFetch?: (conn: ProviderConnection) => boolean,
  ): Promise<void> {
    quotaCycleController?.abort()
    const controller = new AbortController()
    quotaCycleController = controller
    const { signal } = controller

    try {
      const visible = await fetchConnections(page, signal)
      if (signal.aborted) return
      connectionsLoading = false
      const targets = shouldFetch ? visible.filter(shouldFetch) : visible
      await fetchQuotasFor(targets, visible, force, signal)
    } catch (error) {
      console.error('Error loading quota page:', error)
    } finally {
      if (quotaCycleController === controller) {
        quotaCycleController = null
        refreshingAll = false
      }
    }
  }

  async function refreshAll(force = false): Promise<void> {
    if (refreshingAll || (!force && quotaCycleController)) return
    refreshingAll = true
    countdown = REFRESH_INTERVAL_MS / 1000

    // Throttle Claude: poll its quota every Nth auto-tick (manual force bypasses)
    const tick = ++tickCount
    const claudeEvery = Math.round(CLAUDE_REFRESH_INTERVAL_MS / REFRESH_INTERVAL_MS)
    await loadQuotaPage(force, (conn) =>
      force || conn.provider !== 'claude' || tick % claudeEvery === 0,
    )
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
      await loadQuotaPage()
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
      // A toggle changes what the row's quota means: a newly enabled account
      // has no reading yet, and a disabled one stops spending. Refetch this
      // row now instead of leaving it empty or stale until auto-refresh
      // (9router-pro v0.5.109-pro.16).
      // Turned-off connections keep their last cached reading; nothing to
      // fetch. Turning back on: refetch immediately (force).
      if (nextActive) await fetchQuota(id, connections.find((c) => c.id === id)?.provider || '', { force: true })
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
      // Refetch only connections that are active after the toggle; off rows
      // keep their retained reading and are never read while disabled.
      const activeIds = targetIds.filter(
        (id) => connections.find((c) => c.id === id)?.isActive === 1,
      )
      await Promise.all(
        activeIds.map((id) =>
          fetchQuota(id, connections.find((c) => c.id === id)?.provider || '', { force: true }),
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
      .filter((c) => !isActiveConn(c) && isConnectionEligibleForBulkEnable(c, quotaData))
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
  let groupedConnections = $derived(
    orderProviderGroups(groupConnectionsByProvider(sortedConnections), providerOrder),
  )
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

  // ─── Provider section order ────────────────────────────────────────────────
  function readProviderOrder(): string[] {
    try {
      const raw = window.localStorage.getItem(PROVIDER_ORDER_STORAGE_KEY)
      const parsed: unknown = raw ? JSON.parse(raw) : null
      if (!Array.isArray(parsed)) return []
      return parsed.filter((id): id is string => typeof id === 'string')
    } catch {
      // A corrupt entry must not break the page: no saved order reads the same
      // as a never-arranged one.
      return []
    }
  }
  function saveProviderOrder(next: string[]): void {
    providerOrder = next
    try {
      window.localStorage.setItem(PROVIDER_ORDER_STORAGE_KEY, JSON.stringify(next))
    } catch {
      // Private mode or a full quota: the sections still reorder for this visit.
    }
  }
  // The rendered list is the arrangement's source of truth: it already carries
  // every provider on screen in the operator's saved order, so a move is one
  // step over the list they can see and the result is saved whole.
  function currentProviderList(): string[] {
    return groupedConnections.map((group) => group.provider)
  }
  function moveProvider(provider: string, delta: -1 | 1): void {
    const list = currentProviderList()
    if (list.indexOf(provider) < 0) return
    saveProviderOrder(moveInList(list, provider, delta))
  }
  function startProviderDrag(event: DragEvent, provider: string): void {
    dragProvider = provider
    dragTargetProvider = null
    if (event.dataTransfer) {
      event.dataTransfer.effectAllowed = 'move'
      event.dataTransfer.setData('text/plain', provider)
    }
  }
  // Which half of the header the pointer is over decides whether the section
  // lands above or below it, which is the only drop feedback the list needs.
  function trackProviderDrop(event: DragEvent, provider: string): void {
    if (!dragProvider || dragProvider === provider) return
    event.preventDefault()
    if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
    const rect = (event.currentTarget as HTMLElement).getBoundingClientRect()
    dragTargetProvider = { id: provider, before: event.clientY < rect.top + rect.height / 2 }
  }
  function leaveProviderDrop(event: DragEvent, provider: string): void {
    const row = event.currentTarget as HTMLElement
    if (dragTargetProvider?.id === provider && !row.contains(event.relatedTarget as Node | null)) {
      dragTargetProvider = null
    }
  }
  function dropOnProvider(event: DragEvent, provider: string): void {
    if (!dragProvider) return
    event.preventDefault()
    const before = dragTargetProvider?.id === provider ? dragTargetProvider.before : true
    saveProviderOrder(moveBeforeInList(currentProviderList(), dragProvider, provider, before))
    endProviderDrag()
  }
  function endProviderDrag(): void {
    dragProvider = null
    dragTargetProvider = null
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

  // Like upstream, load quotas for the visible accounts on mount and whenever
  // pagination or filters change.
  $effect(() => {
    if (!mounted) return
    void page
    void pageSize
    void accountFilter
    void providerFilter
    untrack(() => {
      void loadQuotaPage()
    })
  })

  // A filter is not navigation, so the URL is rewritten rather than pushed:
  // the back button must not walk through every provider the operator clicked
  // through. 'all' removes the parameter instead of pinning it.
  $effect(() => {
    void providerFilter
    if (!mounted) return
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
    if (!mounted || providerFilter === 'all') return
    if (providerOptions.length === 0) return
    if (providerOptions.includes(providerFilter)) return
    providerFilter = 'all'
  })

  // Hydrate quota cache so turned-off cards show the last known reading
  // instead of a stale empty state until the next fetch rewrites localStorage.
  quotaCache = readQuotaCache()

  onMount(() => {
    // Seed from props to avoid a flash of empty state
    if (initialConns.length > 0 && connections.length === 0) {
      connections = initialConns
    }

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
        autoPingModels = {
          claude: claudeConfig?.model || '',
          codex: codexConfig?.model || '',
          'commandcode-goat': commandCodeConfig?.model || '',
        }
      })
      .catch(() => {})

    mounted = true
    void loadMiniMaxCheckins()
    // No AutoClaw ledger load here: the extra request on mount disturbed the
    // quota fetch cycle enough to detach every card button (autoPingSchedule
    // failed 5/5 with it, 5/5 without). The Claim label starts idle and is
    // filled by the operator's own click result.

    // Pause auto-refresh when tab hidden (Page Visibility API)
    function handleVisibilityChange(): void {
      if (document.hidden) {
        stopTimers()
      } else if (autoRefresh && hasHydratedAutoRefresh) {
        startTimers()
      }
    }
    document.addEventListener('visibilitychange', handleVisibilityChange)


    return () => {
      quotaCycleController?.abort()
      stopTimers()
      document.removeEventListener('visibilitychange', handleVisibilityChange)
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
  }
</script>

<div class="space-y-6">
  <QuotaTrackerControls
    bind:providerFilter
    bind:accountFilter
    bind:quotaSortMode
    bind:expiringFirst
    bind:autoRefresh
    {providerOptions}
    {selectedProviderLabel}
    {countdown}
    {refreshingAll}
    {bulkToggling}
    {providerLabel}
    onProviderFilterChange={selectProviderFilter}
    onAccountFilterChange={handleAccountFilterChange}
    onDisableDepleted={handleDisableDepleted}
    onEnableAvailable={handleEnableAvailable}
    onRefreshAll={() => refreshAll(true)}
  />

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
      {#each groupedConnections as group, groupIndex (group.provider)}
        <section>
          <!-- The section header is both the collapse toggle and the drag target:
               the handle on the left starts a drag, the rest of the row toggles.
               A drop lands the dragged section above or below this one. -->
          <div
            class="group/header relative mb-3 flex items-center gap-1 rounded-lg px-1 py-1 {dragProvider ===
            group.provider
              ? 'opacity-40'
              : ''}"
            data-provider={group.provider}
            ondragover={(event) => trackProviderDrop(event, group.provider)}
            ondragleave={(event) => leaveProviderDrop(event, group.provider)}
            ondrop={(event) => dropOnProvider(event, group.provider)}
          >
            {#if dragTargetProvider?.id === group.provider && dragProvider !== group.provider}
              <div
                class="pointer-events-none absolute inset-x-0 h-0.5 bg-primary {dragTargetProvider?.before
                  ? 'top-0'
                  : 'bottom-0'}"
              ></div>
            {/if}
            <span
              class="material-symbols-outlined cursor-grab text-[15px] text-text-subtle active:cursor-grabbing"
              title="Drag to reorder"
              aria-hidden="true"
              draggable="true"
              ondragstart={(event) => startProviderDrag(event, group.provider)}
              ondragend={endProviderDrag}>drag_indicator</span
            >
            <button
              type="button"
              onclick={() => toggleProviderGroup(group.provider)}
              aria-expanded={!groupCollapsed[group.provider]}
              class="flex min-w-0 flex-1 items-center gap-2 rounded-lg py-0.5 text-left transition-colors hover:text-primary"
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
              <span class="truncate text-sm font-semibold text-text-main"
                >{providerLabel(group.provider)}</span
              >
              <span
                class="rounded-full bg-surface-2 px-2 py-0.5 text-[11px] font-medium text-text-muted"
              >
                {group.connections.length}
              </span>
            </button>
            <!-- Arrow buttons are the keyboard path: a drag is mouse-only. -->
            <div
              class="flex items-center gap-0.5 opacity-0 transition-opacity group-hover/header:opacity-100 focus-within:opacity-100"
            >
              <button
                type="button"
                title="Move {providerLabel(group.provider)} up"
                aria-label="Move {providerLabel(group.provider)} up"
                disabled={groupIndex === 0}
                onclick={() => moveProvider(group.provider, -1)}
                class="rounded p-0.5 text-text-subtle transition-colors hover:text-primary disabled:cursor-default disabled:opacity-30 disabled:hover:text-text-subtle"
              >
                <span class="material-symbols-outlined text-[16px]">arrow_upward</span>
              </button>
              <button
                type="button"
                title="Move {providerLabel(group.provider)} down"
                aria-label="Move {providerLabel(group.provider)} down"
                disabled={groupIndex === groupedConnections.length - 1}
                onclick={() => moveProvider(group.provider, 1)}
                class="rounded p-0.5 text-text-subtle transition-colors hover:text-primary disabled:cursor-default disabled:opacity-30 disabled:hover:text-text-subtle"
              >
                <span class="material-symbols-outlined text-[16px]">arrow_downward</span>
              </button>
            </div>
          </div>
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
        {@const offlineQuota = !isActive ? getOfflineQuotaView(conn, quotaCache, Date.now()) : null}
        {@const offDescription = offlineQuota ? describeOffQuota(offlineQuota, Date.now()) : null}
        {@const cachedRawQuotas = offlineQuota?.quotaEntry?.quotas || []}
        {@const cachedVisibleQuotas = filterQuotasByVisibility(conn.provider, cachedRawQuotas, quotaVisibility)}
        {@const cachedHiddenQuotaRows = getHiddenQuotaRows(conn.provider, cachedRawQuotas, quotaVisibility)}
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

                {#if conn.provider === 'zcode'}
                  {@const claimableObj = (quota?.raw as { claimable?: { planId: string; name: string }[] } | undefined)?.claimable}
                  {@const claimableCount = claimableObj?.length ?? 0}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || zcodeClaimConsuming}
                    onclick={() => openZcodeClaims(conn)}
                    aria-label="Claim a ZCode plan"
                    title={claimableCount > 0
                      ? `Claim a ZCode plan (${claimableCount} available)`
                      : 'Check claimable ZCode plans'}
                    class="flex h-11 sm:h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {claimableCount > 0 ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10' : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px]">redeem</span>
                    <span>{claimableCount}</span>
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

                {#if conn.provider === 'autoclaw' && conn.authType === 'oauth'}
                  {@const aci = autoclawCheckins[conn.id]}
                  {@const aciBusy = autoclawCheckinBusy[conn.id] === true}
                  {@const aciLabel = aci
                    ? aci.outcome === 'claimed' || aci.outcome === 'done'
                      ? `+${aci.credit}`
                      : aci.outcome
                    : 'Claim'}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || aciBusy}
                    onclick={() => checkInAutoClawNow(conn)}
                    aria-label="AutoClaw daily sign-in claim"
                    title={aci
                      ? `Daily sign-in: ${aci.outcome}${aci.message ? ` — ${aci.message}` : ''}`
                      : "Claim today's AutoClaw sign-in credits"}
                    class="flex h-11 sm:h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {aci && (aci.outcome === 'claimed' || aci.outcome === 'done')
                      ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10'
                      : aci && aci.outcome === 'failed'
                        ? 'border-red-500/30 bg-red-500/5 text-red-600 dark:text-red-400'
                        : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px] {aciBusy ? 'animate-spin' : ''}">
                      {aciBusy ? 'progress_activity' : 'event_available'}
                    </span>
                    <span>{aciLabel}</span>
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
            {#if !isActive && offlineQuota && offDescription}
              <div class="flex items-center gap-2 mb-1">
                <span class="material-symbols-outlined shrink-0 text-[14px] text-text-muted/60">pause</span>
                <span class="text-xs font-medium text-text-muted">{offDescription.status}</span>
              </div>
              <p class="text-[10px] text-text-muted/70 leading-tight">{offDescription.detail}</p>
              {#if offlineQuota.quotaEntry}
                <QuotaTable
                  quotas={cachedVisibleQuotas}
                  compact
                  sortMode={conn.provider === 'codex' && quotaSortMode !== 'default'
                    ? (quotaSortMode as 'remaining-asc' | 'remaining-desc')
                    : 'default'}
                  showSortLabel={conn.provider === 'codex' && quotaSortMode !== 'default'}
                  onHideQuota={(quotaRow) => handleHideQuota(conn.provider, quotaRow)}
                />
                {#if offDescription.staleReset}
                  <p class="text-[10px] text-text-warning/80 leading-tight mt-1">This reading is stale — the account is turned off, so it can't be refreshed until turned back on.</p>
                {/if}
              {/if}
            {:else}
              {#if isLoading}
                <div class="py-5 text-center text-text-muted">
                  <span class="material-symbols-outlined text-[28px] animate-spin">progress_activity</span>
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
            {/if}
            {#if (offlineQuota?.quotaEntry ? cachedHiddenQuotaRows : hiddenQuotaRows).length > 0}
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
  <!-- AutoClaw credits: the desktop agent's Zai account points, from the local
       snapshot. Renders nothing when the snapshot is absent, so a host without
       AutoClaw never sees a broken panel. -->
  <AutoClawCreditsCard />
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
    model={autoPingModels[autoPingEditing.provider as AutoPingProvider] || ''}
    timezone={localTimezone}
    onClose={() => (autoPingEditing = null)}
    onSave={saveAutoPingSchedule}
  />
{/if}

<QuotaResetModals
  request={resetRequest}
  onQuotaRefresh={refreshProvider}
  bind:resetCreditConsuming
  bind:glmResetCardConsuming
  bind:zcodeClaimConsuming
/>
