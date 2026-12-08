<script lang="ts">
  import Button from '../../lib/ui/Button.svelte'

  interface Props {
    onCreateClick: () => void
  }

  let { onCreateClick }: Props = $props()
</script>

<div class="flex flex-wrap items-start gap-x-4 gap-y-2">
  <Button icon="add" size="sm" onclick={onCreateClick}>
    Create Combo
  </Button>
  <details class="min-w-0 text-sm text-text-muted">
    <summary class="w-fit cursor-pointer rounded-md py-1.5 font-medium hover:text-text-main focus-visible:outline-2 focus-visible:outline-brand-500">
      Routing strategy guide
    </summary>
    <ul class="mt-2 grid max-w-2xl gap-1">
      <li><strong class="text-text-main">Fallback</strong> tries models in order and moves on after a failure.</li>
      <li><strong class="text-text-main">Round Robin</strong> rotates models across requests to spread load.</li>
      <li><strong class="text-text-main">Fusion</strong> queries models in parallel. The judge combines their answers, so each request bills the models and the judge.</li>
    </ul>
  </details>
</div>
