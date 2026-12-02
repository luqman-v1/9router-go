<script lang="ts">
  import { onMount } from 'svelte'
  import Badge from '../lib/ui/Badge.svelte'
  import Button from '../lib/ui/Button.svelte'
  import Card from '../lib/ui/Card.svelte'
  import Input from '../lib/ui/Input.svelte'
  import Toggle from '../lib/ui/Toggle.svelte'
  import { api, type ModelInventoryProvider } from '../api/client'
  import { notifications } from '../lib/notifications'

  // Central control for what /v1/models publishes.
  //
  // The backend already stores one disabled list per provider and the listing
  // endpoint honours it, so this page is the aggregate surface: it shows every
  // model the gateway can serve, grouped by provider, and writes the same
  // `disabledModels` rows the provider detail page writes. One list, two views.

  interface Props {
    onOpenProviders?: () => void
  }

  let { onOpenProviders = () => {} }: Props = $props()

  let providers = $state<ModelInventoryProvider[]>([])
  let loading = $state(true)
  let loadError = $state('')
  let saving = $state(false)
  let selectedKey = $state<string | null>(null)
  let search = $state('')
  let statusFilter = $state<'all' | 'enabled' | 'disabled'>('all')
  const FILTERS = [
    { id: 'all', label: 'All' },
    { id: 'enabled', label: 'Enabled' },
    { id: 'disabled', label: 'Disabled' },
  ] as const

  let totals = $derived.by(() => {
    let models = 0
    let disabled = 0
    let activeProviders = 0
    for (const p of providers) {
      models += p.models.length
      disabled += p.models.filter((m) => m.disabled).length
      if (p.active) activeProviders++
    }
    return { models, disabled, enabled: models - disabled, activeProviders }
  })

  let selected = $derived(providers.find((p) => p.provider === selectedKey) ?? null)

  let visibleModels = $derived.by(() => {
    const group = selected
    if (!group) return []
    const needle = search.trim().toLowerCase()
    return group.models.filter((m) => {
      if (statusFilter === 'enabled' && m.disabled) return false
      if (statusFilter === 'disabled' && !m.disabled) return false
      if (!needle) return true
      return m.id.toLowerCase().includes(needle) || (m.name || '').toLowerCase().includes(needle)
    })
  })

  let selectedCounts = $derived.by(() => {
    const group = selected
    if (!group) return { total: 0, enabled: 0, disabled: 0 }
    const disabled = group.models.filter((m) => m.disabled).length
    return { total: group.models.length, enabled: group.models.length - disabled, disabled }
  })

  async function load() {
    loading = true
    loadError = ''
    try {
      const res = await api.getModelInventory()
      providers = res.providers || []
      if (!providers.some((p) => p.provider === selectedKey)) {
        selectedKey = providers.find((p) => p.active)?.provider ?? providers[0]?.provider ?? null
      }
    } catch {
      loadError = 'Could not load the model inventory.'
      notifications.error('Failed to load models')
    } finally {
      loading = false
    }
  }

  /** Writes the provider's whole disabled list, the shape the API expects. */
  async function persist(group: ModelInventoryProvider) {
    saving = true
    try {
      const ids = group.models.filter((m) => m.disabled).map((m) => m.id)
      await api.saveDisabledModels(group.provider, ids)
    } finally {
      saving = false
    }
  }

  async function toggleModel(group: ModelInventoryProvider, id: string, enabled: boolean) {
    const entry = group.models.find((m) => m.id === id)
    if (!entry) return
    const before = entry.disabled
    entry.disabled = !enabled
    try {
      await persist(group)
    } catch {
      entry.disabled = before
      notifications.error(`Failed to update ${id}`)
    }
  }

  async function setVisible(enabled: boolean) {
    const group = selected
    if (!group) return
    const targets = new Set(visibleModels.map((m) => m.id))
    if (targets.size === 0) return
    const before = group.models.map((m) => ({ id: m.id, disabled: m.disabled }))
    for (const m of group.models) {
      if (targets.has(m.id)) m.disabled = !enabled
    }
    try {
      await persist(group)
      notifications.success(
        `${targets.size} model${targets.size === 1 ? '' : 's'} ${enabled ? 'enabled' : 'disabled'}`
      )
    } catch {
      for (const m of group.models) {
        const prev = before.find((b) => b.id === m.id)
        if (prev) m.disabled = prev.disabled
      }
      notifications.error('Failed to update models')
    }
  }

  function providerStatus(p: ModelInventoryProvider): { tone: 'success' | 'warning' | 'neutral'; label: string } {
    if (p.active) return { tone: 'success', label: 'active' }
    if (p.connected) return { tone: 'warning', label: 'inactive' }
    return { tone: 'neutral', label: 'no connection' }
  }

  onMount(load)
</script>

