<script lang="ts">
  interface Props {
    hasRiskNotice: boolean
    providerNoticeText?: string
    providerNoticeApiKeyUrl?: string
  }

  let { hasRiskNotice, providerNoticeText, providerNoticeApiKeyUrl }: Props = $props()
</script>

{#if hasRiskNotice}
  <div class="flex items-center gap-2 px-3 py-2 rounded-lg bg-yellow-500/10 border border-yellow-500/30">
    <span class="material-symbols-outlined text-[16px] text-yellow-500 mt-0.5 shrink-0">warning</span>
    <p class="text-xs text-red-600 dark:text-yellow-400 leading-relaxed">
      ⚠️ Risk Notice: This provider uses a subscription/OAuth session not officially licensed for proxy/router use. Account may be restricted or banned. Use at your own risk.
    </p>
  </div>
{/if}

{#if providerNoticeText}
  <div class="flex flex-col gap-2 rounded-lg border border-blue-500/30 bg-blue-500/10 px-3 py-2 sm:flex-row sm:items-center">
    <span class="material-symbols-outlined text-[16px] text-blue-500 shrink-0">info</span>
    <p class="min-w-0 flex-1 text-xs leading-relaxed text-blue-600 dark:text-blue-400">{providerNoticeText}</p>
    {#if providerNoticeApiKeyUrl}
      <a
        href={providerNoticeApiKeyUrl}
        target="_blank"
        rel="noopener noreferrer"
        class="inline-flex justify-center rounded bg-blue-500 px-2 py-1 text-xs font-medium text-white transition-colors hover:bg-blue-600 sm:py-0.5"
      >
        Get API Key →
      </a>
    {/if}
  </div>
{/if}
