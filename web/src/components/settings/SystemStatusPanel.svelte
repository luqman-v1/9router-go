<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '../../api/client'
  import type { MonitoringSummary } from '../../api/endpoints/settings'

  let summary = $state<MonitoringSummary | null>(null)
  let loading = $state(true)
  let error = $state('')

  onMount(load)

  async function load() {
    loading = true
    error = ''
    try {
      summary = await api.getMonitoring()
    } catch (err) {
      error = err instanceof Error ? err.message : String(err)
    } finally {
      loading = false
    }
  }

  function formatBytes(bytes?: number | null): string {
    if (!bytes || bytes <= 0) return '—'
    const units = ['B', 'KB', 'MB', 'GB', 'TB']
    let value = bytes
    let unit = 0
    while (value >= 1024 && unit < units.length - 1) {
      value /= 1024
      unit++
    }
    return `${value >= 10 || unit === 0 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`
  }

  function formatUptime(sec?: number): string {
    if (!sec || sec <= 0) return '—'
    const days = Math.floor(sec / 86400)
    const hours = Math.floor((sec % 86400) / 3600)
    if (days > 0) return `${days}d ${hours}h`
    const mins = Math.floor((sec % 3600) / 60)
    return hours > 0 ? `${hours}h ${mins}m` : `${mins}m`
  }

  function formatLoad(load?: [number, number, number] | null): string {
    if (!load || load.length < 3) return '—'
    return load.map((v) => (Math.round(v * 100) / 100).toString()).join(' / ')
  }

  function sharePct(pct: number | null | undefined): string {
    return pct === null || pct === undefined ? '' : ` · ${pct}%`
  }
</script>

<div class="space-y-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <p class="font-body text-xs text-text-muted max-w-xl leading-relaxed">
      One snapshot of the box and the gateway: host stats, entity counts, the 7-day leaders and
      breaker/DB health. Names and numbers only — no key value ever leaves the server.
    </p>
    <button
      type="button"
      onclick={load}
      disabled={loading}
      class="inline-flex items-center gap-1 rounded-md border border-border bg-surface-2 px-2 py-1 text-[11px] font-medium text-text-muted transition-colors hover:text-text-main cursor-pointer disabled:opacity-50"
    >
      <span class="material-symbols-outlined text-[13px] {loading ? 'animate-spin' : ''}">sync</span>
      Refresh
    </button>
  </div>

  {#if error}
    <p class="rounded-md border border-red-500/30 bg-red-500/10 px-2.5 py-1.5 text-xs text-red-600 dark:text-red-400" role="alert">
      {error}
    </p>
  {:else if summary}
    <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
      <!-- Host -->
      <div class="rounded-lg border border-border bg-surface-2/40 p-3 space-y-1.5">
        <h4 class="text-[10px] font-semibold uppercase tracking-wide text-text-muted/70">Host</h4>
        {#if summary.system}
          <p class="font-code text-[11px] text-text-main truncate" title={summary.system.hostname}>
            {summary.system.hostname} · {summary.system.os}
          </p>
          <p class="text-[11px] text-text-muted">
            {summary.system.cpuModel || 'CPU'} ({summary.system.cpuCores} cores) · load {formatLoad(summary.system.load)}
          </p>
          <p class="text-[11px] text-text-muted">
            RAM {formatBytes(summary.system.memFreeBytes)} free of {formatBytes(summary.system.memTotalBytes)}
          </p>
          {#if summary.system.disk}
            <p class="text-[11px] text-text-muted">
              Disk {formatBytes(summary.system.disk.usedBytes)} used · {formatBytes(summary.system.disk.availBytes)} avail
            </p>
          {/if}
          <p class="text-[11px] text-text-muted">
            Up {formatUptime(summary.system.uptimeSec)} · gateway {formatUptime(summary.system.appUptimeSec)}
          </p>
        {:else}
          <p class="text-[11px] text-text-muted">Host stats unavailable on this platform.</p>
        {/if}
      </div>

      <!-- Entities -->
      <div class="rounded-lg border border-border bg-surface-2/40 p-3 space-y-1.5">
        <h4 class="text-[10px] font-semibold uppercase tracking-wide text-text-muted/70">Entities</h4>
        <p class="text-[11px] text-text-muted">
          Providers <span class="font-semibold text-text-main">{summary.providers.total}</span>
          ({summary.providers.active} active)
        </p>
        <p class="text-[11px] text-text-muted">
          Proxy pools <span class="font-semibold text-text-main">{summary.proxies.pools}</span>
          ({summary.proxies.activePools} active, {summary.proxies.totalProxies} proxies)
        </p>
        <p class="text-[11px] text-text-muted">
          Combos <span class="font-semibold text-text-main">{summary.combos.total}</span>
          · Keys <span class="font-semibold text-text-main">{summary.keys.total}</span>
        </p>
      </div>

      <!-- Leaders -->
      <div class="rounded-lg border border-border bg-surface-2/40 p-3 space-y-1.5">
        <h4 class="text-[10px] font-semibold uppercase tracking-wide text-text-muted/70">7-day leaders</h4>
        {#if summary.fastest}
          <p class="text-[11px] text-text-muted">
            Fastest <span class="font-semibold text-text-main">{summary.fastest.name}</span>
            ({summary.fastest.meanMs} ms, {summary.fastest.samples} samples)
          </p>
        {/if}
        {#if summary.mostUsed}
          <p class="text-[11px] text-text-muted">
            Most used <span class="font-semibold text-text-main">{summary.mostUsed.name}</span>
            ({summary.mostUsed.requests} req, {summary.mostUsed.tokens} tok{sharePct(summary.mostUsed.sharePct)})
          </p>
        {/if}
        {#if summary.mostUsedKey}
          <p class="text-[11px] text-text-muted">
            Top key <span class="font-semibold text-text-main">{summary.mostUsedKey.name}</span>
            ({summary.mostUsedKey.requests} req{sharePct(summary.mostUsedKey.sharePct)})
          </p>
        {/if}
        {#if summary.mostKeys}
          <p class="text-[11px] text-text-muted">
            Most keys <span class="font-semibold text-text-main">{summary.mostKeys.name}</span>
            ({summary.mostKeys.total}, {summary.mostKeys.active} active{sharePct(summary.mostKeys.sharePct)})
          </p>
        {/if}
        {#if !summary.fastest && !summary.mostUsed && !summary.mostUsedKey && !summary.mostKeys}
          <p class="text-[11px] text-text-muted">No traffic in the last 7 days.</p>
        {/if}
      </div>
    </div>

    <!-- Health -->
    <div class="flex flex-wrap items-center gap-2">
      <span
        class="rounded-full px-2 py-0.5 text-[10px] font-semibold {summary.health.db === 'ok'
          ? 'border border-green-500/30 bg-green-500/10 text-green-600 dark:text-green-400'
          : 'border border-red-500/30 bg-red-500/10 text-red-600 dark:text-red-400'}"
      >
        DB {summary.health.db}
      </span>
      <span
        class="rounded-full px-2 py-0.5 text-[10px] font-semibold {summary.health.breakersOpen > 0
          ? 'border border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400'
          : 'border border-border text-text-muted'}"
      >
        {summary.health.breakersOpen} breaker{summary.health.breakersOpen === 1 ? '' : 's'} open
      </span>
    </div>
  {:else if !loading}
    <p class="text-[11px] text-text-muted">No summary yet.</p>
  {/if}
</div>
