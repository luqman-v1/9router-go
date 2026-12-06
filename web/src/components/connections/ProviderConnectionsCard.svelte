<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import {
    api,
    normalizeLastError,
    type ConnectionUsageResponse,
    type FreebuffSessionStatusResponse,
    type ProviderConnection,
    type ProxyPool,
    type Settings,
  } from '../../api/client'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import Menu from '../../lib/ui/Menu.svelte'
  import MenuItem from '../../lib/ui/MenuItem.svelte'
  import { isConnectionError } from './types'
  import { isBannedConnection, appealUrl } from '../../lib/ban'
  import { planLabel } from '../../lib/planBadge'
  import { proxyBadgeInfo } from './proxyBadge'
  import {
    badgeFor,
    canProbeRow,
    probeOutcomeFrom,
    probeOutcomeFromError,
    testingStatus,
    type ProbeStatus
  } from './connectionProbe'
  import EditConnectionModal, { type ConnectionUpdate } from './EditConnectionModal.svelte'

  interface Props {
    providerId: string
    providerConnections: ProviderConnection[]
    proxyPools: ProxyPool[]
    activeProxyPools: ProxyPool[]
    settings: Settings | null
    isOAuth: boolean
    isCompatibleNode: boolean
    isLeaseProvider: boolean
    hasDualAuthModes: boolean
    oauthButtonLabel: string
    apiKeyButtonLabel: string
    isFreebuff: boolean
    isAuthorizingFreebuff: boolean
    freebuffSessions: Record<string, FreebuffSessionStatusResponse>
    onRefresh: () => void
    onAddOAuth: () => void
    onAddKey: () => void
    onFreebuffAuthorize: () => void
    onCustomHeaders: () => void
    onExportKeys: () => void
    onShare: () => void
    onSelectFreebuffAccount: (connId: string) => void
    onStrategiesChange: (strategies: Settings['providerStrategies']) => void
  }

  let {
    providerId,
    providerConnections,
    proxyPools,
    activeProxyPools,
    settings,
    isOAuth,
    isCompatibleNode,
    isLeaseProvider,
    hasDualAuthModes,
    oauthButtonLabel,
    apiKeyButtonLabel,
    isFreebuff,
    isAuthorizingFreebuff,
    freebuffSessions,
    onRefresh,
    onAddOAuth,
    onAddKey,
    onFreebuffAuthorize,
    onCustomHeaders,
    onExportKeys,
    onShare,
    onSelectFreebuffAccount,
    onStrategiesChange,
  }: Props = $props()

  let isDeepSeekWeb = $derived(providerId === 'deepseek-web')

  let renewingConnId = $state<string | null>(null)
  let isLeaseConnecting = $state(false)
  let leaseError = $state('')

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

  // Quota & Cooldown tracking state
  let connectionQuotas = $state<Record<string, ConnectionUsageResponse>>({})
  let currentTime = $state(Date.now())

  let isRoundRobin = $state(false)
  let stickyLimit = $state('1')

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

  function openAppeal(url: string) {
    window.open(url, '_blank', 'noopener,noreferrer')
  }


  onMount(() => {
    const timer = setInterval(() => {
      currentTime = Date.now()
    }, 1000)
    return () => clearInterval(timer)
  })

  // Quotas belong to the connection list, so the card reads them when the list
  // changes instead of making the page load carry them.
  $effect(() => {
    const conns = providerConnections
    untrack(() => {
      const live = new Set(conns.map((c) => c.id))
      for (const id of Object.keys(connectionQuotas)) {
        if (!live.has(id)) delete connectionQuotas[id]
      }
      for (const c of conns) {
        api.getConnectionUsage(c.id).then((usage) => {
          if (usage && !usage.error) {
            connectionQuotas[c.id] = usage
          }
        }).catch(() => {})
      }
    })
  })

  // Round-robin is a provider setting: mirror it when the settings object
  // arrives, then save through the parent so its copy stays current.
  $effect(() => {
    const strategy = settings?.providerStrategies?.[providerId]
    isRoundRobin = strategy?.fallbackStrategy === 'round-robin'
    stickyLimit = String(strategy?.stickyRoundRobinLimit ?? 1)
  })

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
      onStrategiesChange(updated)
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
</script>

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
            onclick={onCustomHeaders}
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
            onclick={onFreebuffAuthorize}
            disabled={isAuthorizingFreebuff}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">vpn_key</span>
            {isAuthorizingFreebuff ? 'Polling Authorization...' : 'Authorize Freebuff CLI'}
          </button>
        {:else if providerId === 'antigravity' || providerId === 'agy-acp'}
          <button
            type="button"
            onclick={onAddOAuth}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">login</span>
            Connect Google Account
          </button>
        {:else if providerId === 'kiro'}
          <button
            type="button"
            onclick={onAddOAuth}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">login</span>
            Connect Kiro
          </button>
        {:else if hasDualAuthModes}
          <button
            type="button"
            onclick={onAddOAuth}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">lock</span>
            {oauthButtonLabel}
          </button>
          <button
            type="button"
            onclick={onAddKey}
            class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-8 px-4 text-xs rounded-[8px]"
          >
            <span class="material-symbols-outlined text-[18px]">key</span>
            {apiKeyButtonLabel}
          </button>
        {:else}
          <button
            type="button"
            onclick={onAddOAuth}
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
                          onSelect={() => onSelectFreebuffAccount(conn.id)}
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
          onclick={onFreebuffAuthorize}
          disabled={isAuthorizingFreebuff}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">vpn_key</span>
          {isAuthorizingFreebuff ? 'Polling Authorization...' : 'Authorize Freebuff CLI'}
        </button>
      {:else if providerId === 'kiro'}
        <button
          type="button"
          onclick={onAddOAuth}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">login</span>
          Connect Kiro
        </button>
      {:else if isLeaseProvider}
        <button
          type="button"
          onclick={onAddOAuth}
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
          onclick={onAddOAuth}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">lock</span>
          {oauthButtonLabel}
        </button>
        <button
          type="button"
          onclick={onAddKey}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">key</span>
          {apiKeyButtonLabel}
        </button>
      {:else}
        <button
          type="button"
          onclick={onAddOAuth}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">add</span>
          Add
        </button>
      {/if}
      {#if providerConnections.length > 0}
        <button
          type="button"
          onclick={onExportKeys}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">download</span>
          Export Keys
        </button>
        <button
          type="button"
          onclick={onShare}
          class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
        >
          <span class="material-symbols-outlined text-[18px]">link</span>
          Share
        </button>
      {/if}
    </div>
    {/if}
  </div>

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
