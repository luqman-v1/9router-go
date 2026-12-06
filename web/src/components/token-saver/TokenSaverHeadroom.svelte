<script lang="ts">
  import { onMount, onDestroy } from 'svelte'
  import { api, type Settings } from '../../api/client'
  import { copyToClipboard } from '../../lib/clipboard'
  import Button from '../../lib/ui/Button.svelte'
  import Modal from '../../lib/ui/Modal.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'

  interface Props {
    settings?: Settings
    headroomEnabled?: boolean
    headroomAutostart?: boolean
    patchSetting: (patch: Partial<Settings>) => Promise<void>
  }

  let {
    settings = {},
    headroomEnabled = $bindable(false),
    headroomAutostart = $bindable(false),
    patchSetting,
  }: Props = $props()

  // Headroom owns its engine/URL/timeout/extras settings; the parent keeps the
  // two switches the recommended preset also writes, as bindable props.
  $effect(() => {
    const s = settings
    if (!s) return
    if (s.headroomEngine === 'external') headroomEngine = 'external'
    else if (s.headroomEngine === 'builtin') headroomEngine = 'builtin'
    if (typeof s.headroomUrl === 'string' && s.headroomUrl) headroomUrl = s.headroomUrl
    if (typeof s.headroomTimeoutMs === 'number' && s.headroomTimeoutMs > 0) {
      headroomTimeoutMs = s.headroomTimeoutMs
    }
    if (typeof s.headroomCodeAware === 'boolean') codeAware = s.headroomCodeAware
    if (typeof s.headroomKompress === 'boolean') kompress = s.headroomKompress
  })

  onMount(() => {
    refreshHeadroomStatus()
  })

  // The engine is the in-process one by default, so compression works without
  // the Python proxy installed. The value is only "external" once an operator
  // picks it, which is why the state default matches the backend default.
  let headroomEngine = $state<'builtin' | 'external'>('builtin')
  let headroomUrl = $state('http://localhost:8787')
  let headroomTimeoutMs = $state(3000)
  let headroomStatus = $state<{
    installed: boolean
    running: boolean
    python: string | null
    loading: boolean
    localUrl?: boolean
    canStart?: boolean
    managedPid?: number | null
    path?: string | null
    version?: string | null
    engine?: 'builtin' | 'external'
  }>({
    installed: false,
    running: false,
    python: null,
    loading: true,
  })

  let isHeadroomModalOpen = $state(false)
  let headroomActionLoading = $state(false)
  let headroomActionError = $state('')

  let headroomExtras = $state<{
    version: string | null
    extras: { code: boolean; ml: boolean }
    available: string[]
    loading: boolean
  }>({
    version: null,
    extras: { code: false, ml: false },
    available: ['code', 'ml'],
    loading: false,
  })

  let pendingExtras = $state<string[]>([])
  let extrasActionLoading = $state(false)
  let extrasActionError = $state('')
  let removingExtra = $state<string | null>(null)
  let installLog = $state('')
  let extrasConfirm = $state<{
    title: string
    message: string
    confirmText: string
    variant: 'primary' | 'danger'
    onConfirm: () => void
  } | null>(null)

  let codeAware = $state(false)
  let kompress = $state(true)
  let restartingProxy = $state(false)
  let logPollInterval: ReturnType<typeof setInterval> | null = null

  let headroomExpanded = $state(false)
  let copiedInstallCmd = $state(false)

  let headroomRunning = $derived(!!headroomStatus.running)
  // The status answers "is compression running", not "is a process running".
  // The built-in engine has no process, so a proxy-derived label read
  // "Not installed" on an instance that was compressing every request — the
  // opposite of the truth. The engine decides the wording, and the process
  // state only matters for the external engine that has one.
  //
  // The toggle gates the whole thing: this row renders whether or not
  // compression is switched on, so a built-in engine with the toggle off must
  // not read "Active" — nothing is being compressed on that request path.
  let headroomActive = $derived(
    headroomEnabled && (headroomEngine === 'external' ? headroomRunning : true)
  )
  let headroomStatusLabel = $derived(
    headroomStatus.loading
      ? 'Checking…'
      : headroomActive
        ? 'Active'
        : headroomStatus.localUrl !== false && !headroomStatus.installed
          ? 'Not installed'
          : headroomStatus.localUrl !== false
            ? 'Stopped'
            : 'External'
  )
  let headroomLocalUrl = $derived(headroomStatus.localUrl !== false)
  let headroomCanStart = $derived(!!headroomStatus.canStart)
  let headroomManaged = $derived(headroomLocalUrl && !!headroomStatus.managedPid)

  async function handleToggleHeadroom(value: boolean) {
    const nextUrl = headroomUrl.trim() || 'http://localhost:8787'
    headroomUrl = nextUrl
    headroomEnabled = value
    // The engine is written with the toggle so the two never disagree: a saved
    // row with headroomEnabled true and an unset engine resolves to the
    // built-in engine on the backend, and the panel must show that same choice.
    await patchSetting({ headroomEnabled: value, headroomUrl: nextUrl, headroomEngine: headroomEngine })
  }
  async function handleHeadroomEngineChange(value: 'builtin' | 'external') {
    headroomEngine = value
    await patchSetting({ headroomEngine: value })
    refreshHeadroomStatus()
  }

  async function handleToggleHeadroomAutostart(value: boolean) {
    headroomAutostart = value
    await patchSetting({ headroomAutostart: value })
  }

  async function handleHeadroomUrlBlur() {
    const next = headroomUrl.trim() || 'http://localhost:8787'
    headroomUrl = next
    await patchSetting({ headroomUrl: next })
    refreshHeadroomStatus()
  }

  async function handleHeadroomTimeoutBlur() {
    const raw = Math.round(Number(headroomTimeoutMs))
    const next = Number.isFinite(raw) && raw > 0 ? raw : 3000
    headroomTimeoutMs = next
    await patchSetting({ headroomTimeoutMs: next })
  }

  async function refreshHeadroomStatus() {
    headroomStatus = { ...headroomStatus, loading: true }
    try {
      const data = await api.getHeadroomStatus()
      headroomStatus = {
        installed: !!data.installed,
        running: !!data.running,
        python: data.python ?? null,
        loading: false,
        localUrl: data.localUrl,
        canStart: data.canStart,
        managedPid: data.managedPid,
        path: data.path,
        version: data.version,
        engine: data.engine === 'external' ? 'external' : 'builtin',
      }
      if (!data.installed) {
        headroomExtras = {
          version: null,
          extras: { code: false, ml: false },
          available: ['code', 'ml'],
          loading: false,
        }
        pendingExtras = []
        return
      }
      try {
        const ed = await api.getHeadroomExtras()
        headroomExtras = {
          version: ed.version ?? null,
          extras: (ed.extras as { code: boolean; ml: boolean }) || { code: false, ml: false },
          available: ed.available || ['code', 'ml'],
          loading: false,
        }
        pendingExtras = []
      } catch {
        headroomExtras = {
          version: null,
          extras: { code: false, ml: false },
          available: ['code', 'ml'],
          loading: false,
        }
        pendingExtras = []
      }
    } catch {
      headroomStatus = {
        installed: false,
        running: false,
        python: null,
        loading: false,
      }
      headroomExtras = {
        version: null,
        extras: { code: false, ml: false },
        available: ['code', 'ml'],
        loading: false,
      }
      pendingExtras = []
    }
  }

  async function handleHeadroomStart() {
    headroomActionError = ''
    headroomActionLoading = true
    try {
      const res = await api.startHeadroom()
      if (res.error) throw new Error(res.error)
      await refreshHeadroomStatus()
    } catch (e: any) {
      headroomActionError = e.message || 'Failed to start proxy'
    } finally {
      headroomActionLoading = false
    }
  }

  async function handleHeadroomStop() {
    headroomActionLoading = true
    try {
      await api.stopHeadroom()
      await refreshHeadroomStatus()
    } catch (e: any) {
      headroomActionError = e.message || 'Failed to stop proxy'
    } finally {
      headroomActionLoading = false
    }
  }

  function togglePendingExtra(extra: string) {
    if (pendingExtras.includes(extra)) {
      pendingExtras = pendingExtras.filter((e) => e !== extra)
    } else {
      pendingExtras = [...pendingExtras, extra]
    }
  }

  function startLogPolling() {
    installLog = ''
    if (logPollInterval) clearInterval(logPollInterval)
    const tick = async () => {
      try {
        const d = await api.getHeadroomExtras(true)
        if (typeof d.log === 'string') installLog = d.log
      } catch {}
    }
    tick()
    logPollInterval = setInterval(tick, 1500)
  }

  function stopLogPolling() {
    if (logPollInterval) {
      clearInterval(logPollInterval)
      logPollInterval = null
    }
  }

  onDestroy(() => {
    stopLogPolling()
  })

  async function installExtrasConfirmed() {
    if (pendingExtras.length === 0) return
    extrasActionLoading = true
    extrasActionError = ''
    startLogPolling()
    try {
      const data = await api.installHeadroomExtras(pendingExtras)
      headroomExtras = {
        ...headroomExtras,
        version: data.version ?? headroomExtras.version,
        extras: (data.extras as { code: boolean; ml: boolean }) || headroomExtras.extras,
      }
      pendingExtras = []
    } catch (e: any) {
      extrasActionError = e.message || 'Install failed'
    } finally {
      stopLogPolling()
      extrasActionLoading = false
    }
  }

  async function removeExtraConfirmed(extra: string) {
    removingExtra = extra
    extrasActionError = ''
    startLogPolling()
    try {
      const data = await api.uninstallHeadroomExtras([extra])
      headroomExtras = {
        ...headroomExtras,
        version: data.version ?? headroomExtras.version,
        extras: (data.extras as { code: boolean; ml: boolean }) || headroomExtras.extras,
      }
    } catch (e: any) {
      extrasActionError = e.message || 'Remove failed'
    } finally {
      stopLogPolling()
      removingExtra = null
    }
  }

  function handleInstallExtras() {
    if (pendingExtras.length === 0) return
    if (pendingExtras.includes('ml')) {
      extrasConfirm = {
        title: 'Install [ml]',
        message: '[ml] downloads ~1 GB (torch + huggingface-hub). Continue?',
        confirmText: 'Install',
        variant: 'primary',
        onConfirm: installExtrasConfirmed,
      }
      return
    }
    installExtrasConfirmed()
  }

  function handleRemoveExtra(extra: string) {
    extrasConfirm = {
      title: `Remove [${extra}]`,
      message: `Remove [${extra}] and its packages?`,
      confirmText: 'Remove',
      variant: 'danger',
      onConfirm: () => removeExtraConfirmed(extra),
    }
  }

  async function toggleExtraActive(extra: string, value: boolean) {
    extrasActionError = ''
    if (extra === 'code') codeAware = value
    if (extra === 'ml') kompress = value
    const key = extra === 'code' ? 'headroomCodeAware' : 'headroomKompress'
    await patchSetting({ [key]: value })
    if (!headroomStatus.running) return
    restartingProxy = true
    try {
      const res = await api.restartHeadroom()
      if (res.error) throw new Error(res.error)
      await refreshHeadroomStatus()
    } catch (e: any) {
      extrasActionError = e.message || 'Restart failed'
    } finally {
      restartingProxy = false
    }
  }


  function copyInstallCommand() {
    copyToClipboard('pip install "headroom-ai[proxy]"')
    copiedInstallCmd = true
    setTimeout(() => (copiedInstallCmd = false), 2000)
  }
