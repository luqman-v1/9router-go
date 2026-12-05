<script lang="ts">
  // The capability chips one model row carries.
  //
  // The dashboard resolves capabilities server-side (GET /api/models/caps), so
  // the chips are facts about the model rather than a guess from its name: a
  // model that takes an image says so here, and one that answers with a
  // visible reasoning trace says so too. The context window is the number an
  // operator actually picks a model by, so it sits next to the chips instead
  // of behind a hover title.
  import type { ModelCaps } from '../../api/types'
  import { formatTokenAmount } from '../../lib/tokenUnits'

  interface Props {
    caps?: ModelCaps
    /** True when the caps for this model have not been resolved yet. */
    pending?: boolean
  }

  let { caps, pending = false }: Props = $props()

  let ctx = $derived(caps?.contextWindow && caps.contextWindow > 0 ? caps.contextWindow : 0)
</script>

{#if pending}
  <!-- Skeleton row: the caps are one request away, and a row that grows when
       they land shifts every row under it. The reserved width keeps the list
       from jumping. -->
  <span class="inline-flex h-4 w-20 animate-pulse rounded bg-surface-3" aria-hidden="true"></span>
{:else}
  <span class="inline-flex items-center gap-1.5">
    {#if ctx > 0}
      <span class="font-code text-[10px] tabular-nums text-text-subtle" title="Context window">
        {formatTokenAmount(ctx)}
      </span>
    {/if}
    <!-- The icons are the second column of information: on a phone the
         context window is the number an operator picks a model by, and the
         icons only fit beside it on a wider row. -->
    <span class="hidden items-center gap-1.5 sm:inline-flex">
      {#if caps?.vision}
        <span
          class="material-symbols-outlined text-[13px] leading-none text-text-subtle"
          title="Accepts image input"
          aria-label="Accepts image input"
          role="img"
        >
          image
        </span>
      {/if}
      {#if caps?.reasoning}
        <span
          class="material-symbols-outlined text-[13px] leading-none text-text-subtle"
          title="Supports reasoning / thinking"
          aria-label="Supports reasoning / thinking"
          role="img"
        >
          psychology
        </span>
      {/if}
      {#if caps?.free}
        <span
          class="material-symbols-outlined text-[13px] leading-none text-text-subtle"
          title="Free tier"
          aria-label="Free tier"
          role="img"
        >
          sell
        </span>
      {/if}
    </span>
  </span>
{/if}
