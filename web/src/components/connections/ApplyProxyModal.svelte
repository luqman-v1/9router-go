<script lang="ts">
  import { api, type ProviderConnection, type ProxyPool } from '../../api/client'

  interface Props {
    show?: boolean
    providerConnections: ProviderConnection[]
    proxyPools: ProxyPool[]
    activeProxyPools: ProxyPool[]
    onRefresh: () => void
    proxyAssignmentPayload: (poolId: string | null) => { proxyPoolId: string | null; providerSpecificData: { proxyPoolId: string | null } }
  }

  let {
    show = $bindable(false),
    providerConnections,
    proxyPools,
    activeProxyPools,
    onRefresh,
    proxyAssignmentPayload,
  }: Props = $props()

  let isApplyingProxy = $state(false)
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
      show = false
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
    show = false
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
</script>

<!-- 3. Apply Proxy Modal -->
{#if show}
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
