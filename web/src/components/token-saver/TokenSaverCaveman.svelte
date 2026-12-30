<script lang="ts">
  import { onMount } from 'svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import { copyToClipboard } from '../../lib/clipboard'
  import { api, type Settings } from '../../api/client'

  interface Props {
    settings?: Settings
    onRefresh?: () => void
  }

  let { settings = {}, onRefresh }: Props = $props()

  let cavemanEnabled = $state(false)
  let cavemanMode = $state<'simple' | 'advance'>('simple')
  let cavemanLevel = $state('full')
  let cavemanAutoClarity = $state(true)
  let cavemanLanguage = $state('en')
  let cavemanInputMode = $state(false)
  let cavemanPreserveKeywords = $state('')

  // Caveman Preview & Test State
  let cavemanPromptPreview = $state('')
  let cavemanPreviewLoading = $state(false)
  let cavemanTestInput = $state('')
  let cavemanTestLoading = $state(false)
  let cavemanTestResult = $state<{
    text: string
    originalTokens: number
    compressedTokens: number
    savedPct: number
  } | null>(null)
  let locale = $state('en')
  let cavemanExpanded = $state(false)

  const WENYAN_LOCALES = ['zh', 'zh-CN', 'zh-TW']
  const CAVEMAN_LEVELS = [
    { id: 'lite', label: 'Lite', desc: 'Drop filler, keep grammar' },
    { id: 'full', label: 'Full', desc: 'Drop articles, fragments OK' },
    { id: 'ultra', label: 'Ultra', desc: 'Telegraphic, max compression' },
    { id: 'wenyan-lite', label: '文 Lite', desc: 'Classical Chinese, light compression', wenyan: true },
    { id: 'wenyan', label: '文 Full', desc: 'Maximum 文言文, 80-90% reduction', wenyan: true },
    { id: 'wenyan-ultra', label: '文 Ultra', desc: 'Extreme classical compression', wenyan: true },
  ]


  let isWenyanLocale = $derived(WENYAN_LOCALES.includes(locale))
  let visibleCavemanLevels = $derived(
    isWenyanLocale ? CAVEMAN_LEVELS : CAVEMAN_LEVELS.filter((lvl) => !lvl.wenyan)
  )

  // Sync props from settings
  $effect(() => {
    if (settings) {
      if (typeof settings.cavemanEnabled === 'boolean') cavemanEnabled = settings.cavemanEnabled
      if (settings.cavemanMode === 'simple' || settings.cavemanMode === 'advance') cavemanMode = settings.cavemanMode
      if (typeof settings.cavemanLevel === 'string' && settings.cavemanLevel) cavemanLevel = settings.cavemanLevel
      if (typeof settings.cavemanAutoClarity === 'boolean') cavemanAutoClarity = settings.cavemanAutoClarity
      if (typeof settings.cavemanLanguage === 'string' && settings.cavemanLanguage) cavemanLanguage = settings.cavemanLanguage
      if (typeof settings.cavemanInputMode === 'boolean') cavemanInputMode = settings.cavemanInputMode
      if (typeof settings.cavemanPreserveKeywords === 'string') cavemanPreserveKeywords = settings.cavemanPreserveKeywords
    }
  })

  // Watch wenyan locale change
  $effect(() => {
    const current = CAVEMAN_LEVELS.find((lvl) => lvl.id === cavemanLevel)
    if (current?.wenyan && !isWenyanLocale) {
      cavemanLevel = 'ultra'
      patchSetting({ cavemanLevel: 'ultra' })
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

  function handleSetCavemanMode(mode: 'simple' | 'advance') {
    cavemanMode = mode
    patchSetting({ cavemanMode: mode })
  }

  function handleToggleCavemanAutoClarity(value: boolean) {
    cavemanAutoClarity = value
    patchSetting({ cavemanAutoClarity: value })
  }

  function handleSelectCavemanLanguage(lang: string) {
    cavemanLanguage = lang
    patchSetting({ cavemanLanguage: lang })
    loadCavemanPreview()
  }

  function handleToggleCavemanInputMode(value: boolean) {
    cavemanInputMode = value
    patchSetting({ cavemanInputMode: value })
  }

  function handleCavemanPreserveKeywordsBlur() {
    patchSetting({ cavemanPreserveKeywords })
  }

  async function loadCavemanPreview() {
    cavemanPreviewLoading = true
    try {
      const res = await api.testCaveman({
        level: cavemanLevel,
        language: cavemanLanguage,
        mode: 'preview',
        text: '',
      })
      cavemanPromptPreview = res.text
    } catch (e) {
      console.error('Failed to load caveman preview', e)
    } finally {
      cavemanPreviewLoading = false
    }
  }

  function handleSetCavemanPreset(type: 'polite' | 'troubleshoot' | 'indonesia') {
    if (type === 'polite') {
      cavemanTestInput = 'Hello, can you please help me to write a quicksort algorithm in Go? Thank you very much!'
    } else if (type === 'troubleshoot') {
      cavemanTestInput = 'Hi there, could you please help me debug this database connection timeout issue? Thanks!'
    } else if (type === 'indonesia') {
      cavemanTestInput = 'Halo, tolong bantu saya untuk membuat function validasi email di Svelte. Terima kasih!'
    }
  }

  async function handleRunCavemanTest() {
    if (!cavemanTestInput.trim()) return
    cavemanTestLoading = true
    try {
      const res = await api.testCaveman({
        text: cavemanTestInput,
        level: cavemanLevel,
        language: cavemanLanguage,
        preserveKeywords: cavemanPreserveKeywords,
      })
      cavemanTestResult = res
    } catch (e: any) {
      console.error('Failed to run Caveman test', e)
    } finally {
      cavemanTestLoading = false
    }
  }

  function handleToggleCaveman(value: boolean) {
    cavemanEnabled = value
    patchSetting({ cavemanEnabled: value })
  }

  function handleSelectCavemanLevel(levelId: string) {
    cavemanLevel = levelId
    patchSetting({ cavemanLevel: levelId })
    loadCavemanPreview()
  }

  onMount(async () => {
    try {
      const savedLocale = localStorage.getItem('9router-locale') || localStorage.getItem('locale')
      if (savedLocale) locale = savedLocale
    } catch {}

    loadCavemanPreview()
  })
</script>

    <!-- 3. Compress LLM output (Caveman) -->
    <div class="pt-4 border-t border-border">
      <div class="flex items-center justify-between gap-4">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <p class="font-medium">
            Compress LLM output{' '}
            <a
              href="https://github.com/JuliusBrussee/caveman"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (Caveman)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {cavemanEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {cavemanEnabled ? `Active (${cavemanLevel})` : 'Disabled'}
          </span>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          {#if cavemanEnabled}
            <button
              type="button"
              onclick={() => (cavemanExpanded = !cavemanExpanded)}
              class="tap-target p-1.5 -m-1 rounded text-text-muted hover:text-text-main cursor-pointer transition-colors"
              title={cavemanExpanded ? 'Hide settings' : 'Configure'}
              aria-label={cavemanExpanded ? 'Hide Caveman settings' : 'Configure Caveman'}
              aria-expanded={cavemanExpanded}
            >
              <span class="material-symbols-outlined text-base transition-transform {cavemanExpanded ? 'rotate-180' : ''}">
                expand_more
              </span>
            </button>
          {/if}
          <Toggle
            checked={cavemanEnabled}
            onChange={() => handleToggleCaveman(!cavemanEnabled)}
          />
        </div>
      </div>
      <p class="text-sm text-text-muted mt-1">
        Terse-style system prompt → ~65% fewer output tokens (up to 87%)
      </p>
    </div>

    {#if cavemanEnabled && cavemanExpanded}
      <div class="pt-2 pb-4 border-b border-border space-y-4">
        <!-- Sub-tabs: Simple | Advance -->
        <div class="flex items-center justify-between flex-wrap gap-2">
          <div class="inline-flex p-1.5 sm:p-1 rounded-lg bg-surface-2 border border-border">
            <button
              type="button"
              onclick={() => handleSetCavemanMode('simple')}
              class="px-3 py-1 rounded text-xs font-medium transition-colors cursor-pointer {cavemanMode === 'simple'
                ? 'bg-primary text-white shadow-sm'
                : 'text-text-muted hover:text-text-main'}"
            >
              Simple
            </button>
            <button
              type="button"
              onclick={() => handleSetCavemanMode('advance')}
              class="px-3 py-1 rounded text-xs font-medium transition-colors cursor-pointer {cavemanMode === 'advance'
                ? 'bg-primary text-white shadow-sm'
                : 'text-text-muted hover:text-text-main'}"
            >
              Advance
            </button>
          </div>
          <span class="text-xs text-text-muted font-mono">mode: {cavemanMode}</span>
        </div>

        {#if cavemanMode === 'simple'}
          <!-- Simple Tab -->
          <div class="space-y-4 rounded-lg bg-surface-2/40 p-4 border border-border">
            <!-- Intensity pills & Language -->
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <div>
                <p class="text-xs font-medium text-text-muted mb-2">Terseness Intensity</p>
                <div class="flex items-center gap-1.5 flex-wrap">
                  {#each visibleCavemanLevels as lvl (lvl.id)}
                    <button
                      type="button"
                      onclick={() => handleSelectCavemanLevel(lvl.id)}
                      class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer {cavemanLevel === lvl.id
                        ? 'bg-primary text-white border-primary shadow-sm'
                        : 'bg-surface-2 border-border text-text-muted hover:bg-surface-3 hover:text-text-main'}"
                      title={lvl.desc}
                    >
                      {lvl.label}
                    </button>
                  {/each}
                </div>
                <p class="text-[11px] text-primary mt-1.5">
                  {CAVEMAN_LEVELS.find((lvl) => lvl.id === cavemanLevel)?.desc || ''}
                </p>
              </div>

              <div>
                <p class="text-xs font-medium text-text-muted mb-2">System Prompt Language</p>
                <div class="flex items-center gap-2">
                  {#each [
                    { id: 'en', label: 'English' },
                    { id: 'id', label: 'Bahasa Indonesia' }
                  ] as lang}
                    <button
                      type="button"
                      onclick={() => handleSelectCavemanLanguage(lang.id)}
                      class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer {cavemanLanguage === lang.id
                        ? 'bg-primary text-white border-primary shadow-sm'
                        : 'bg-surface-2 border-border text-text-muted hover:bg-surface-3 hover:text-text-main'}"
                    >
                      {lang.label}
                    </button>
                  {/each}
                </div>
              </div>
            </div>

            <!-- Auto-Clarity Bypass toggle -->
            <div class="flex items-center justify-between pt-2 border-t border-border/60 gap-4">
              <div class="min-w-0 flex-1">
                <div class="flex items-center gap-2">
                  <p class="text-xs font-medium text-text-main">Auto-Clarity Bypass</p>
                  <span class="px-1.5 py-0.5 rounded text-[10px] font-mono bg-warning/15 text-warning">
                    Security & Detail Guard
                  </span>
                </div>
                <p class="text-[11px] text-text-muted mt-0.5">
                  Bypasses terse compression on destructive commands (`rm -rf`, `DROP TABLE`), CVE/security alerts, or when explicit detailed explanations are asked.
                </p>
              </div>
              <Toggle
                checked={cavemanAutoClarity}
                onChange={() => handleToggleCavemanAutoClarity(!cavemanAutoClarity)}
              />
            </div>

            <!-- Live Prompt Preview -->
            <div class="pt-2 border-t border-border/60 space-y-1.5">
              <div class="flex items-center justify-between">
                <span class="text-xs font-semibold text-text-muted flex items-center gap-1.5">
                  <span class="material-symbols-outlined text-sm">visibility</span>
                  Injected System Prompt Preview
                </span>
                {#if cavemanPromptPreview}
                  <button
                    type="button"
                    onclick={() => copyToClipboard(cavemanPromptPreview)}
                    class="px-2 py-0.5 rounded bg-surface-1 border border-border text-[10px] text-text-muted hover:text-text-main cursor-pointer"
                  >
                    Copy Prompt
                  </button>
                {/if}
              </div>
              {#if cavemanPreviewLoading}
                <div class="p-3 text-xs text-text-muted font-mono bg-surface-1 rounded border border-border animate-pulse">
                  Loading system prompt...
                </div>
              {:else}
                <pre class="p-2.5 rounded bg-black/5 dark:bg-white/5 font-mono text-[11px] overflow-auto max-h-36 whitespace-pre-wrap text-text-muted">{cavemanPromptPreview || 'Prompt preview unavailable'}</pre>
              {/if}
            </div>
          </div>
        {:else}
          <!-- Advance Tab -->
          <div class="space-y-4 rounded-lg bg-surface-2/40 p-4 border border-border">
            <!-- Input Message Pre-compression toggle -->
            <div class="flex items-center justify-between gap-4">
              <div class="min-w-0 flex-1">
                <p class="text-xs font-medium text-text-main">Input Message Pre-compression (User Prompts)</p>
                <p class="text-[11px] text-text-muted">
                  Strips greetings, conversational filler, and polite hedges ("Hello", "Please help me to", "Thank you") from incoming user prompts.
                </p>
              </div>
              <Toggle
                checked={cavemanInputMode}
                onChange={() => handleToggleCavemanInputMode(!cavemanInputMode)}
              />
            </div>

            <!-- Custom Protected Keywords input -->
            <div class="flex flex-col gap-1.5 pt-2 border-t border-border/60">
              <label for="caveman-keywords" class="text-xs font-medium text-text-muted">
                Custom Protected Keywords (never stripped)
              </label>
              <input
                id="caveman-keywords"
                type="text"
                bind:value={cavemanPreserveKeywords}
                onblur={handleCavemanPreserveKeywordsBlur}
                placeholder="e.g. please, thank you, exact"
                class="w-full px-3 py-1.5 rounded-lg bg-surface-1 border border-border text-xs focus:outline-none focus:ring-1 focus:ring-primary text-text-main font-mono"
              />
              <p class="text-[10px] text-text-muted">
                Comma-separated words that will be preserved intact if found in user prompts.
              </p>
            </div>

            <!-- Live Prompt Compressor Bench -->
            <div class="pt-3 border-t border-border space-y-2">
              <div class="flex items-center justify-between flex-wrap gap-2">
                <span class="text-xs font-semibold uppercase tracking-wider text-primary flex items-center gap-1.5">
                  <span class="material-symbols-outlined text-sm">compress</span>
                  Live Prompt Compressor Bench
                </span>
                <div class="flex items-center gap-1.5">
                  <span class="text-[11px] text-text-muted mr-1">Sample Presets:</span>
                  <button
                    type="button"
                    onclick={() => handleSetCavemanPreset('polite')}
                    class="px-2 py-0.5 rounded text-[11px] bg-surface-1 border border-border hover:bg-surface-2 cursor-pointer"
                  >
                    Polite Query
                  </button>
                  <button
                    type="button"
                    onclick={() => handleSetCavemanPreset('troubleshoot')}
                    class="px-2 py-0.5 rounded text-[11px] bg-surface-1 border border-border hover:bg-surface-2 cursor-pointer"
                  >
                    Troubleshooting
                  </button>
                  <button
                    type="button"
                    onclick={() => handleSetCavemanPreset('indonesia')}
                    class="px-2 py-0.5 rounded text-[11px] bg-surface-1 border border-border hover:bg-surface-2 cursor-pointer"
                  >
                    Bahasa Indonesia
                  </button>
                </div>
              </div>

              <textarea
                bind:value={cavemanTestInput}
                rows={3}
                placeholder="Type user message here to test input pre-compression (e.g. 'Hello, please help me to...')"
                class="w-full px-3 py-2 text-xs font-mono rounded bg-surface-1 border border-border focus:outline-none focus:ring-1 focus:ring-primary text-text-main"
              ></textarea>

              <div class="flex justify-end gap-2">
                {#if cavemanTestInput}
                  <button
                    type="button"
                    onclick={() => { cavemanTestInput = ''; cavemanTestResult = null; }}
                    class="px-3 py-1.5 rounded text-xs text-text-muted hover:text-text-main cursor-pointer"
                  >
                    Clear
                  </button>
                {/if}
                <button
                  type="button"
                  onclick={handleRunCavemanTest}
                  disabled={cavemanTestLoading || !cavemanTestInput.trim()}
                  class="px-4 py-1.5 rounded-lg text-xs font-medium bg-primary text-white hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer flex items-center gap-1.5 shadow-sm"
                >
                  {#if cavemanTestLoading}
                    <span class="material-symbols-outlined text-sm animate-spin">refresh</span>
                    Compressing...
                  {:else}
                    <span class="material-symbols-outlined text-sm">bolt</span>
                    Compress Prompt
                  {/if}
                </button>
              </div>

              {#if cavemanTestResult}
                <div class="mt-3 p-3 rounded-lg bg-surface-1 border border-border space-y-3">
                  <!-- Metrics header -->
                  <div class="flex items-center justify-between flex-wrap gap-2 text-xs">
                    <span class="text-xs font-medium text-text-muted">Compressed Result:</span>
                    <div class="flex items-center gap-2 font-mono text-xs">
                      <span class="text-text-muted">Orig: {cavemanTestResult.originalTokens} tok</span>
                      <span>→</span>
                      <span class="text-success font-medium">Comp: {cavemanTestResult.compressedTokens} tok</span>
                      {#if cavemanTestResult.savedPct > 0}
                        <span class="px-2 py-0.5 rounded bg-success/20 text-success font-bold">
                          -{cavemanTestResult.savedPct}% saved
                        </span>
                      {/if}
                    </div>
                  </div>

                  <!-- Compressed Text -->
                  <div class="relative">
                    <pre class="p-2.5 rounded bg-black/5 dark:bg-white/5 font-mono text-[11px] overflow-auto max-h-36 whitespace-pre-wrap">{cavemanTestResult.text}</pre>
                    <button
                      type="button"
                      onclick={() => copyToClipboard(cavemanTestResult?.text || '')}
                      class="absolute top-2 right-2 px-2 py-1 rounded bg-surface-2 border border-border text-[10px] text-text-muted hover:text-text-main cursor-pointer"
                    >
                      Copy
                    </button>
                  </div>
                </div>
              {/if}
            </div>
          </div>
        {/if}
      </div>
    {/if}
