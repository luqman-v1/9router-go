<script lang="ts">
  // The left pane of the Models page: one row per publisher.
  //
  // The rail replaces the old stack of collapsible groups. The page had one
  // section per provider and every section open, so the page grew with the
  // catalog — an install with a dozen connections produced a page several
  // thousand pixels tall. A rail scrolls on its own and the page does not
  // grow, and picking a publisher is one click instead of a scroll.
  //
  // The row carries the facts that decide whether the publisher is worth
  // opening: how many models it publishes, how many are switched off, and
  // whether its connection is live at all.
  import type { PublisherSummary } from '../../lib/modelsViewState'
  import ProviderIcon from '../connections/ProviderIcon.svelte'

  interface Props {
    summaries: PublisherSummary[]
    /** The storage alias of the publisher whose models are on the right. */
    selected: string
    /** Publishers whose models the current search keeps. */
    matching: Set<string>
    onSelect: (provider: string) => void
  }

  let { summaries, selected, matching, onSelect }: Props = $props()

  function statusOf(summary: PublisherSummary): { label: string; dot: string } {
    if (summary.publisher.kind === 'combos') return { label: 'Published by combos', dot: 'bg-info' }
    if (summary.publisher.active) return { label: 'Active connection', dot: 'bg-emerald-500' }
    if (summary.publisher.connected) return { label: 'Connection switched off', dot: 'bg-amber-500' }
    return { label: 'No connection', dot: 'bg-text-muted/50' }
  }
</script>

<!-- The list is a listbox: the operator picks one publisher, and the arrow
     keys move between them. The rows are buttons, so the same click works
     with a mouse, a finger and the keyboard. -->
<div
  class="flex h-full min-h-0 flex-col overflow-hidden rounded-xl border border-border bg-surface"
  role="listbox"
  aria-label="Model publishers"
>
  <div class="min-h-0 flex-1 overflow-y-auto custom-scrollbar p-1.5">
    {#each summaries as summary (summary.publisher.provider)}
      {@const isSelected = summary.publisher.provider === selected}
      {@const status = statusOf(summary)}
      {@const dimmed = matching.size > 0 && !matching.has(summary.publisher.provider)}
      <button
        type="button"
        role="option"
        aria-selected={isSelected}
        aria-label="{summary.label} — {summary.enabled} of {summary.total} published, {summary.disabled} hidden"
        onclick={() => onSelect(summary.publisher.provider)}
        title="{summary.label} — {status.label}"
        class="flex w-full items-center gap-2 rounded-[10px] px-2 py-1.5 text-left transition-colors {isSelected
          ? 'bg-brand-500/10 text-text-main'
          : 'text-text-muted hover:bg-surface-2 hover:text-text-main'} {dimmed ? 'opacity-40' : ''}"
      >
        <ProviderIcon id={summary.publisher.id} size="sm" />
        <span class="min-w-0 flex-1">
          <span class="block truncate text-xs font-medium {isSelected ? 'text-text-main' : ''}">
            {summary.label}
          </span>
          <span class="mt-0.5 flex items-center gap-1.5">
            <span class="size-1.5 shrink-0 rounded-full {status.dot}" title={status.label}></span>
            <span class="font-code text-[10px] tabular-nums text-text-subtle">
              {summary.enabled}/{summary.total}
            </span>
            {#if summary.disabled > 0}
              <span class="font-code text-[10px] tabular-nums text-text-subtle">
                · {summary.disabled} off
              </span>
            {/if}
          </span>
        </span>
        {#if summary.publisher.kind === 'combos'}
          <span class="shrink-0 rounded-full bg-info/10 px-1.5 py-0.5 text-[10px] font-medium text-info">
            combo
          </span>
        {/if}
      </button>
    {/each}
  </div>
</div>
