<script lang="ts">
  /**
   * AutoClaw credits as one more account card on the Quota Tracker page: the
   * same card chrome every connection card on this page uses (rounded-[14px]
   * surface, border-b header with icon + name + muted subline, `px-2 py-1.5`
   * body), and inside the body the same credit-balance row shape
   * quota/parse.ts gives deepseek and ollama, drawn by the page's own
   * QuotaTable. The snapshot is the only read surface — AutoClaw keeps its
   * balance behind a private IPC bridge — and a missing snapshot draws
   * nothing, so a host without the collector sees no card at all.
   */
  import type { AutoClawCredits } from '../../api/types'
  import { request } from '../../api/runtime'
  import { onMount } from 'svelte'
  import QuotaTable from '../quota/QuotaTable.svelte'

  let data = $state<AutoClawCredits | null>(null)

  onMount(async () => {
    try {
      data = await request<AutoClawCredits>('/api/usage/autoclaw-credits')
    } catch {
      // 404 is the normal state: no snapshot yet (AutoClaw or the collector
      // absent). Nothing is drawn.
      data = null
    }
  })

  const row = $derived(
    data
      ? [
          {
            name: 'Zai points',
            used: 0,
            total: data.total,
            isCreditBalance: true,
            currency: 'credits',
          },
        ]
      : []
  )
</script>

{#if row.length > 0}
  <div
    class="flex min-w-0 flex-col overflow-hidden rounded-[14px] border border-border-subtle bg-surface shadow-[var(--shadow-soft)]"
  >
    <!-- Card header, same chrome as the connection cards above -->
    <div class="border-b border-border-subtle px-3 py-2">
      <div class="flex min-w-0 items-center gap-2">
        <div class="flex h-8 w-8 shrink-0 items-center justify-center overflow-hidden rounded-md">
          <span class="material-symbols-outlined text-[20px] text-primary">smart_toy</span>
        </div>
        <div class="min-w-0">
          <h3 class="truncate text-sm font-semibold text-text-main">AutoClaw</h3>
          <p class="truncate text-xs text-text-muted">Account credits</p>
        </div>
      </div>
    </div>

    <!-- Card body: the credit-balance row, same wrapper as the others -->
    <div class="px-2 py-1.5">
      <QuotaTable quotas={row} compact />
    </div>
  </div>
{/if}