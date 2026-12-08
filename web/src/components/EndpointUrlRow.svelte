<script lang="ts">
  import type { Snippet } from 'svelte'

  interface Props {
    label: string
    labelClass?: string
    active: boolean
    menuLabel: string
    urlValue: string
    revealed: boolean
    menu: Snippet
    status?: Snippet
  }

  let { label, labelClass, active, menuLabel, urlValue, revealed, menu, status }: Props = $props()

  function maskUrl(_url: string): string {
    return '•'.repeat(24)
  }
</script>

<!-- One endpoint row: label bar with its action, then the URL beneath it,
     inside a single rounded box. The URL is the address and nothing else;
     show/hide and copy live in the row's overflow menu so the address keeps
     the full width on a phone. A row with no URL yet renders its status
     snippet in the same slot, so the box keeps its height. -->
<div class="rounded-lg bg-surface-2 border border-border overflow-hidden">
  <div class="relative flex items-center gap-2 h-9 px-2">
    <span class="w-1.5 h-1.5 rounded-full shrink-0 {active ? 'bg-success' : 'bg-text-subtle'}"></span>
    <span
      class="min-w-0 flex-1 text-xs font-mono text-left font-semibold truncate {active
        ? labelClass || 'text-text-main'
        : 'text-text-muted'}"
    >
      {label}
    </span>
    <div class="relative z-10 w-9 shrink-0">
      {@render menu()}
    </div>
  </div>
  {#if urlValue}
    <div class="border-t border-border-subtle px-3">
      <input
        type="text"
        value={revealed ? `${urlValue}/v1` : maskUrl(`${urlValue}/v1`)}
        readonly
        aria-label="{menuLabel} URL"
        class="w-full min-w-0 font-mono text-sm bg-transparent border-0 rounded-none py-1.5 text-text-main selection:bg-brand-500/30 focus:outline-none"
      />
    </div>
  {:else}
    <div class="flex items-center gap-2 border-t border-border-subtle px-3 py-1.5 text-[11px] text-text-muted">
      {@render status?.()}
    </div>
  {/if}
</div>
