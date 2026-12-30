<script lang="ts">
  import { Check, CloudUpload, Copy, Loader2, X } from 'lucide-svelte'
  import { api, type APIKey } from '../api/client'
  import { copyToClipboard } from '../lib/clipboard'
  import {
    duplicateBatchKeyNames,
    fillBatchKeyNames,
    formatKeyDownload,
    planBulkKeys,
    type BulkKeyProblem,
  } from '../lib/bulk-keys'
  import { applyBuyerPreset, BUYER_PRESETS, NO_PRESET_ID } from './keys/buyerKeyPresets'
  import { parseTokenAmount } from '../lib/tokenUnits'

  interface Props {
    isOpen?: boolean
    apiKeys?: APIKey[]
    onRefresh?: () => void
    onStatusRefresh?: () => void | Promise<void>
  }

  let {
    isOpen = $bindable(false),
    apiKeys = [],
    onRefresh,
    onStatusRefresh,
  }: Props = $props()

  let copiedId = $state<string | null>(null)

  function copy(text: string, id: string) {
    copyToClipboard(text)
    copiedId = id
    setTimeout(() => {
      if (copiedId === id) copiedId = null
    }, 2000)
  }

  // The create dialog is tabbed Single / Bulk, the way the Proxy Pools dialog
  // is: one button opens one dialog, and the two ways to add are a choice
  // inside it rather than two entry points.
  let createKeyTab = $state<'single' | 'bulk'>('single')
  let newKeyName = $state('')
  // The optional ceilings of a new key, written as text so a budget of ten
  // million reads as "10M" rather than as seven digits.
  let newKeyQuota = $state('')
  let newKeyContextLimit = $state('')
  let isSubmittingKey = $state(false)
  let newlyCreatedKey = $state<string | null>(null)
  // The buyer preset chosen in the create dialog. Plain is the default: a
  // normal key must not inherit a resale preset's allowlist, spend cap or
  // expiry just because the dialog opened. Selecting a preset pre-fills the
  // policy the key gets issued with; the fields stay editable afterwards in
  // the key's policy modal, so this is a starting point rather than a lock.
  let createKeyPreset = $state<string>(NO_PRESET_ID)
  // Bulk-create state. The pasted block is planned (not created) on every
  // keystroke so the preview counts what will happen before anything is sent,
  // and the results are held so the download and the success dialog can show
  // every secret the batch minted — a secret appears once, in this dialog and
  // in the downloaded file.
  let bulkKeyText = $state('')
  let bulkKeyBusy = $state(false)
  let bulkKeyError = $state<string | null>(null)
  let bulkKeyResults = $state<{ name: string; machineId: string; key: string }[]>([])

  // Keys management
  async function handleCreateKey(e: SubmitEvent) {
    e.preventDefault()
    if (!newKeyName.trim()) return

    // The two ceilings are optional, but a value the parser cannot read is
    // refused here rather than dropped: 0 means "unlimited", so a typo would
    // hand the operator a key with no ceiling at all.
    //
    // An EMPTY field is not a typo, it is the field left alone: it means the
    // key is created without that ceiling. The parser cannot read an empty
    // string — it answers null for it — so emptiness is settled here, before
    // the parser is asked.
    const quota = newKeyQuota.trim() ? parseTokenAmount(newKeyQuota) : 0
    if (quota === null) {
      alert('Token budget is not a token amount. Use a number, or a scale like 500K, 2M or 1B.')
      return
    }
    const context = newKeyContextLimit.trim() ? parseTokenAmount(newKeyContextLimit) : 0
    if (context === null) {
      alert('Context limit is not a token amount. Use a number, or a scale like 128K, 200K or 1M.')
      return
    }

    isSubmittingKey = true
    try {
      const res = await api.createApiKey({
        name: newKeyName.trim(),
        ...(quota > 0 ? { tokenQuota: quota } : {}),
        ...(context > 0 ? { contextLimit: context } : {}),
      })
      if (res.key) {
        newlyCreatedKey = res.key
        localStorage.setItem('9router_key', res.key)

        // POST /api/keys only mints the row — it accepts no policy fields — so a
        // preset key is minted and then issued the policy its preset names. The
        // plain default writes neither: its state is exactly what POST leaves
        // behind. For a preset, both calls are awaited and a failure is surfaced,
        // not swallowed: a key that exists but is unrestricted is worse than a
        // failed create, because the operator hands a buyer a credential that can
        // spend the whole account.
        const draft = applyBuyerPreset(createKeyPreset, newKeyName, new Date())
        if (draft.presetId !== NO_PRESET_ID) {
          try {
            // The budget goes first, so a failure in the allowlist write leaves a
            // capped-but-unrestricted key rather than a restricted key with no
            // limit — the second is the larger exposure. They cannot be one
            // request: the policy route's `access` object refuses the wildcard
            // patterns these presets are built from, so the allowlist goes through
            // the models route, which speaks the pattern language.
            await api.updateApiKeyPolicy(res.id, {
              rateLimitRpm: draft.rateLimitRpm,
              rateLimitTpm: 0,
              rateLimitConcurrency: 0,
              tokenQuota: 0,
              queueTimeoutMs: 0,
              expiresAt: draft.expiresAt,
              metadata: draft.metadata,
              name: draft.name,
              limitMicros: draft.limitMicros,
              limitTokens: draft.limitTokens,
              budgetPeriod: 'monthly',
              hardCutoff: draft.hardCutoff,
            })
            // An empty allowlist means allow-all, so the full-access preset simply
            // writes nothing rather than sending a pattern that denies everything.
            if (draft.models.length > 0) {
              await api.setApiKeyModels(res.id, draft.models)
            }
          } catch (err) {
            alert(
              `Key created, but its ${BUYER_PRESETS.find((p) => p.id === draft.presetId)?.label ?? draft.presetId} policy could not be applied: ${
                err instanceof Error ? err.message : String(err)
              }. Open the key's policy dialog to set the limit before sharing it.`,
            )
          }
        }

        newKeyName = ''
        newKeyQuota = ''
        newKeyContextLimit = ''
        isOpen = false
        await onStatusRefresh?.()
        onRefresh?.()
      }
    } catch (err) {
      alert(`Failed to create key: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isSubmittingKey = false
    }
  }
  // Bulk create. Each planned line is one POST /api/keys — the same endpoint
  // the single tab calls — so the batch path cannot mint a credential the
  // dashboard never saw and needs no new contract. Requests are issued one at
  // a time rather than with Promise.all: a burst of concurrent writes is the
  // pattern that produced the N+1 and race findings this repo keeps fixing,
  // and a batch of a dozen keys is not worth a parallel write path.
  const bulkPlan = $derived(planBulkKeys(bulkKeyText))
  const bulkEntries = $derived(fillBatchKeyNames(bulkPlan.entries))
  const bulkProblems = $derived.by(() => {
    const parse: BulkKeyProblem[] = bulkPlan.problems.map((p) => ({ ...p, reason: `line ${p.line}: ${p.reason}` }))
    const dupes = duplicateBatchKeyNames(bulkEntries, apiKeys.map((k) => k.name || ''))
    return [...parse, ...dupes]
  })
  function resetBulkKeyForm() {
    bulkKeyText = ''
    bulkKeyError = null
    bulkKeyResults = []
  }
  async function handleBulkCreateKeys() {
    if (bulkEntries.length === 0 || bulkProblems.length > 0) return
    bulkKeyBusy = true
    bulkKeyError = null
    const created: { name: string; machineId: string; key: string }[] = []
    try {
      for (const entry of bulkEntries) {
        const res = await api.createApiKey({ name: entry.name, machineId: entry.machineId })
        if (!res.key) throw new Error(`no secret returned for "${entry.name}"`)
        created.push({ name: entry.name, machineId: entry.machineId, key: res.key })
      }
      bulkKeyResults = created
      // The last key minted is the one the snippets and the session use, so a
      // batch leaves the dashboard pointed at a credential that exists.
      localStorage.setItem('9router_key', created[created.length - 1].key)
      bulkKeyText = ''
      await onStatusRefresh?.()
      onRefresh?.()
    } catch (err) {
      // A partial batch is a real outcome, not a failure to hide: the keys
      // created before the error exist and their secrets were shown once. The
      // dialog stays open with what succeeded so the operator can save it.
      bulkKeyResults = created
      bulkKeyError = `Created ${created.length} of ${bulkEntries.length}: ${err instanceof Error ? err.message : String(err)}`
    } finally {
      bulkKeyBusy = false
    }
  }
  function downloadBulkKeys() {
    const text = formatKeyDownload(bulkKeyResults)
    const blob = new Blob([text], { type: 'text/plain' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = '9router-api-keys.txt'
    a.click()
    URL.revokeObjectURL(url)
  }
</script>

<!-- MODAL: Create API Key -->
{#if isOpen}
  <div
    class="fixed inset-0 z-[100] flex items-center justify-center bg-black/75 backdrop-blur-sm p-4"
    onclick={(e) => {
      // Clicking the backdrop closes, matching every other overlay on this
      // dashboard (Tunnel Settings below). The handler sits on the backdrop
      // and compares the event target against itself, so a click that starts
      // inside the panel does not close the modal on its way out.
      if (e.target === e.currentTarget) {
        isOpen = false
        newKeyName = ''
        createKeyTab = 'single'
        resetBulkKeyForm()
      }
    }}
  >
    <div class="w-full {createKeyTab === 'bulk' ? 'max-w-lg' : 'max-w-md'} p-6 rounded-2xl bg-surface border border-border shadow-2xl space-y-4">
      <div class="flex items-center justify-between pb-3 border-b border-border">
        <h3 class="text-base font-bold text-text-main">Create API Key</h3>
        <button
          type="button"
          onclick={() => {
            isOpen = false
            newKeyName = ''
            createKeyTab = 'single'
            resetBulkKeyForm()
          }}
          class="text-text-muted hover:text-text-main cursor-pointer"
        >
          <X class="w-4 h-4" />
        </button>
      </div>
      <!-- Single / Bulk. The same segmented control the Proxy Pools dialog
           uses, so the two "one by hand vs many at once" dialogs match. -->
      <div class="flex gap-1 rounded-lg border border-border bg-surface-2/50 p-1">
        <button
          type="button"
          onclick={() => (createKeyTab = 'single')}
          class="flex-1 rounded-md px-3 py-1.5 text-xs font-semibold transition cursor-pointer {createKeyTab === 'single'
            ? 'bg-surface text-text-main shadow-sm'
            : 'text-text-muted hover:text-text-main'}"
        >
          Single
        </button>
        <button
          type="button"
          onclick={() => (createKeyTab = 'bulk')}
          class="flex-1 rounded-md px-3 py-1.5 text-xs font-semibold transition cursor-pointer {createKeyTab === 'bulk'
            ? 'bg-surface text-text-main shadow-sm'
            : 'text-text-muted hover:text-text-main'}"
        >
          Bulk
        </button>
      </div>
      {#if createKeyTab === 'single'}
      <form onsubmit={handleCreateKey} class="space-y-4">
        <!-- Buyer preset. Plain is the default, so a normal key keeps the
             unrestricted defaults POST /api/keys has always had. A preset
             stamps every policy field at mint time; the fields stay editable
             afterwards, so this is a starting point, not a lock. -->
        <div class="space-y-1">
          <label for="key-preset-input" class="block text-xs font-semibold text-text-muted">
            Issue with
          </label>
          <select
            id="key-preset-input"
            bind:value={createKeyPreset}
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-sm text-text-main focus:outline-none focus:border-brand-500"
          >
            <option value={NO_PRESET_ID}>Plain key — no preset</option>
            {#each BUYER_PRESETS as preset (preset.id)}
              <option value={preset.id}>{preset.label}</option>
            {/each}
          </select>
          <p class="text-[11px] text-text-subtle">
            {BUYER_PRESETS.find((p) => p.id === createKeyPreset)?.description ??
              'No model allowlist, spend cap or expiry. The key can call every model the gateway serves.'}
          </p>
        </div>
        <div class="space-y-1">
          <label for="key-name-input" class="block text-xs font-semibold text-text-muted">
            Key Name
          </label>
          <input
            id="key-name-input"
            type="text"
            bind:value={newKeyName}
            placeholder="Production Key"
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-sm text-text-main focus:outline-none focus:border-brand-500"
          />
        </div>

        <div class="space-y-1">
          <label for="key-quota-input" class="block text-xs font-semibold text-text-muted">
            Token budget (optional)
          </label>
          <input
            id="key-quota-input"
            type="text"
            bind:value={newKeyQuota}
            placeholder="10M"
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-sm text-text-main focus:outline-none focus:border-brand-500"
          />
          <p class="text-[10px] text-text-subtle">
            Lifetime tokens this key may spend. Once spent, requests are refused with 429.
          </p>
        </div>

        <div class="space-y-1">
          <label for="key-context-input" class="block text-xs font-semibold text-text-muted">
            Context limit (optional)
          </label>
          <input
            id="key-context-input"
            type="text"
            bind:value={newKeyContextLimit}
            placeholder="200K"
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-sm text-text-main focus:outline-none focus:border-brand-500"
          />
          <p class="text-[10px] text-text-subtle">
            Context window one request may use. A longer conversation is trimmed instead of refused.
          </p>
        </div>

        <div class="flex gap-2 pt-2">
          <button
            type="submit"
            disabled={!newKeyName.trim() || isSubmittingKey}
            class="flex-1 py-2 px-4 rounded-lg bg-brand-500 hover:bg-brand-600 disabled:opacity-50 text-white font-semibold text-xs transition cursor-pointer flex items-center justify-center gap-1.5"
          >
            {#if isSubmittingKey}
              <Loader2 class="w-3.5 h-3.5 animate-spin" />
              <span>Creating...</span>
            {:else}
              <span>Create</span>
            {/if}
          </button>
          <button
            type="button"
            onclick={() => {
              isOpen = false
              newKeyName = ''
            }}
            class="flex-1 py-2 px-4 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-semibold text-xs transition cursor-pointer border border-border"
          >
            Cancel
          </button>
        </div>
      </form>
      {:else}
      <!-- Bulk. One line per key, "name | machineId", both halves optional.
           The preview counts what will happen before anything is sent, and a
           secret is minted by the server exactly as the single tab does — the
           batch never invents one. -->
      <div class="space-y-3">
        <div class="space-y-1">
          <label for="bulk-keys-input" class="block text-xs font-semibold text-text-muted">
            One key per line — <span class="font-code">name | machineId</span>
          </label>
          <textarea
            id="bulk-keys-input"
            bind:value={bulkKeyText}
            rows={7}
            placeholder={'office | m-abc-123\nlaptop\n| m-def-456'}
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs font-mono text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500 resize-y"
          />
          <p class="text-[11px] text-text-subtle">
            Both halves are optional. A blank name becomes <span class="font-code">Key N</span>.
          </p>
        </div>

        {#if bulkEntries.length > 0 || bulkProblems.length > 0}
          <div class="rounded-lg border border-border bg-surface-2/50 px-3 py-2 space-y-1">
            <p class="text-xs font-semibold text-text-main">
              {bulkEntries.length} key{bulkEntries.length === 1 ? '' : 's'} will be created
            </p>
            {#each bulkEntries.slice(0, 8) as entry (entry.name + entry.machineId)}
              <p class="text-[11px] font-mono text-text-muted truncate">
                {entry.name || '(unnamed)'}{entry.machineId ? ` · ${entry.machineId}` : ''}
              </p>
            {/each}
            {#if bulkEntries.length > 8}
              <p class="text-[11px] text-text-subtle">+{bulkEntries.length - 8} more</p>
            {/if}
          </div>
        {/if}

        {#if bulkProblems.length > 0}
          <div class="rounded-lg border border-error/30 bg-error/10 px-3 py-2 space-y-1">
            <p class="text-xs font-semibold text-error">
              {bulkProblems.length} problem{bulkProblems.length === 1 ? '' : 's'} to fix first
            </p>
            {#each bulkProblems.slice(0, 6) as problem (problem.line + problem.reason)}
              <p class="text-[11px] text-error/90">{problem.reason}</p>
            {/each}
          </div>
        {/if}

        {#if bulkKeyError}
          <div class="rounded-lg border border-warning/30 bg-warning/10 px-3 py-2">
            <p class="text-xs font-semibold text-warning">{bulkKeyError}</p>
          </div>
        {/if}

        <div class="flex gap-2 pt-1">
          <button
            type="button"
            disabled={bulkEntries.length === 0 || bulkProblems.length > 0 || bulkKeyBusy}
            onclick={handleBulkCreateKeys}
            aria-label="Create keys"
            class="flex-1 py-2 px-4 rounded-lg bg-brand-500 hover:bg-brand-600 disabled:opacity-50 text-white font-semibold text-xs transition cursor-pointer flex items-center justify-center gap-1.5"
          >
            {#if bulkKeyBusy}
              <Loader2 class="w-3.5 h-3.5 animate-spin" />
              <span>Creating…</span>
            {:else}
              <span>Create {bulkEntries.length || ''}</span>
            {/if}
          </button>
          <button
            type="button"
            onclick={() => {
              isOpen = false
              createKeyTab = 'single'
              resetBulkKeyForm()
            }}
            class="flex-1 py-2 px-4 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-semibold text-xs transition cursor-pointer border border-border"
          >
            Cancel
          </button>
        </div>
      </div>
      {/if}
    </div>
  </div>
{/if}
<!-- MODAL: Bulk Keys Created -->
{#if bulkKeyResults.length > 0}
  <div
    class="fixed inset-0 z-[100] flex items-center justify-center bg-black/75 backdrop-blur-sm p-4"
    onclick={(e) => {
      if (e.target === e.currentTarget) {
        bulkKeyResults = []
        isOpen = false
        createKeyTab = 'single'
      }
    }}
  >
    <div class="w-full max-w-lg p-6 rounded-2xl bg-surface border border-border shadow-2xl space-y-4">
      <div class="flex items-center justify-between pb-3 border-b border-border">
        <h3 class="text-base font-bold text-text-main">
          {bulkKeyResults.length} API Key{bulkKeyResults.length === 1 ? '' : 's'} Created
        </h3>
      </div>

      <div class="bg-amber-500/10 border border-amber-500/20 rounded-xl p-4 space-y-1 text-amber-700 dark:text-amber-300">
        <p class="text-sm font-bold">Save these keys now!</p>
        <p class="text-xs leading-relaxed">
          This is the only time the secrets are shown. Each one can be revealed again from the
          table below, but anyone who reaches this dashboard can read it there — treat the file
          you download as a credential.
        </p>
      </div>

      <!-- Every secret in one scrollable list, so nothing is hidden behind a
           hover or a second click. -->
      <div class="max-h-64 overflow-y-auto rounded-lg border border-border bg-bg divide-y divide-border">
        {#each bulkKeyResults as result (result.key)}
          <div class="px-3 py-2 space-y-0.5">
            <p class="text-xs font-semibold text-text-main">
              {result.name}{result.machineId ? ` · ${result.machineId}` : ''}
            </p>
            <div class="flex items-center gap-2">
              <code class="flex-1 min-w-0 font-mono text-[11px] text-text-main break-all sm:truncate">{result.key}</code>
              <button
                type="button"
                onclick={() => copy(result.key, `bulk_${result.key}`)}
                class="shrink-0 text-text-muted hover:text-text-main cursor-pointer"
                aria-label={`Copy key for ${result.name}`}
              >
                {#if copiedId === `bulk_${result.key}`}
                  <Check class="w-3.5 h-3.5 text-success" />
                {:else}
                  <Copy class="w-3.5 h-3.5" />
                {/if}
              </button>
            </div>
          </div>
        {/each}
      </div>

      <div class="flex gap-2 pt-1">
        <button
          type="button"
          onclick={downloadBulkKeys}
          class="flex-1 py-2 px-4 rounded-lg bg-brand-500 hover:bg-brand-600 text-white font-semibold text-xs transition cursor-pointer flex items-center justify-center gap-1.5"
        >
          <CloudUpload class="w-3.5 h-3.5" />
          <span>Download .txt</span>
        </button>
        <button
          type="button"
          onclick={() => {
            bulkKeyResults = []
            isOpen = false
            createKeyTab = 'single'
          }}
          class="flex-1 py-2 px-4 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-semibold text-xs transition cursor-pointer border border-border"
        >
          Done
        </button>
      </div>
    </div>
  </div>
{/if}

{#if newlyCreatedKey}
  <div
    class="fixed inset-0 z-[100] flex items-center justify-center bg-black/75 backdrop-blur-sm p-4"
    onclick={(e) => {
      if (e.target === e.currentTarget) newlyCreatedKey = null
    }}
  >
    <div class="w-full max-w-md p-6 rounded-2xl bg-surface border border-border shadow-2xl space-y-4">
      <div class="flex items-center justify-between pb-3 border-b border-border">
        <h3 class="text-base font-bold text-text-main">API Key Created</h3>
      </div>

      <div class="bg-amber-500/10 border border-amber-500/20 rounded-xl p-4 space-y-1 text-amber-700 dark:text-amber-300">
        <p class="text-sm font-bold">Save this key now!</p>
        <p class="text-xs leading-relaxed">
          This key can be revealed and copied again from the table below, but treat it as a
          credential: anyone who reaches this dashboard can read it.
        </p>
      </div>

      <div class="flex items-center gap-2">
        <input
          type="text"
          value={newlyCreatedKey}
          readonly
          class="flex-1 font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main select-all"
        />
        <button
          type="button"
          onclick={() => copy(newlyCreatedKey || '', 'created_key')}
          class="flex items-center gap-1.5 px-3 py-2 rounded-lg bg-surface-2 hover:bg-surface-3 border border-border text-xs font-semibold text-text-main cursor-pointer"
        >
          {#if copiedId === 'created_key'}
            <Check class="w-3.5 h-3.5 text-success" />
            <span>Copied!</span>
          {:else}
            <Copy class="w-3.5 h-3.5" />
            <span>Copy</span>
          {/if}
        </button>
      </div>

      <div class="pt-2">
        <button
          type="button"
          onclick={() => (newlyCreatedKey = null)}
          class="w-full py-2 px-4 rounded-lg bg-brand-500 hover:bg-brand-600 text-white font-semibold text-xs transition cursor-pointer"
        >
          Done
        </button>
      </div>
    </div>
  </div>
{/if}
