<script lang="ts">
  /**
   * AutoClaw credits, in the Quota Tracker page's own format: one
   * credit-balance row drawn by the same QuotaTable the page's other rows use
   * (the shape quota/parse.ts gives deepseek and ollama balances). The
   * snapshot is the only read surface — AutoClaw keeps its balance behind a
   * private IPC bridge — and a missing snapshot draws nothing, so a host
   * without the collector sees no row.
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
            name: 'AutoClaw credits',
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
  <QuotaTable quotas={row} compact />
{/if}