<script lang="ts">
  import { onMount } from 'svelte'
  import Badge from '../lib/ui/Badge.svelte'
  import Button from '../lib/ui/Button.svelte'
  import Card from '../lib/ui/Card.svelte'
  import Input from '../lib/ui/Input.svelte'
  import Toggle from '../lib/ui/Toggle.svelte'
  import {
    api,
    type ChaosConfig,
    type ChaosModelResult,
    type ChaosRunResult,
    type ProviderConnection,
  } from '../api/client'
  import { notifications } from '../lib/notifications'

  // Chaos Mode (OmniRoute parity): fan one task out to the selected providers
  // and compare the answers — the operator's model-evaluation panel.

  let config = $state<ChaosConfig | null>(null)
  let connections = $state<ProviderConnection[]>([])
  let loading = $state(true)
  let saving = $state(false)
  let running = $state(false)
  let runTask = $state('')
  let runMode = $state<'parallel' | 'collaborative'>('parallel')
  let runResult = $state<ChaosRunResult | null>(null)

  // Editable per-connection participation, keyed by provider id.
  let overrides = $state<Record<string, { enabled: boolean; modelId: string }>>({})

  const activeConnections = $derived(connections.filter((c) => c.isActive === 1))
  const participantCount = $derived(
    activeConnections.filter((c) => overrides[c.provider]?.enabled !== false).length
  )

  function loadOverrides(conns: ProviderConnection[], cfg: ChaosConfig) {
    const next: Record<string, { enabled: boolean; modelId: string }> = {}
    const stored = new Map(cfg.providerOverrides.map((o) => [o.providerId, o]))
    for (const conn of conns) {
      if (!conn.provider || next[conn.provider]) continue
      const o = stored.get(conn.provider)
      next[conn.provider] = {
        enabled: o ? o.enabled !== false : true,
        modelId: o?.modelId || conn.defaultModel || '',
      }
    }
    overrides = next
  }

  async function load() {
    loading = true
    try {
      const [cfg, conns] = await Promise.all([api.getChaosConfig(), api.getConnections()])
      config = cfg.config
      connections = conns
      loadOverrides(conns, cfg.config)
      runMode = cfg.config.defaultMode
    } catch {
      notifications.error('Failed to load Chaos Mode config')
    } finally {
      loading = false
    }
  }

  async function save() {
    if (!config) return
    saving = true
    try {
      const providerOverrides = Object.entries(overrides).map(([providerId, o]) => ({
        providerId,
        ...(o.modelId.trim() ? { modelId: o.modelId.trim() } : {}),
        enabled: o.enabled,
      }))
      const resp = await api.updateChaosConfig({
        enabled: config.enabled,
        defaultMode: config.defaultMode,
        providerOverrides,
        ...(config.systemPrompt?.trim() ? { systemPrompt: config.systemPrompt } : {}),
        timeoutMs: config.timeoutMs,
        maxTokens: config.maxTokens,
      })
      config = resp.config
      notifications.success('Chaos Mode config saved')
    } catch (err) {
      notifications.error(err instanceof Error ? err.message : 'Failed to save Chaos Mode config')
    } finally {
      saving = false
    }
  }

  async function reset() {
    saving = true
    try {
      const resp = await api.resetChaosConfig()
      config = resp.config
      loadOverrides(connections, resp.config)
      notifications.success('Chaos Mode config reset to defaults')
    } catch {
      notifications.error('Failed to reset Chaos Mode config')
    } finally {
      saving = false
    }
  }

  async function run() {
    if (!runTask.trim()) {
      notifications.error('Enter a task first')
      return
    }
    running = true
    runResult = null
    try {
      runResult = await api.runChaos({ task: runTask.trim(), mode: runMode })
    } catch (err) {
      notifications.error(err instanceof Error ? err.message : 'The chaos run failed')
    } finally {
      running = false
    }
  }

  function statusBadge(status: ChaosModelResult['status']): {
    tone: 'success' | 'warning' | 'danger'
    label: string
  } {
    if (status === 'success') return { tone: 'success', label: 'Success' }
    if (status === 'skipped') return { tone: 'warning', label: 'Skipped' }
    return { tone: 'danger', label: 'Error' }
  }

  function formatDuration(ms: number): string {
    if (ms < 1000) return `${ms}ms`
    return `${(ms / 1000).toFixed(1)}s`
  }

  onMount(load)
</script>

