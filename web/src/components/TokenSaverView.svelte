<script lang="ts">
  import { onMount } from 'svelte'
  import Card from '../lib/ui/Card.svelte'
  import Toggle from '../lib/ui/Toggle.svelte'
  import TokenSaverHeadroom from './token-saver/TokenSaverHeadroom.svelte'
  import TokenSaverCaveman from './token-saver/TokenSaverCaveman.svelte'
  import TokenSaverRtk from './token-saver/TokenSaverRtk.svelte'
  import { api, type Settings } from '../api/client'

  interface Props {
    settings?: Settings
    onRefresh?: () => void
  }

  let { settings = {}, onRefresh }: Props = $props()

  // State
  // Cross-turn tool-output dedup: a tool result identical to an earlier one in
  // the same conversation is replaced by a short reference to it.
  let toolDedupEnabled = $state(false)
  // Context compaction: tool outputs behind the protected head and tail fold
  // into head/tail stubs once the request outgrows the model's budget.
  let compactEnabled = $state(false)
  // Safe deterministic cleanup: blank-line runs merge, trailing line
  // whitespace goes, duplicate system prompts drop; fenced code stays intact.
  let safeCleanupEnabled = $state(false)


  let headroomEnabled = $state(false)
  let headroomAutostart = $state(false)


  let ponytailEnabled = $state(false)
  let ponytailLevel = $state('full')
  let adhdEnabled = $state(false)
  let adhdLevel = $state('full')
  // A user-authored system prompt, separate from the built-in style savers:
  // house style, language, a coding convention. Prefix is the first thing the
  // model reads; suffix is its last word, which is what survives a turn of
  // untrusted content.
  let systemPromptEnabled = $state(false)
  let reaAllowEnabled = $state(false)
  let systemPromptPrefix = $state('')
  let systemPromptSuffix = $state('')
  let semanticCacheEnabled = $state(false)
  // Exact-match response cache: its own switch, reachable without the
  // semantic one — identical requests replay without a provider call.
  let promptCacheEnabled = $state(false)
  let semanticCacheTTL = $state('1440')
  let semanticCacheMaxEntries = $state('1000')

  // Collapsible Card States (Compact by default)
  let ponytailExpanded = $state(false)
  let adhdExpanded = $state(false)
  let showRecommendedGuide = $state(false)
  let recommendedApplied = $state(false)

  async function applyRecommendedPreset() {
    adhdEnabled = false
    adhdLevel = 'full'
    ponytailEnabled = false
    headroomEnabled = false
    headroomAutostart = false

    await patchSetting({
      rtkEnabled: true,
      cavemanEnabled: true,
      cavemanLevel: 'full',
      adhdEnabled: false,
      adhdLevel: 'full',
      ponytailEnabled: false,
      headroomEnabled: false,
      headroomAutostart: false,
    })

    recommendedApplied = true
    setTimeout(() => {
      recommendedApplied = false
    }, 3000)
  }




  const PONYTAIL_LEVELS = [
    { id: 'lite', label: 'Lite', desc: 'Build asked, name lazier option' },
    { id: 'full', label: 'Full', desc: 'Ladder enforced: stdlib/native first' },
    { id: 'ultra', label: 'Ultra', desc: 'YAGNI extremist, deletion first' },
  ]

  const ADHD_LEVELS = [
    { id: 'full', label: 'Full', desc: '10 Rules' },
    { id: 'lite', label: 'Lite', desc: 'Compact' },
  ]



  // Sync props from settings
  $effect(() => {
    if (settings) {
      if (typeof settings.toolDedupEnabled === 'boolean') toolDedupEnabled = settings.toolDedupEnabled
      if (typeof settings.compactEnabled === 'boolean') compactEnabled = settings.compactEnabled
      if (typeof settings.safeCleanupEnabled === 'boolean') safeCleanupEnabled = settings.safeCleanupEnabled

      if (typeof settings.headroomEnabled === 'boolean') headroomEnabled = settings.headroomEnabled
      if (typeof settings.headroomAutostart === 'boolean') headroomAutostart = settings.headroomAutostart


      if (typeof settings.ponytailEnabled === 'boolean') ponytailEnabled = settings.ponytailEnabled
      if (typeof settings.ponytailLevel === 'string' && settings.ponytailLevel) ponytailLevel = settings.ponytailLevel
      if (typeof settings.adhdEnabled === 'boolean') adhdEnabled = settings.adhdEnabled
      if (typeof settings.adhdLevel === 'string' && settings.adhdLevel) adhdLevel = settings.adhdLevel
      if (typeof settings.systemPromptEnabled === 'boolean') systemPromptEnabled = settings.systemPromptEnabled
      if (typeof settings.reaAllowEnabled === 'boolean') reaAllowEnabled = settings.reaAllowEnabled
      if (typeof settings.systemPromptPrefix === 'string') systemPromptPrefix = settings.systemPromptPrefix
      if (typeof settings.systemPromptSuffix === 'string') systemPromptSuffix = settings.systemPromptSuffix
      if (typeof settings.semanticCacheEnabled === 'boolean') semanticCacheEnabled = settings.semanticCacheEnabled
      if (typeof settings.promptCacheEnabled === 'boolean') promptCacheEnabled = settings.promptCacheEnabled
      if (typeof settings.semanticCacheTTL === 'number' && settings.semanticCacheTTL > 0) semanticCacheTTL = String(settings.semanticCacheTTL)
      if (typeof settings.semanticCacheMaxEntries === 'number' && settings.semanticCacheMaxEntries > 0) semanticCacheMaxEntries = String(settings.semanticCacheMaxEntries)
    }
  })


  async function patchSetting(patch: Partial<Settings>) {
    try {
      await api.updateSettings(patch)
      onRefresh?.()
    } catch (error) {
      console.log('Error updating setting:', error)
    }
  }


  async function handleToggleToolDedup(value: boolean) {
    toolDedupEnabled = value
    await patchSetting({ toolDedupEnabled: value })
  }

  async function handleToggleCompact(value: boolean) {
    compactEnabled = value
    await patchSetting({ compactEnabled: value })
  }

  async function handleToggleSafeCleanup(value: boolean) {
    safeCleanupEnabled = value
    await patchSetting({ safeCleanupEnabled: value })
  }

  async function handleTogglePromptCache(value: boolean) {
    promptCacheEnabled = value
    await patchSetting({ promptCacheEnabled: value })
  }



  function handleTogglePonytail(value: boolean) {
    ponytailEnabled = value
    patchSetting({ ponytailEnabled: value })
  }

  function handleSelectPonytailLevel(levelId: string) {
    ponytailLevel = levelId
    patchSetting({ ponytailLevel: levelId })
  }

  function handleToggleADHD(value: boolean) {
    adhdEnabled = value
    patchSetting({ adhdEnabled: value })
  }

  function handleSelectADHDLevel(levelId: string) {
    adhdLevel = levelId
    patchSetting({ adhdLevel: levelId })
  }

  function handleToggleSystemPrompt(value: boolean) {
    systemPromptEnabled = value
    patchSetting({ systemPromptEnabled: value })
  }

  function handleToggleReaAllow(value: boolean) {
    reaAllowEnabled = value
    patchSetting({ reaAllowEnabled: value })
  }

  function saveSystemPrompt() {
    patchSetting({
      systemPromptPrefix,
      systemPromptSuffix,
    })
  }


  onMount(async () => {

    try {
      const data = await api.getSettings()
      if (data) {
        headroomEnabled = !!data.headroomEnabled
        headroomAutostart = data.headroomAutostart === true


        ponytailEnabled = !!data.ponytailEnabled
        ponytailLevel = data.ponytailLevel || 'full'
        adhdEnabled = !!data.adhdEnabled
        adhdLevel = data.adhdLevel || 'full'
      }
    } catch {}


  })