<div class="space-y-4">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h1 class="text-xl font-semibold text-text-main">Models</h1>
      <p class="text-sm text-text-muted mt-1">
        Choose which models <span class="font-code text-xs">/v1/models</span> publishes. A disabled
        model stays callable by id but is hidden from the listing, so pickers and clients stop
        offering it.
      </p>
    </div>
    <Button variant="secondary" size="sm" loading={loading} onclick={load}>Refresh</Button>
  </div>

  <div class="grid grid-cols-2 lg:grid-cols-4 gap-3">
    <Card padding="sm">
      <p class="text-xs text-text-muted">Published</p>
      <p class="text-2xl font-semibold text-text-main mt-1">{totals.enabled}</p>
    </Card>
    <Card padding="sm">
      <p class="text-xs text-text-muted">Disabled</p>
      <p class="text-2xl font-semibold text-text-main mt-1">{totals.disabled}</p>
    </Card>
    <Card padding="sm">
      <p class="text-xs text-text-muted">Total models</p>
      <p class="text-2xl font-semibold text-text-main mt-1">{totals.models}</p>
    </Card>
    <Card padding="sm">
      <p class="text-xs text-text-muted">Active providers</p>
      <p class="text-2xl font-semibold text-text-main mt-1">{totals.activeProviders}</p>
    </Card>
  </div>

  {#if loading}
    <Card>
      <p class="text-sm text-text-muted">Loading models…</p>
    </Card>
  {:else if loadError}
    <Card>
      <div class="flex items-center justify-between gap-3">
        <p class="text-sm text-text-muted">{loadError}</p>
        <Button variant="secondary" size="sm" onclick={load}>Retry</Button>
      </div>
    </Card>
  {:else if providers.length === 0}
    <Card title="No models yet" subtitle="A provider has to be connected before its models can be published">
      <p class="text-sm text-text-muted">
        Add a provider connection first. Models from every connected provider will show up here, and
        you can switch them on or off at any time.
      </p>
      <div class="mt-4">
        <Button variant="primary" size="sm" onclick={onOpenProviders}>Go to Providers</Button>
      </div>
    </Card>
  {:else}
    <div class="grid gap-3 lg:grid-cols-[260px_minmax(0,1fr)]">
      <!-- Provider rail. Horizontal on a phone so the model list keeps the
           full width, a column from lg up. -->
      <Card padding="xs" class="lg:h-fit">
        <div class="flex gap-2 overflow-x-auto lg:block lg:space-y-1 lg:overflow-visible">
          {#each providers as p (p.provider)}
            {@const status = providerStatus(p)}
            {@const off = p.models.filter((m) => m.disabled).length}
            <button
              type="button"
              onclick={() => (selectedKey = p.provider)}
              class="min-w-[180px] shrink-0 lg:min-w-0 lg:w-full text-left rounded-[10px] px-3 py-2 transition-colors {selectedKey ===
              p.provider
                ? 'bg-brand-500/10 border border-brand-500/30'
                : 'border border-transparent hover:bg-surface-2'}"
              aria-current={selectedKey === p.provider ? 'true' : undefined}
            >
              <div class="flex items-center justify-between gap-2">
                <span class="truncate text-sm font-medium text-text-main">{p.label || p.provider}</span>
                <span class="font-code text-[11px] text-text-muted shrink-0">
                  {p.models.length - off}/{p.models.length}
                </span>
              </div>
              <div class="flex items-center gap-2 mt-1">
                <span class="font-code text-[11px] text-text-subtle truncate">{p.provider}</span>
                <Badge tone={status.tone} size="sm">{status.label}</Badge>
                {#if off > 0}
                  <Badge tone="danger" size="sm">{off} off</Badge>
                {/if}
              </div>
            </button>
          {/each}
        </div>
      </Card>

      <Card padding="none" class="overflow-hidden">
        {#if selected}
          {@const group = selected}
          <div class="p-4 border-b border-border-subtle space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h2 class="text-base font-semibold text-text-main">{group.label || group.provider}</h2>
                <p class="text-xs text-text-muted">
                  <span class="font-code">{group.provider}</span> ·
                  {selectedCounts.enabled} published · {selectedCounts.disabled} disabled
                </p>
              </div>
              <div class="flex items-center gap-2">
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={saving || visibleModels.length === 0}
                  onclick={() => setVisible(true)}
                >
                  Enable shown
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={saving || visibleModels.length === 0}
                  onclick={() => setVisible(false)}
                >
                  Disable shown
                </Button>
              </div>
            </div>

            <div class="flex flex-wrap items-center gap-2">
              <div class="w-full sm:w-64">
                <Input placeholder="Search model or id…" bind:value={search} />
              </div>
              <div class="inline-flex rounded-[10px] border border-border overflow-hidden">
                {#each FILTERS as f (f.id)}
                  <button
                    type="button"
                    onclick={() => (statusFilter = f.id)}
                    class="px-3 py-2 text-xs font-medium transition-colors {statusFilter === f.id
                      ? 'bg-brand-500/10 text-brand-600 dark:text-brand-400'
                      : 'text-text-muted hover:bg-surface-2'}"
                  >
                    {f.label}
                  </button>
                {/each}
              </div>
            </div>
          </div>

          <div class="max-h-[62vh] overflow-y-auto custom-scrollbar">
            {#each visibleModels as m (m.id)}
              <div class="flex items-center gap-3 px-4 py-2.5 border-b border-border-subtle last:border-0">
                <div class="min-w-0 flex-1">
                  <div class="flex items-center gap-2">
                    <span class="truncate text-sm text-text-main">{m.name || m.id}</span>
                    {#if m.custom}
                      <Badge tone="primary" size="sm">custom</Badge>
                    {/if}
                    {#if m.disabled}
                      <Badge tone="danger" size="sm">off</Badge>
                    {/if}
                  </div>
                  {#if m.name && m.name !== m.id}
                    <p class="truncate font-code text-[11px] text-text-muted">{m.id}</p>
                  {/if}
                </div>
                <span class="hidden sm:inline text-[11px] text-text-subtle">
                  {m.disabled ? 'not listed' : 'listed'}
                </span>
                <Toggle
                  checked={!m.disabled}
                  disabled={saving}
                  label={`${m.disabled ? 'Enable' : 'Disable'} ${m.id}`}
                  size="sm"
                  onChange={(enabled) => toggleModel(group, m.id, enabled)}
                />
              </div>
            {:else}
              <div class="px-4 py-8 text-center text-sm text-text-muted">
                No model matches that filter.
              </div>
            {/each}
          </div>
        {/if}
      </Card>
    </div>
  {/if}
</div>
