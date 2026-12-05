<script lang="ts">
  // The right pane of the Models page: the models of one publisher.
  //
  // Every row is one model /v1/models can publish, with the switch that
  // decides whether it does. The list is paged rather than endless: a
  // publisher with 72 models would draw 72 rows, and the dashboard is served
  // from a small box where an unbounded list is a first-paint cost.
  import type { ModelCaps } from '../../api/types'
  import Badge from '../../lib/ui/Badge.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import type { ModelRow } from '../../lib/modelsViewState'
  import ModelCapsBadges from './ModelCapsBadges.svelte'

  interface Props {
    rows: ModelRow[]
    /** Capabilities per model id, for the publisher on screen. */
    caps: Record<string, ModelCaps>
    /** True while the capabilities of this publisher are still being fetched. */
    capsPending: boolean
    /** True when a write is in flight; every switch is disabled meanwhile. */
    busy: boolean
    onToggle: (row: ModelRow, enabled: boolean) => void
  }

  let { rows, caps, capsPending, busy, onToggle }: Props = $props()
</script>

<!-- One row per model. The id is the column the eye scans, so it is the one
     that keeps its width and never wraps; the display name is secondary and
     is allowed to shrink. -->
<ul class="m-0 list-none divide-y divide-border-subtle p-0">
  {#each rows as entry (entry.id)}
    <li class="flex items-center gap-3 px-3 py-1.5 transition-colors hover:bg-surface-2/40">
      <Toggle
        checked={!entry.disabled}
        disabled={busy}
        label={`${entry.disabled ? 'Enable' : 'Disable'} ${entry.id}`}
        title={`${entry.disabled ? 'Publish' : 'Hide'} ${entry.id}`}
        size="sm"
        onChange={(enabled) => onToggle(entry, enabled)}
      />

      <span class="flex min-w-0 flex-1 items-baseline gap-2">
        <span
          class="truncate font-code text-xs {entry.disabled ? 'text-text-muted' : 'text-text-main'}"
          title={entry.id}
        >
          {entry.id}
        </span>
        {#if entry.name && entry.name !== entry.id}
          <span class="min-w-0 flex-1 truncate text-[11px] text-text-muted">{entry.name}</span>
        {/if}
      </span>

      <span class="shrink-0">
        <ModelCapsBadges caps={caps[entry.id]} pending={capsPending} />
      </span>

      {#if entry.custom}
        <span class="shrink-0">
          <Badge tone="primary" size="sm">custom</Badge>
        </span>
      {/if}
      {#if entry.disabled}
        <span
          class="hidden shrink-0 text-[10px] uppercase tracking-wide text-text-subtle sm:inline"
        >
          hidden
        </span>
      {/if}
    </li>
  {/each}
</ul>
