<script lang="ts">
  /**
   * AutoClaw credits card: the desktop agent's Zai account points, read from
   * the local snapshot the collector writes (~/.ciel/state/autoclaw-credits.json).
   *
   * The app keeps its balance behind a private IPC bridge, so the gateway can
   * only serve what a local collector already snapshotted — a missing snapshot
   * is the normal state (AutoClaw not running with its debug port, or the
   * collector not installed), and the card hides itself completely rather than
   * showing an empty or broken frame.
   */
  import type { AutoClawCredits } from '../../api/types'
  import { request } from '../../api/runtime'
  import { onMount } from 'svelte'

  let data = $state<AutoClawCredits | null>(null)

  async function fetchAutoClawCredits(): Promise<AutoClawCredits | null> {
    try {
      return await request<AutoClawCredits>('/api/usage/autoclaw-credits')
    } catch {
      // 404 is the normal state: no snapshot yet (AutoClaw or the collector
      // absent). The card hides itself; no error surface needed.
      return null
    }
  }

  onMount(async () => {
    data = await fetchAutoClawCredits()
  })

  const ledger = $derived((data?.ledger ?? []).slice(0, 8))
  const spent = $derived(ledger.filter((row) => row.amount < 0).reduce((sum, row) => sum + -row.amount, 0))
  const earned = $derived(ledger.filter((row) => row.amount > 0).reduce((sum, row) => sum + row.amount, 0))

  function fmtWhen(iso: string): string {
    const t = Date.parse(iso)
    if (Number.isNaN(t)) return ''
    return new Date(t).toLocaleString(undefined, {
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
    })
  }
</script>

{#if data}
  <div
    class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] flex min-w-0 flex-col gap-3 p-4"
  >
    <div class="flex items-center justify-between gap-2">
      <span class="text-text-muted text-sm uppercase font-semibold">AutoClaw Credits</span>
      <span class="text-[10px] text-text-muted">{data.capturedAt ? fmtWhen(data.capturedAt) : ''}</span>
    </div>
    <div class="flex items-baseline gap-3">
      <span class="text-2xl font-bold text-primary tabular-nums" title="Current credits">
        {(data.total ?? 0).toLocaleString()}
      </span>
      {#if data.rewardPoints != null}
        <span class="text-xs text-text-muted">{data.rewardPoints.toLocaleString()} reward points</span>
      {/if}
    </div>
    <div class="flex items-center gap-4 text-[11px] text-text-muted">
      <span>recent spent {spent.toLocaleString()}</span>
      <span>recent earned {earned.toLocaleString()}</span>
    </div>
    {#if ledger.length > 0}
      <div class="space-y-1">
        {#each ledger as row}
          <div class="flex items-center justify-between gap-2 text-[11px]">
            <span class="truncate text-text-muted" title={row.description}>{row.description}</span>
            <span class="shrink-0 tabular-nums {row.amount < 0 ? 'text-red-500' : 'text-success'}">
              {row.amount > 0 ? '+' : ''}{row.amount}
            </span>
          </div>
        {/each}
      </div>
    {/if}
    <a
      href="https://github.com/lw-xiong"
      target="_blank"
      rel="noreferrer"
      class="w-fit text-[10px] text-primary underline hover:opacity-80"
    >
      AutoClaw credits snapshot (lw-xiong)
    </a>
  </div>
{/if}