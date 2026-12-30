<script lang="ts">
  import Badge from '../../lib/ui/Badge.svelte'
  import { nodeLimitsDraftOf, nodeLimitsSummary, nodeLimitsUsageSummary } from '../../lib/node-limits'
  import type { ProviderNode } from '../../api/client'

  interface Props {
    node: ProviderNode
    isAnthropic: boolean
    isResponsesNode: boolean
    onAddKey: () => void
    onExportKeys: () => void
    onShare: () => void
    onEdit: () => void
    onDelete: (nodeId: string) => void
  }

  let {
    node,
    isAnthropic,
    isResponsesNode,
    onAddKey,
    onExportKeys,
    onShare,
    onEdit,
    onDelete,
  }: Props = $props()
</script>

<div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
  <div class="mb-4 flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
    <div class="min-w-0">
      <h2 class="text-lg font-semibold">
        {isAnthropic ? 'Anthropic Compatible Details' : 'OpenAI Compatible Details'}
      </h2>
      <p class="break-all text-sm text-text-muted">
        {isAnthropic
          ? `Messages API · ${(node.baseUrl || '').replace(/\/$/, '')}/messages`
          : `${isResponsesNode ? 'Responses API' : 'Chat Completions'} · ${(node.baseUrl || '').replace(/\/$/, '')}/${isResponsesNode ? 'responses' : 'chat/completions'}`}
      </p>
    </div>
    <div class="grid grid-cols-1 gap-2 sm:flex sm:items-center">
      <button
        type="button"
        onclick={onAddKey}
        class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-brand-500 hover:bg-brand-600 text-white shadow-sm h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
      >
        <span class="material-symbols-outlined text-[18px]">add</span>
        Add API Key
      </button>
      <button
        type="button"
        onclick={onExportKeys}
        class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
      >
        <span class="material-symbols-outlined text-[18px]">download</span>
        Export Keys
      </button>
      <button
        type="button"
        onclick={onShare}
        class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
      >
        <span class="material-symbols-outlined text-[18px]">link</span>
        Share
      </button>
      <button
        type="button"
        onclick={onEdit}
        class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
      >
        <span class="material-symbols-outlined text-[18px]">edit</span>
        Edit
      </button>
      <button
        type="button"
        onclick={() => onDelete(node.id)}
        class="inline-flex items-center justify-center gap-2 font-semibold transition-all duration-150 ease-out cursor-pointer active:scale-[0.97] bg-surface-2 hover:bg-surface-3 text-text-main border border-border h-7 px-3 text-xs rounded-[8px] w-full sm:w-auto"
      >
        <span class="material-symbols-outlined text-[18px]">delete</span>
        Delete
      </button>
    </div>
  </div>
  <!-- Status only: the policy is edited in the node's dialog (the same fields as
       Name and Base URL there), so this line answers "what is this node allowed"
       without turning the page into a form. -->
  <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-text-muted">
    <span class="font-medium text-text-main">Capacity</span>
    <span class="font-mono">{nodeLimitsSummary(nodeLimitsDraftOf(node.limits ?? null))}</span>
    {#if node.limits}
      <span class="text-text-subtle">·</span>
      <span class="font-mono">{nodeLimitsUsageSummary(node.limits)}</span>
      {#if node.limits.expired}
        <Badge tone="error">Contract ended</Badge>
      {:else if node.limits.tokenQuota > 0 && node.limits.usedTokens >= node.limits.tokenQuota}
        <Badge tone="error">Quota spent</Badge>
      {/if}
    {/if}
  </div>
</div>