</script>

    <!-- Compress context (Headroom) -->
    <div class="py-4 border-t border-border">
      <div class="flex items-center justify-between gap-4">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <p class="font-medium">
            Compress context{' '}
            <a
              href="https://github.com/chopratejas/headroom"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (Headroom)
            </a>
          </p>
          <span
            class="text-xs px-2 py-0.5 rounded {headroomActive ? 'bg-success/15 text-success' : 'bg-warning/15 text-warning'}"
          >
            {headroomStatusLabel}
          </span>
          <button
            type="button"
            onclick={() => (isHeadroomModalOpen = true)}
            class="text-xs text-primary underline hover:opacity-80 cursor-pointer"
          >
            {headroomActive ? 'Manage' : 'Setup'}
          </button>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          {#if headroomStatus.installed}
            <button
              type="button"
              onclick={() => (headroomExpanded = !headroomExpanded)}
              class="tap-target p-1.5 -m-1 rounded text-text-muted hover:text-text-main cursor-pointer transition-colors"
              title={headroomExpanded ? 'Hide settings' : 'Configure'}
              aria-label={headroomExpanded ? 'Hide Headroom settings' : 'Configure Headroom'}
              aria-expanded={headroomExpanded}
            >
              <span class="material-symbols-outlined text-base transition-transform {headroomExpanded ? 'rotate-180' : ''}">
                expand_more
              </span>
            </button>
          {/if}
          <Toggle
            checked={headroomEnabled}
            onChange={() => handleToggleHeadroom(!headroomEnabled)}
          />
        </div>
      </div>
      <p class="text-sm text-text-muted mt-1">
        Compress prompts via /v1/compress before routing to the model
      </p>
    </div>

    {#if headroomStatus.installed && headroomExpanded}
      <div class="mb-3 ml-1 pl-3 pb-4 border-l-2 border-border">
        <!-- Autostart with 9router -->
        <div class="flex items-center justify-between gap-4 py-2 border-b border-border/50 mb-3 max-w-lg">
          <div>
            <p class="text-xs font-medium text-text-main">Autostart with 9router</p>
            <p class="text-[11px] text-text-muted">Automatically launch local Headroom proxy when 9router-go boots</p>
          </div>
          <Toggle
            size="sm"
            checked={headroomAutostart}
            onChange={() => handleToggleHeadroomAutostart(!headroomAutostart)}
          />
        </div>
        <div class="flex items-center gap-2 flex-wrap">
          <span class="text-xs text-text-muted">
            Compression extras{headroomExtras.version ? ` · v${headroomExtras.version}` : ''}:
          </span>
          {#each headroomExtras.available as extra (extra)}
            {@const installed = !!headroomExtras.extras[extra as 'code' | 'ml']}
            {@const pending = pendingExtras.includes(extra)}
            {@const extraTitle =
              extra === 'code'
                ? 'tree-sitter AST compression for code responses'
                : 'Kompress-v2 HF model for prose/agentic traces (~+1GB)'}

            {#if installed}
              {@const active = extra === 'code' ? codeAware : kompress}
              <div
                class="flex items-center gap-1.5 text-xs px-2 py-1 rounded border border-success/40 bg-success/5 text-text"
                title={extraTitle}
              >
                <Toggle
                  size="sm"
                  checked={active}
                  disabled={restartingProxy}
                  onChange={() => toggleExtraActive(extra, !active)}
                />
                <span class="font-medium">[{extra}]</span>
                <button
                  type="button"
                  onclick={() => handleRemoveExtra(extra)}
                  disabled={removingExtra === extra}
                  class="ml-1 text-red-600 dark:text-red-400 underline hover:opacity-80 disabled:opacity-50 cursor-pointer"
                  title={`Uninstall [${extra}]`}
                >
                  {removingExtra === extra ? 'Uninstalling…' : 'Uninstall'}
                </button>
              </div>
            {:else}
              <label
                class="flex items-center gap-1.5 text-xs px-2 py-1 rounded border cursor-pointer transition-colors {pending
                  ? 'border-primary bg-primary/10 text-primary'
                  : 'border-border text-text-muted hover:bg-surface-2'}"
                title={extraTitle}
              >
                <input
                  type="checkbox"
                  class="w-3 h-3 cursor-pointer"
                  checked={pending}
                  onchange={() => togglePendingExtra(extra)}
                />
                <span class="font-medium">[{extra}]</span>
              </label>
            {/if}
          {/each}

          {#if pendingExtras.length > 0}
            <button
              type="button"
              onclick={handleInstallExtras}
              disabled={extrasActionLoading}
              class="px-2.5 py-1 rounded text-xs font-medium bg-primary text-white hover:bg-primary/90 disabled:opacity-50 transition-colors cursor-pointer"
            >
              {extrasActionLoading ? 'Installing…' : `Install (${pendingExtras.length})`}
            </button>
          {/if}
        </div>

        {#if extrasActionError}
          <p class="text-xs text-red-600 dark:text-red-400 mt-2">{extrasActionError}</p>
        {/if}

        {#if installLog}
          <pre
            class="mt-2 text-[10px] font-mono p-2 rounded bg-black/5 dark:bg-white/5 max-h-32 overflow-auto whitespace-pre-wrap"
          >{installLog}</pre>
        {/if}

        <p class="text-xs text-text-muted mt-1">
          Adding <code>[code]</code> enables tree-sitter AST compression (Python/JS/TS/Go/Rust/Java/C/C++/Perl). Adding{' '}
          <code>[ml]</code> adds ~1 GB (torch + huggingface-hub).
        </p>
      </div>
    {/if}

<!-- MODAL: Headroom Setup & Configuration -->
<Modal
  isOpen={isHeadroomModalOpen}
  title={headroomRunning ? 'Headroom' : 'Setup Headroom'}
  onClose={() => (isHeadroomModalOpen = false)}
>
  <div class="flex flex-col gap-4">
    <div class="flex items-center justify-between text-sm">
      <span>Status</span>
      <span class={headroomActive ? 'text-success font-medium' : 'text-warning font-medium'}>
        {headroomStatusLabel}
      </span>
    </div>

    {#if headroomEngine === 'external' && headroomRunning}
      <a
        href="/api/headroom/proxy/dashboard"
        target="_blank"
        rel="noreferrer"
        class="w-full rounded border border-border px-4 py-2 text-center text-sm hover:bg-surface-2 transition-colors text-text-main block font-medium"
      >
        Open Headroom Dashboard
      </a>
    {/if}

    <div class="flex flex-col gap-1">
      <p class="text-sm font-medium">Compression engine</p>
      <div class="flex gap-2" role="group" aria-label="Compression engine">
        <button
          type="button"
          onclick={() => handleHeadroomEngineChange('builtin')}
          aria-pressed={headroomEngine === 'builtin'}
          class="flex-1 px-3 py-2 rounded-lg border text-sm text-left transition-colors cursor-pointer {headroomEngine === 'builtin'
            ? 'border-primary bg-primary/10 text-text-main'
            : 'border-border bg-surface-2 text-text-muted hover:bg-surface-3'}"
        >
          <span class="font-medium block">Built-in</span>
          <span class="text-xs text-text-muted">In-process, no install</span>
        </button>
        <button
          type="button"
          onclick={() => handleHeadroomEngineChange('external')}
          aria-pressed={headroomEngine === 'external'}
          class="flex-1 px-3 py-2 rounded-lg border text-sm text-left transition-colors cursor-pointer {headroomEngine === 'external'
            ? 'border-primary bg-primary/10 text-text-main'
            : 'border-border bg-surface-2 text-text-muted hover:bg-surface-3'}"
        >
          <span class="font-medium block">External proxy</span>
          <span class="text-xs text-text-muted">Needs headroom-ai + URL</span>
        </button>
      </div>
      <p class="text-xs text-text-muted">
        Built-in compresses in this process — nothing to install, no extra round trip. The
        external proxy adds semantic compression but must be running at the URL below.
      </p>
    </div>
    <div class="flex flex-col gap-1">
      <p class="text-sm font-medium">Proxy URL</p>
      <input
        type="text"
        bind:value={headroomUrl}
        onblur={handleHeadroomUrlBlur}
        placeholder="http://localhost:8787"
        class="w-full px-3 py-2 rounded-lg bg-surface-2 border border-border font-mono text-sm focus:outline-none focus:ring-1 focus:ring-primary text-text-main"
      />
      <p class="text-xs text-text-muted">
        Use a local proxy for Start/Stop, or an external Docker sidecar like http://headroom:8787.
      </p>
    </div>

    <div class="flex flex-col gap-1">
      <p class="text-sm font-medium">Timeout (ms)</p>
      <input
        type="number"
        bind:value={headroomTimeoutMs}
        onblur={handleHeadroomTimeoutBlur}
        placeholder="3000"
        class="w-full px-3 py-2 rounded-lg bg-surface-2 border border-border font-mono text-sm focus:outline-none focus:ring-1 focus:ring-primary text-text-main"
      />
      <p class="text-xs text-text-muted">
        Request timeout in milliseconds. Defaults to 3000 ms.
      </p>
    </div>

    <div class="flex items-center justify-between py-2 border-t border-border">
      <div>
        <p class="text-sm font-medium text-text-main">Autostart with 9router</p>
        <p class="text-xs text-text-muted">
          {!headroomStatus?.installed
            ? 'Requires Headroom to be installed first'
            : 'Launch local Headroom proxy on 9router-go startup'}
        </p>
      </div>
      <Toggle
        checked={headroomAutostart}
        disabled={!headroomStatus?.installed}
        title={!headroomStatus?.installed ? 'Install Headroom first to enable autostart' : ''}
        onChange={() => handleToggleHeadroomAutostart(!headroomAutostart)}
      />
    </div>

    {#if headroomManaged}
      <Button
        onclick={handleHeadroomStop}
        variant="ghost"
        fullWidth
        disabled={headroomActionLoading}
      >
        {headroomActionLoading ? 'Stopping…' : 'Stop Headroom'}
      </Button>
    {:else if headroomRunning}
      <p class="text-sm text-success">
        Headroom proxy is reachable. You can enable the token saver.
      </p>
    {:else if headroomCanStart}
      <Button
        onclick={handleHeadroomStart}
        fullWidth
        disabled={headroomActionLoading}
      >
        {headroomActionLoading ? 'Starting…' : 'Start Headroom'}
      </Button>
    {:else if !headroomLocalUrl}
      <p class="text-sm text-warning">
        Start Headroom separately at the configured URL, then recheck.
      </p>
    {:else if !headroomStatus.python}
      <p class="text-sm text-warning">
        Python ≥ 3.10 required for local managed mode. Install Python first, or use an external proxy URL.
      </p>
    {:else}
      <div class="flex flex-col gap-1">
        <p class="text-sm font-medium">Install then click Start:</p>
        <div class="flex items-center gap-2">
          <pre
            class="flex-1 rounded bg-black/5 dark:bg-white/5 p-2 text-xs font-mono overflow-x-auto text-text-main"
          >{'pip install "headroom-ai[proxy]"'}</pre>
          <Button
            size="sm"
            variant="ghost"
            onclick={copyInstallCommand}
          >
            {copiedInstallCmd ? 'Copied' : 'Copy'}
          </Button>
        </div>
      </div>
    {/if}

    {#if headroomActionError}
      <p class="text-sm text-warning">{headroomActionError}</p>
    {/if}

    <div class="flex gap-2 pt-2">
      <Button
        onclick={() => refreshHeadroomStatus()}
        variant="ghost"
        fullWidth
      >
        Recheck
      </Button>
      <Button
        onclick={() => (isHeadroomModalOpen = false)}
        fullWidth
      >
        Done
      </Button>
    </div>
  </div>
</Modal>

<!-- MODAL: Confirmation for Extras -->
{#if extrasConfirm}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4"
    onclick={(e) => {
      if (e.target === e.currentTarget) extrasConfirm = null
    }}
  >
    <div class="w-full max-w-sm p-6 rounded-2xl bg-surface border border-border shadow-2xl space-y-4">
      <div class="space-y-1">
        <h3 class="text-base font-bold text-text-main">{extrasConfirm.title}</h3>
        <p class="text-sm text-text-muted">{extrasConfirm.message}</p>
      </div>
      <div class="flex gap-2 justify-end pt-2">
        <button
          type="button"
          onclick={() => (extrasConfirm = null)}
          class="px-4 py-2 rounded-lg border border-border text-text-main hover:bg-surface-2 transition-colors text-sm font-medium cursor-pointer"
        >
          Cancel
        </button>
        <button
          type="button"
          onclick={() => {
            const fn = extrasConfirm?.onConfirm
            extrasConfirm = null
            fn?.()
          }}
          class="px-4 py-2 rounded-lg text-sm font-medium text-white transition-colors cursor-pointer {extrasConfirm.variant ===
          'danger'
            ? 'bg-danger hover:bg-danger/80'
            : 'bg-primary hover:bg-primary/90'}"
        >
          {extrasConfirm.confirmText}
        </button>
      </div>
    </div>
  </div>
{/if}