</script>

<div class="space-y-6 p-6">
  <!-- Optimal Configuration & Synergy Guide -->
  <div class="rounded-xl border border-primary/25 bg-gradient-to-r from-primary/5 via-surface-2 to-surface-2 p-4 text-text-main shadow-sm">
    <div class="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4">
      <div class="flex items-center gap-3 min-w-0">
        <span class="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-primary/15 text-primary">
          <span class="material-symbols-outlined text-xl">recommend</span>
        </span>
        <div class="min-w-0">
          <h3 class="text-sm font-semibold flex flex-wrap items-center gap-x-2 gap-y-1">
            Optimal Setup: The Developer Stack
            <span class="text-[10px] font-mono px-2 py-0.5 rounded-full bg-primary/10 text-primary border border-primary/20">
              Recommended Synergy
            </span>
          </h3>
          <p class="text-xs text-text-muted">
            Combine RTK + Caveman + ADHD for maximum token efficiency and crisp coding responses.
          </p>
        </div>
      </div>
      <div class="flex flex-wrap items-center gap-2 shrink-0">
        <button
          type="button"
          class="inline-flex items-center gap-1.5 px-3 py-2 sm:py-1.5 text-xs font-medium rounded-lg bg-primary text-white hover:bg-primary/90 transition-colors cursor-pointer shadow-sm disabled:opacity-50"
          onclick={applyRecommendedPreset}
        >
          <span class="material-symbols-outlined text-sm">
            {recommendedApplied ? 'check' : 'auto_fix_high'}
          </span>
          {recommendedApplied ? 'Applied!' : 'Apply Recommended'}
        </button>
        <button
          type="button"
          class="inline-flex items-center justify-center h-9 w-9 shrink-0 rounded-lg text-text-muted hover:text-text-main hover:bg-surface-3 transition-colors cursor-pointer"
          onclick={() => showRecommendedGuide = !showRecommendedGuide}
          aria-label="Toggle details"
        >
          <span class="material-symbols-outlined text-lg transition-transform {showRecommendedGuide ? 'rotate-180' : ''}">
            expand_more
          </span>
        </button>
      </div>
    </div>

    {#if showRecommendedGuide}
      <div class="mt-4 pt-4 border-t border-border/60 text-xs text-text-muted space-y-3">
        <p class="text-text-secondary leading-relaxed">
          While you are free to customize and experiment with any combination, these modules are designed to work together at different stages of the request lifecycle:
        </p>

        <div class="grid grid-cols-1 md:grid-cols-3 gap-3">
          <div class="p-3 rounded-lg bg-surface-1 border border-border/50">
            <div class="flex items-center gap-1.5 font-semibold text-text-main mb-1">
              <span class="material-symbols-outlined text-sm text-primary">terminal</span>
              1. RTK (Terminal Output)
            </div>
            <p class="text-[11px] leading-relaxed">
              Compresses raw bash logs, git diffs, package manager output, and compiler errors before they enter the prompt (saves 60–90% input tokens).
            </p>
          </div>

          <div class="p-3 rounded-lg bg-surface-1 border border-border/50">
            <div class="flex items-center gap-1.5 font-semibold text-text-main mb-1">
              <span class="material-symbols-outlined text-sm text-secondary">compress</span>
              2. Caveman (Linguistic Economy)
            </div>
            <p class="text-[11px] leading-relaxed">
              Instructs the model to discard polite filler, pleasantries, and redundant framing, reducing output token bloat. Includes Auto-Clarity bypass for safety.
            </p>
          </div>

          <div class="p-3 rounded-lg bg-surface-1 border border-border/50">
            <div class="flex items-center gap-1.5 font-semibold text-text-main mb-1">
              <span class="material-symbols-outlined text-sm text-success">format_list_numbered</span>
              3. ADHD (Action-First Format)
            </div>
            <p class="text-[11px] leading-relaxed">
              Enforces structured action steps, numbered workflows under 2 minutes, and zero conversational fluff. Perfect pair with Caveman for coding.
            </p>
          </div>
        </div>

        <div class="p-2.5 rounded-lg bg-surface-3/50 text-[11px] flex items-start gap-2">
          <span class="material-symbols-outlined text-sm text-warning shrink-0 mt-0.5">info</span>
          <div>
            <strong class="text-text-main">Cache-Friendly Tip:</strong> Keep <code class="px-1 py-0.5 rounded bg-surface-2 font-mono">Headroom</code> and dynamic input rewriting disabled when using modern LLMs (Claude 3.5+, Gemini 1.5/2.0) to preserve upstream 90% prompt caching discounts. Keep <code class="px-1 py-0.5 rounded bg-surface-2 font-mono">Ponytail</code> off for serious programming sessions.
          </div>
        </div>
      </div>
    {/if}
  </div>

  <Card id="rtk">
    <!-- Three stages, each labelled: tool output is rewritten before it enters
         the model's context; context & prompt savers shape the conversation
         itself; caching answers without calling a provider at all. -->
    <div class="flex items-center gap-2 pb-1">
      <span class="material-symbols-outlined text-sm text-primary">terminal</span>
      <span class="text-[11px] font-semibold uppercase tracking-wider text-text-muted"
        >Tool output</span
      >
      <span class="h-px flex-1 bg-border"></span>
    </div>

    <TokenSaverRtk {settings} {onRefresh} />

    <!-- 1b. Deduplicate repeated tool output -->
    <div class="flex items-center justify-between py-4 border-t border-border gap-4 flex-wrap">
      <div class="min-w-0 flex-1">
        <div class="flex items-center gap-2 flex-wrap">
          <p class="font-medium">
            Deduplicate repeated tool output{' '}
            <a
              href="https://github.com/lw-xiong"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (lw-xiong)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {toolDedupEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {toolDedupEnabled ? 'Active' : 'Disabled'}
          </span>
        </div>
        <p class="text-sm text-text-muted mt-1">
          A tool result identical to an earlier one in the same conversation is replaced by a short reference to it — re-sent history stops being billed twice
        </p>
      </div>
      <Toggle
        checked={toolDedupEnabled}
        label="Deduplicate repeated tool output"
        onChange={() => handleToggleToolDedup(!toolDedupEnabled)}
      />
    </div>

    <!-- 1c. Compact aged tool output by model budget -->
    <div class="flex items-center justify-between py-4 border-t border-border gap-4 flex-wrap">
      <div class="min-w-0 flex-1">
        <div class="flex items-center gap-2 flex-wrap">
          <p class="font-medium">
            Compact aged tool output{' '}
            <a
              href="https://github.com/lw-xiong"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (lw-xiong)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {compactEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {compactEnabled ? 'Active' : 'Disabled'}
          </span>
        </div>
        <p class="text-sm text-text-muted mt-1">
          Once a conversation outgrows the serving model's context budget, tool outputs behind the protected head and tail fold into short head/tail stubs — long agent histories stop growing without bound. The system prompt, the first request and the most recent turns are never folded
        </p>
      </div>
      <Toggle
        checked={compactEnabled}
        label="Compact aged tool output"
        onChange={() => handleToggleCompact(!compactEnabled)}
      />
    </div>

    <!-- 1d. Safe deterministic cleanup -->
    <div class="flex items-center justify-between py-4 border-t border-border gap-4 flex-wrap">
      <div class="min-w-0 flex-1">
        <div class="flex items-center gap-2 flex-wrap">
          <p class="font-medium">
            Safe whitespace cleanup{' '}
            <a
              href="https://github.com/lw-xiong"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (lw-xiong)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {safeCleanupEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {safeCleanupEnabled ? 'Active' : 'Disabled'}
          </span>
        </div>
        <p class="text-sm text-text-muted mt-1">
          Merges runs of blank lines and strips trailing line whitespace — fenced code blocks stay byte-identical — and drops a later system message that repeats an earlier one. Lossless formatting cleanup, so provider prompt caches still hit
        </p>
      </div>
      <Toggle
        checked={safeCleanupEnabled}
        label="Safe whitespace cleanup"
        onChange={() => handleToggleSafeCleanup(!safeCleanupEnabled)}
      />
    </div>

    <!-- Context & prompt -->
    <div class="flex items-center gap-2 pt-4 pb-1">
      <span class="material-symbols-outlined text-sm text-primary">compress</span>
      <span class="text-[11px] font-semibold uppercase tracking-wider text-text-muted"
        >Context & prompt</span
      >
      <span class="h-px flex-1 bg-border"></span>
    </div>

<TokenSaverHeadroom
  {settings}
  bind:headroomEnabled
  bind:headroomAutostart
  {patchSetting}
/>

    <TokenSaverCaveman {settings} {onRefresh} />

    <!-- 4. Lazy senior dev (Ponytail) -->
    <div class="pt-4 mt-4 border-t border-border">
      <div class="flex items-center justify-between gap-4">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <p class="font-medium">
            Lazy senior dev{' '}
            <a
              href="https://github.com/DietrichGebert/ponytail"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (Ponytail)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {ponytailEnabled ? `bg-success/15 text-success` : 'bg-surface-3 text-text-muted'}">
            {ponytailEnabled ? `Active (${ponytailLevel})` : 'Disabled'}
          </span>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          {#if ponytailEnabled}
            <button
              type="button"
              onclick={() => (ponytailExpanded = !ponytailExpanded)}
              class="tap-target p-1.5 -m-1 rounded text-text-muted hover:text-text-main cursor-pointer transition-colors"
              title={ponytailExpanded ? 'Hide settings' : 'Configure'}
              aria-label={ponytailExpanded ? 'Hide Ponytail settings' : 'Configure Ponytail'}
              aria-expanded={ponytailExpanded}
            >
              <span class="material-symbols-outlined text-base transition-transform {ponytailExpanded ? 'rotate-180' : ''}">
                expand_more
              </span>
            </button>
          {/if}
          <Toggle
            checked={ponytailEnabled}
            onChange={() => handleTogglePonytail(!ponytailEnabled)}
          />
        </div>
      </div>
      <p class="text-sm text-text-muted mt-1">
        Bias the model toward minimal code: YAGNI, reuse stdlib, deletion over addition
      </p>
    </div>

    {#if ponytailEnabled && ponytailExpanded}
      <div class="py-3 px-4 rounded-lg bg-surface-2/40 border border-border mt-3 space-y-2">
        <div class="flex items-center justify-between flex-wrap gap-2">
          <span class="text-xs font-medium text-text-muted">Ponytail Strategy:</span>
          <div class="flex items-center gap-1.5 flex-wrap">
            {#each PONYTAIL_LEVELS as lvl (lvl.id)}
              <button
                type="button"
                onclick={() => handleSelectPonytailLevel(lvl.id)}
                class="px-3 py-1.5 rounded text-xs font-medium border transition-colors cursor-pointer {ponytailLevel === lvl.id
                  ? 'bg-primary text-white border-primary shadow-sm'
                  : 'bg-surface-2 border-border text-text-muted hover:bg-surface-3'}"
                title={lvl.desc}
              >
                {lvl.label}
              </button>
            {/each}
          </div>
        </div>
        <p class="text-xs text-primary">
          {PONYTAIL_LEVELS.find((lvl) => lvl.id === ponytailLevel)?.desc || ''}
        </p>
      </div>
    {/if}

    <!-- 5. Action-first output (I have ADHD) -->
    <div class="pt-4 mt-4 border-t border-border">
      <div class="flex items-center justify-between gap-4">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <p class="font-medium">
            I have ADHD{' '}
            <a
              href="https://github.com/ayghri/i-have-adhd"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (Action-First)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {adhdEnabled ? `bg-success/15 text-success` : 'bg-surface-3 text-text-muted'}">
            {adhdEnabled ? `Active (${adhdLevel})` : 'Disabled'}
          </span>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          {#if adhdEnabled}
            <button
              type="button"
              onclick={() => (adhdExpanded = !adhdExpanded)}
              class="tap-target p-1.5 -m-1 rounded text-text-muted hover:text-text-main cursor-pointer transition-colors"
              title={adhdExpanded ? 'Hide settings' : 'Configure'}
              aria-label={adhdExpanded ? 'Hide ADHD settings' : 'Configure ADHD'}
              aria-expanded={adhdExpanded}
            >
              <span class="material-symbols-outlined text-base transition-transform {adhdExpanded ? 'rotate-180' : ''}">
                expand_more
              </span>
            </button>
          {/if}
          <Toggle
            checked={adhdEnabled}
            onChange={() => handleToggleADHD(!adhdEnabled)}
          />
        </div>
      </div>
      <p class="text-sm text-text-muted mt-1">
        Action-first output style: lead with command/code, numbered bounded steps, one concrete next step under 2 mins, no fluff/preamble.
      </p>
    </div>

    {#if adhdEnabled && adhdExpanded}
      <div class="py-3 px-4 rounded-lg bg-surface-2/40 border border-border mt-3 space-y-2">
        <div class="flex items-center justify-between flex-wrap gap-2">
          <span class="text-xs font-medium text-text-muted">ADHD Style Intensity:</span>
          <div class="flex items-center gap-1.5 flex-wrap">
            {#each ADHD_LEVELS as lvl (lvl.id)}
              <button
                type="button"
                onclick={() => handleSelectADHDLevel(lvl.id)}
                class="px-3 py-1.5 rounded text-xs font-medium border transition-colors cursor-pointer {adhdLevel === lvl.id
                  ? 'bg-primary text-white border-primary shadow-sm'
                  : 'bg-surface-2 border-border text-text-muted hover:bg-surface-3'}"
                title={lvl.desc}
              >
                {lvl.label}
              </button>
            {/each}
          </div>
        </div>
        <p class="text-xs text-primary">
          {ADHD_LEVELS.find((lvl) => lvl.id === adhdLevel)?.desc || ''}
        </p>
      </div>
    {/if}

    <!-- 6. Custom system prompt -->
    <div class="pt-4 mt-4 border-t border-border">
      <div class="flex items-center justify-between gap-4">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <p class="font-medium">Custom system prompt</p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {systemPromptEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {systemPromptEnabled ? 'Active' : 'Disabled'}
          </span>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          <Toggle
            checked={systemPromptEnabled}
            onChange={() => handleToggleSystemPrompt(!systemPromptEnabled)}
          />
        </div>
      </div>
      <p class="text-sm text-text-muted mt-1">
        Inject your own instruction into every request. The prefix leads the system prompt; the suffix lands after it, where
        it survives a turn of untrusted content.
      </p>
    </div>

    {#if systemPromptEnabled}
      <div class="py-3 px-4 rounded-lg bg-surface-2/40 border border-border mt-3 space-y-3">
        <div class="space-y-1">
          <label class="text-xs font-medium text-text-muted" for="system-prompt-prefix">Prefix</label>
          <textarea
            id="system-prompt-prefix"
            bind:value={systemPromptPrefix}
            rows="2"
            placeholder="House style, language, conventions — read before anything else"
            class="w-full px-3 py-2 rounded-lg bg-surface-1 border border-border text-sm font-mono resize-y focus:outline-none focus:ring-2 focus:ring-primary/40"
          ></textarea>
        </div>
        <div class="space-y-1">
          <label class="text-xs font-medium text-text-muted" for="system-prompt-suffix">Suffix</label>
          <textarea
            id="system-prompt-suffix"
            bind:value={systemPromptSuffix}
            rows="2"
            placeholder="Last word the model reads — e.g. always answer in Vietnamese"
            class="w-full px-3 py-2 rounded-lg bg-surface-1 border border-border text-sm font-mono resize-y focus:outline-none focus:ring-2 focus:ring-primary/40"
          ></textarea>
        </div>
        <div class="flex items-center justify-between gap-2 flex-wrap">
          <p class="text-xs text-text-muted">Applied to chat, Responses and Claude requests alike.</p>
          <button
            type="button"
            onclick={saveSystemPrompt}
            class="px-3 py-1.5 rounded text-xs font-medium bg-primary text-white hover:opacity-90 transition-opacity cursor-pointer"
          >
            Save prompt
          </button>
        </div>
      </div>
    {/if}

    <!-- REA allow toggle -->
    <div class="flex items-center justify-between pt-4 mt-4 border-t border-border gap-4 flex-wrap">
      <div class="min-w-0 flex-1">
        <p class="font-medium">
          REA allow{' '}
          <a
            href="https://github.com/morluto/rea"
            target="_blank"
            rel="noreferrer"
            class="text-xs font-normal text-primary underline hover:opacity-80"
          >
            morluto/rea
          </a>
        </p>
        <p class="text-sm text-text-muted">
          Replaces the built-in security-policy paragraphs with REA reverse-engineering guidance and injects it into requests that carry none
        </p>
      </div>
      <Toggle
        checked={reaAllowEnabled}
        onChange={() => handleToggleReaAllow(!reaAllowEnabled)}
      />
    </div>

    <!-- Caching -->
    <div class="flex items-center gap-2 pt-4 pb-1">
      <span class="material-symbols-outlined text-sm text-primary">cached</span>
      <span class="text-[11px] font-semibold uppercase tracking-wider text-text-muted"
        >Caching</span
      >
      <span class="h-px flex-1 bg-border"></span>
    </div>

    <!-- Prompt & Response Cache -->
    <div class="flex items-center justify-between pt-4 mt-4 border-t border-border gap-4 flex-wrap">
      <div class="min-w-0 flex-1">
        <div class="flex items-center gap-2 flex-wrap">
          <p class="font-medium">
            Prompt / Response Cache{' '}
            <a
              href="https://github.com/lw-xiong"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (lw-xiong)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded bg-primary/10 text-primary font-medium">
            100% token savings
          </span>
        </div>
        <p class="text-xs text-text-muted mt-1">
          Exact-match prompt & response cache. Skips upstream calls completely on cache hit, eliminating 100% latency and tokens.
        </p>
      </div>

      <div class="flex items-center gap-2 shrink-0">
        <Toggle
          checked={promptCacheEnabled}
          label="Prompt / Response Cache"
          onChange={() => handleTogglePromptCache(!promptCacheEnabled)}
        />
      </div>
    </div>

    <!-- 7b. Semantic cache -->
    <div class="flex items-center justify-between pt-4 border-t border-border gap-4 flex-wrap">
      <div class="min-w-0 flex-1">
        <div class="flex items-center gap-2 flex-wrap">
          <p class="font-medium">
            Semantic cache
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {semanticCacheEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {semanticCacheEnabled ? 'Active' : 'Disabled'}
          </span>
        </div>
        <p class="text-xs text-text-muted mt-1">
          Answers a request that is close enough to an earlier one, not just byte-identical. Stronger savings, and the one layer that can answer a question the client did not literally ask — keep it on only where that is acceptable.
        </p>
      </div>

      <div class="flex items-center gap-2 shrink-0">
        <Toggle
          checked={semanticCacheEnabled}
          label="Semantic cache"
          onChange={() => {
            semanticCacheEnabled = !semanticCacheEnabled
            patchSetting({ semanticCacheEnabled })
          }}
        />
      </div>
    </div>

    {#if semanticCacheEnabled || promptCacheEnabled}
      <div class="mt-3 p-3 rounded-lg bg-surface-2 border border-border/50 space-y-3">
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
          <div>
            <label for="cache-ttl" class="text-text-muted block mb-1">Cache TTL (minutes)</label>
            <input
              id="cache-ttl"
              type="number"
              bind:value={semanticCacheTTL}
              onchange={() => patchSetting({ semanticCacheTTL: parseInt(semanticCacheTTL, 10) || 1440 })}
              placeholder="1440"
              class="w-full bg-surface-2 border border-border rounded px-3 py-1.5 text-xs text-text-main focus:outline-none focus:border-primary"
            />
          </div>
          <div>
            <label for="cache-max-entries" class="text-text-muted block mb-1">Max Entries (Capacity)</label>
            <input
              id="cache-max-entries"
              type="number"
              bind:value={semanticCacheMaxEntries}
              onchange={() => patchSetting({ semanticCacheMaxEntries: parseInt(semanticCacheMaxEntries, 10) || 1000 })}
              placeholder="1000"
              class="w-full bg-surface-2 border border-border rounded px-3 py-1.5 text-xs text-text-main focus:outline-none focus:border-primary"
            />
          </div>
        </div>
      </div>
    {/if}
  </Card>
</div>