<div class="space-y-4">
  <Card
    title="Chaos Mode"
    subtitle="Send one task to many providers and compare the answers — parallel runs or collaborative rounds"
  >
    {#snippet action()}
      <div class="flex items-center gap-2">
        <Toggle
          label="Chaos Mode enabled"
          checked={config?.enabled ?? false}
          onchange={(v) => {
            if (config) config.enabled = v
          }}
        />
        <Button variant="ghost" size="sm" loading={loading} onclick={load}>Refresh</Button>
      </div>
    {/snippet}

    {#if loading || !config}
      <p class="text-sm text-text-muted">Loading…</p>
    {:else}
      <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <label class="text-sm">
          <span class="text-text-muted">Default mode</span>
          <select class="mt-1 w-full" bind:value={config.defaultMode}>
            <option value="parallel">Parallel — independent runs</option>
            <option value="collaborative">Collaborative — build on each other</option>
          </select>
        </label>
        <label class="text-sm">
          <span class="text-text-muted">Timeout per model (ms)</span>
          <Input type="number" bind:value={config.timeoutMs} />
        </label>
        <label class="text-sm sm:col-span-2">
          <span class="text-text-muted">max_tokens per model call</span>
          <Input type="number" bind:value={config.maxTokens} />
        </label>
      </div>
      <label class="block text-sm mt-4">
        <span class="text-text-muted">System prompt override (optional, ≤ 10 000 chars)</span>
        <textarea
          class="mt-1 w-full font-mono text-xs"
          rows="3"
          maxlength="10000"
          placeholder="Leave empty for the built-in chaos prompt"
          bind:value={config.systemPrompt}
        ></textarea>
      </label>

      <div class="mt-4">
        <p class="text-sm text-text-muted mb-2">
          Providers — {participantCount} of {activeConnections.length} active connections participate
        </p>
        {#if activeConnections.length === 0}
          <p class="text-sm text-text-muted">No active provider connections. Add one on the Providers tab first.</p>
        {:else}
          <div class="overflow-x-auto">
            <table class="w-full text-sm">
              <thead>
                <tr class="text-left text-text-muted border-b border-border-subtle">
                  <th class="py-2 pr-4">Provider</th>
                  <th class="py-2 pr-4">Default model</th>
                  <th class="py-2 pr-4">Model override</th>
                  <th class="py-2">Participates</th>
                </tr>
              </thead>
              <tbody>
                {#each activeConnections as conn (conn.id)}
                  <tr class="border-b border-border-subtle last:border-0">
                    <td class="py-2 pr-4 text-text-main">{conn.displayName || conn.name || conn.provider}</td>
                    <td class="py-2 pr-4 font-mono text-xs text-text-muted">{conn.defaultModel || '—'}</td>
                    <td class="py-2 pr-4">
                      <Input placeholder="model for this provider" bind:value={overrides[conn.provider].modelId} />
                    </td>
                    <td class="py-2">
                      <Toggle
                        label={`Participates: ${conn.displayName || conn.name || conn.provider}`}
                        checked={overrides[conn.provider].enabled}
                        onchange={(v) => (overrides[conn.provider].enabled = v)}
                      />
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </div>

      <div class="flex gap-2 mt-4">
        <Button variant="primary" size="sm" loading={saving} onclick={save} disabled={!config.enabled}>
          Save config
        </Button>
        <Button variant="secondary" size="sm" loading={saving} onclick={reset}>Reset to defaults</Button>
      </div>
    {/if}
  </Card>

  <Card title="Run a task" subtitle="One task, every participating provider answers it">
    <div class="space-y-3">
      <textarea
        class="w-full font-mono text-sm"
        rows="3"
        placeholder="The task every model should answer…"
        bind:value={runTask}
      ></textarea>
      <div class="flex items-center gap-2">
        <select class="text-sm" bind:value={runMode}>
          <option value="parallel">Parallel</option>
          <option value="collaborative">Collaborative</option>
        </select>
        <Button variant="primary" size="sm" loading={running} disabled={!config?.enabled} onclick={run}>
          Run
        </Button>
        {#if !config?.enabled}
          <span class="text-xs text-text-muted">Enable Chaos Mode above to run.</span>
        {/if}
      </div>

      {#if runResult}
        <div class="text-xs text-text-muted">
          {runResult.totalResults} results · {runResult.mode} · started {runResult.startedAt}
        </div>
        <div class="overflow-x-auto">
          <table class="w-full text-sm">
            <thead>
              <tr class="text-left text-text-muted border-b border-border-subtle">
                <th class="py-2 pr-4">Provider</th>
                <th class="py-2 pr-4">Model</th>
                <th class="py-2 pr-4">Status</th>
                <th class="py-2 pr-4 text-right">Duration</th>
                <th class="py-2">Output</th>
              </tr>
            </thead>
            <tbody>
              {#each runResult.models as m (m.providerId)}
                {@const badge = statusBadge(m.status)}
                <tr class="border-b border-border-subtle last:border-0 align-top">
                  <td class="py-2 pr-4 text-text-main">{m.providerName}</td>
                  <td class="py-2 pr-4 font-mono text-xs text-text-muted">{m.modelId || '—'}</td>
                  <td class="py-2 pr-4"><Badge tone={badge.tone} size="sm">{badge.label}</Badge></td>
                  <td class="py-2 pr-4 text-right text-text-muted">{formatDuration(m.durationMs)}</td>
                  <td class="py-2 max-w-md">
                    {#if m.error}
                      <p class="text-xs text-red-400 break-words">{m.error}</p>
                    {:else if m.content}
                      <p class="text-xs whitespace-pre-wrap break-words max-h-64 overflow-auto">{m.content}</p>
                    {/if}
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
        {#if runResult.summary}
          <details class="text-sm">
            <summary class="cursor-pointer text-text-muted">Collaborative summary</summary>
            <p class="mt-2 text-xs whitespace-pre-wrap break-words max-h-96 overflow-auto border border-border-subtle rounded p-2">
              {runResult.summary}
            </p>
          </details>
        {/if}
      {/if}
    </div>
  </Card>
</div>
