<script lang="ts">
  import type { ProxyPool } from '../../api/client'

  interface Props {
    activeProxyPools: ProxyPool[]
    freeProxyPoolId: string
    freeRotateStrategy: 'none' | 'round-robin' | 'random'
    isSavingFreeProxy: boolean
    savedFreeProxy: boolean
    onChange: (pool: string, rotate: 'none' | 'round-robin' | 'random') => void
    onCustomHeaders: () => void
  }

  let {
    activeProxyPools,
    freeProxyPoolId,
    freeRotateStrategy,
    isSavingFreeProxy,
    savedFreeProxy,
    onChange,
    onCustomHeaders,
  }: Props = $props()
</script>

<!-- Free Provider: NoAuthProxyCard -->
<div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6 flex flex-col gap-4">
  <div class="flex items-start gap-3">
    <span class="material-symbols-outlined text-[20px] text-primary mt-0.5">lock_open</span>
    <div class="flex-1 min-w-0">
      <p class="text-sm font-medium text-text-main">No authentication required</p>
      <p class="text-xs text-text-muted mt-0.5">
        This provider is ready to use. Optionally route requests through a proxy pool to bypass IP-based limits.
      </p>
    </div>
    {#if savedFreeProxy}
      <span class="px-2 py-0.5 rounded text-xs bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border border-emerald-500/30">
        Saved
      </span>
    {/if}
  </div>

  <!-- Proxy Pool Selector -->
  <div class="flex flex-col gap-1.5">
    <label for="free-proxy-pool" class="text-sm font-medium text-text-main">Proxy Pool</label>
    <select
      id="free-proxy-pool"
      value={freeProxyPoolId}
      onchange={(e) => onChange(e.currentTarget.value, freeRotateStrategy)}
      disabled={isSavingFreeProxy || freeRotateStrategy !== 'none'}
      class="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-sm text-text-main focus:outline-none focus:border-primary disabled:opacity-50 cursor-pointer"
    >
      <option value="none">None (direct)</option>
      {#each activeProxyPools as pool}
        <option value={pool.id}>{pool.name}</option>
      {/each}
    </select>
    {#if freeRotateStrategy !== 'none'}
      <p class="text-xs text-text-muted">
        Pool selector is ignored when rotation is active — all active pools are used.
      </p>
    {/if}
  </div>

  <!-- Rotation Strategy -->
  <div class="flex flex-col gap-1.5">
    <span class="text-sm font-medium text-text-main">Rotation Strategy</span>
    <div class="flex items-center gap-2 flex-wrap">
      <button
        type="button"
        onclick={() => onChange(freeProxyPoolId, 'none')}
        class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer {freeRotateStrategy === 'none'
          ? 'bg-primary text-white border-primary'
          : 'bg-surface-2 text-text-main border-border hover:bg-surface-3'}"
      >
        None (single pool)
      </button>
      <button
        type="button"
        onclick={() => onChange(freeProxyPoolId, 'round-robin')}
        disabled={activeProxyPools.length < 2}
        class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed {freeRotateStrategy === 'round-robin'
          ? 'bg-primary text-white border-primary'
          : 'bg-surface-2 text-text-main border-border hover:bg-surface-3'}"
      >
        Round-robin
      </button>
      <button
        type="button"
        onclick={() => onChange(freeProxyPoolId, 'random')}
        disabled={activeProxyPools.length < 2}
        class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed {freeRotateStrategy === 'random'
          ? 'bg-primary text-white border-primary'
          : 'bg-surface-2 text-text-main border-border hover:bg-surface-3'}"
      >
        Random
      </button>
    </div>
    {#if activeProxyPools.length < 2}
      <p class="text-xs text-text-muted">
        Need at least 2 active proxy pools for rotation.
      </p>
    {/if}
  </div>

  <!-- A no-auth provider sends requests too, so its outbound headers are
       just as fixable as an authenticated provider's. This is a deliberate
       fork-side addition, not upstream parity: at decolua/9router
       5ae63d22, CustomConfigCard.js returns null when the provider has no
       registry builtins and no saved override, so a no-auth provider with
       neither shows no card there. The free lanes are exactly where a
       vendor's UA gate bites hardest, so the button is offered here. -->
  <div class="flex items-center gap-2 border-t border-border-subtle pt-4">
    <button
      type="button"
      onclick={onCustomHeaders}
      class="inline-flex h-7 items-center gap-1.5 rounded-[8px] px-3 text-xs font-medium text-text-muted transition-colors hover:bg-surface-2 hover:text-text-main"
    >
      <span class="material-symbols-outlined text-[18px]" aria-hidden="true">tune</span>
      Custom headers
    </button>
    <p class="text-xs text-text-muted">
      Override headers this provider sends upstream.
    </p>
  </div>
</div>
