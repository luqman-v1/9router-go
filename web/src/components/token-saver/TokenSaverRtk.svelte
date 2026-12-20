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

  const DEFAULT_RTK_CATEGORIES: Record<string, boolean> = {
    git: true,
    build: true,
    test: true,
    package: true,
    docker: true,
    system: true,
  }

  // State
  let rtkEnabled = $state(true)
  let rtkMode = $state<'simple' | 'advance'>('simple')
  let rtkIntensity = $state<'minimal' | 'standard' | 'aggressive'>('standard')
  let rtkMaxLines = $state(100)
  let rtkMaxChars = $state(8000)
  let rtkDeduplicate = $state(true)
  let rtkCategories = $state<Record<string, boolean>>({ ...DEFAULT_RTK_CATEGORIES })
  let rtkFilters = $state<Record<string, boolean>>({})
  let rtkFiltersList = $state<
    Array<{
      id: string
      label: string
      category: string
      description: string
      priority: number
      enabled: boolean
    }>
  >([])
  let rtkFiltersLoading = $state(false)
  let rtkRawRetention = $state<'never' | 'failures' | 'always'>('never')

  // RTK Test Bench State
  let rtkTestInput = $state('')
  let rtkTestLoading = $state(false)
  let rtkTestResult = $state<{
    originalTokens: number
    compressedTokens: number
    savedTokens: number
    savedPct: number
    text: string
    detectedCategory: string
    techniquesUsed: string[]
  } | null>(null)

  let rtkExpanded = $state(false)

  // Collapsible Filter Categories in RTK Advance mode
  let expandedFilterCategories = $state<Record<string, boolean>>({
    git: true,
    build: false,
    test: false,
    package: false,
    docker: false,
    system: false,
  })

  // Sync props from settings
  $effect(() => {
    if (settings) {
      if (typeof settings.rtkEnabled === 'boolean') rtkEnabled = settings.rtkEnabled
      if (settings.rtkMode === 'simple' || settings.rtkMode === 'advance') rtkMode = settings.rtkMode
      if (settings.rtkIntensity === 'minimal' || settings.rtkIntensity === 'standard' || settings.rtkIntensity === 'aggressive') rtkIntensity = settings.rtkIntensity
      if (typeof settings.rtkMaxLines === 'number' && settings.rtkMaxLines > 0) rtkMaxLines = settings.rtkMaxLines
      if (typeof settings.rtkMaxChars === 'number' && settings.rtkMaxChars > 0) rtkMaxChars = settings.rtkMaxChars
      if (typeof settings.rtkDeduplicate === 'boolean') rtkDeduplicate = settings.rtkDeduplicate
      if (settings.rtkCategories && typeof settings.rtkCategories === 'object') rtkCategories = { ...DEFAULT_RTK_CATEGORIES, ...settings.rtkCategories }
      if (settings.rtkFilters && typeof settings.rtkFilters === 'object') rtkFilters = { ...settings.rtkFilters }
      if (settings.rtkRawRetention === 'never' || settings.rtkRawRetention === 'failures' || settings.rtkRawRetention === 'always') rtkRawRetention = settings.rtkRawRetention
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

  async function handleToggleRTK(value: boolean) {
    rtkEnabled = value
    await patchSetting({ rtkEnabled: value })
  }

  function handleSetRtkMode(mode: 'simple' | 'advance') {
    rtkMode = mode
    patchSetting({ rtkMode: mode })
  }

  function handleSelectRtkIntensity(intensity: 'minimal' | 'standard' | 'aggressive') {
    rtkIntensity = intensity
    if (intensity === 'minimal') {
      rtkMaxLines = 200
      rtkMaxChars = 16000
    } else if (intensity === 'aggressive') {
      rtkMaxLines = 50
      rtkMaxChars = 4000
    } else {
      rtkMaxLines = 100
      rtkMaxChars = 8000
    }
    patchSetting({ rtkIntensity: intensity, rtkMaxLines, rtkMaxChars })
  }

  function handleRtkLimitsChange() {
    patchSetting({ rtkMaxLines, rtkMaxChars })
  }

  function handleToggleRtkDeduplicate(value: boolean) {
    rtkDeduplicate = value
    patchSetting({ rtkDeduplicate: value })
  }

  function handleToggleRtkCategory(cat: string) {
    const next = { ...rtkCategories, [cat]: !(rtkCategories[cat] !== false) }
    rtkCategories = next
    patchSetting({ rtkCategories: next })
  }

  function handleToggleIndividualFilter(filterId: string, currentCategory: string) {
    // If filterId is explicitly set, toggle it; otherwise it inherited from category
    const currentEnabled = rtkFilters[filterId] !== undefined
      ? rtkFilters[filterId]
      : (rtkCategories[currentCategory] !== false)
    const nextVal = !currentEnabled
    const nextFilters = { ...rtkFilters, [filterId]: nextVal }
    rtkFilters = nextFilters
    patchSetting({ rtkFilters: nextFilters })
  }

  function toggleFilterCategoryExpand(catKey: string) {
    expandedFilterCategories = {
      ...expandedFilterCategories,
      [catKey]: !expandedFilterCategories[catKey]
    }
  }

  function handleSelectRtkRetention(retention: 'never' | 'failures' | 'always') {
    rtkRawRetention = retention
    patchSetting({ rtkRawRetention: retention })
  }

  function handleSetRtkPreset(type: 'git' | 'test' | 'docker') {
    if (type === 'git') {
      rtkTestInput = `diff --git a/internal/tokensaver/rtk.go b/internal/tokensaver/rtk.go
index 89abcde..1234567 100644
--- a/internal/tokensaver/rtk.go
+++ b/internal/tokensaver/rtk.go
@@ -10,6 +10,12 @@
 func CompressText(s string) string {
-    return s
+    return CompressTextWithConfig(s, DefaultRTKConfig())
 }
@@ -40,6 +46,15 @@
+func DeduplicateLines(s string) (string, bool) {
+    // line collapse logic
+}`
    } else if (type === 'test') {
      rtkTestInput = `PASS src/components/TokenSaverView.test.ts
  ● Token Saver Settings
    ✓ should render simple and advance tabs (12 ms)
    ✓ should update intensity (8 ms)
FAIL src/api/client.test.ts
  ● API Client testRtk
    Expected status 200, received 500
    at Object.<anonymous> (src/api/client.test.ts:42:18)
    at runMicrotasks (<anonymous>)
    at processTicksAndRejections (node:internal/process/task_queues:95:5)
    at runNextTicks (node:internal/process/task_queues:64:3)
Test Suites: 1 failed, 1 passed, 2 total
Tests: 1 failed, 2 passed, 3 total
Snapshots: 0 total
Time: 2.456 s`
    } else if (type === 'docker') {
      rtkTestInput = `CONTAINER ID   IMAGE          COMMAND                  CREATED         STATUS         PORTS                    NAMES
a1b2c3d4e5f6   postgres:16    "docker-entrypoint.s…"   2 hours ago     Up 2 hours     0.0.0.0:5432->5432/tcp   db-primary
f6e5d4c3b2a1   redis:7-alpine "docker-entrypoint.s…"   2 hours ago     Up 2 hours     0.0.0.0:6379->6379/tcp   cache-redis
1234567890ab   nginx:alpine   "/docker-entrypoint.…"   2 hours ago     Up 2 hours     0.0.0.0:80->80/tcp       web-proxy`
    }
  }

  async function handleRunRtkTest() {
    if (!rtkTestInput.trim()) return
    rtkTestLoading = true
    try {
      const res = await api.testRtk({
        text: rtkTestInput,
        config: {
          mode: rtkMode,
          intensity: rtkIntensity,
          maxLines: rtkMaxLines,
          maxChars: rtkMaxChars,
          deduplicate: rtkDeduplicate,
          categories: rtkCategories,
          rawRetention: rtkRawRetention,
        },
      })
      rtkTestResult = res
    } catch (e: any) {
      console.error('Failed to run RTK test', e)
    } finally {
      rtkTestLoading = false
    }
  }


  onMount(async () => {
    try {
      const data = await api.getSettings()
      if (data) {
        rtkEnabled = data.rtkEnabled !== false
        if (data.rtkMode === 'simple' || data.rtkMode === 'advance') rtkMode = data.rtkMode
        if (data.rtkIntensity === 'minimal' || data.rtkIntensity === 'standard' || data.rtkIntensity === 'aggressive') rtkIntensity = data.rtkIntensity
        if (typeof data.rtkMaxLines === 'number' && data.rtkMaxLines > 0) rtkMaxLines = data.rtkMaxLines
        if (typeof data.rtkMaxChars === 'number' && data.rtkMaxChars > 0) rtkMaxChars = data.rtkMaxChars
        if (typeof data.rtkDeduplicate === 'boolean') rtkDeduplicate = data.rtkDeduplicate
        if (data.rtkCategories && typeof data.rtkCategories === 'object') rtkCategories = { ...DEFAULT_RTK_CATEGORIES, ...data.rtkCategories }
        if (data.rtkFilters && typeof data.rtkFilters === 'object') rtkFilters = { ...data.rtkFilters }
        if (data.rtkRawRetention === 'never' || data.rtkRawRetention === 'failures' || data.rtkRawRetention === 'always') rtkRawRetention = data.rtkRawRetention
      }
    } catch {}

    try {
      rtkFiltersLoading = true
      const res = await api.getRTKFilters()
      if (res && res.filters) {
        rtkFiltersList = res.filters
      }
    } catch (e) {
      console.log('Error fetching RTK filters:', e)
    } finally {
      rtkFiltersLoading = false
    }
  })
</script>

    <!-- Compress tool output (RTK) -->
    <div class="pt-2 pb-4 border-b border-border">
      <div class="flex items-center justify-between gap-4">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <p class="font-medium">
            Compress tool output{' '}
            <a
              href="https://github.com/rtk-ai/rtk"
              target="_blank"
              rel="noreferrer"
              class="text-xs font-normal text-primary underline hover:opacity-80"
            >
              (RTK)
            </a>
          </p>
          <span class="text-xs px-2 py-0.5 rounded font-medium {rtkEnabled ? 'bg-success/15 text-success' : 'bg-surface-3 text-text-muted'}">
            {rtkEnabled ? 'Active' : 'Disabled'}
          </span>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          {#if rtkEnabled}
            <button
              type="button"
              onclick={() => (rtkExpanded = !rtkExpanded)}
              class="tap-target p-1.5 -m-1 rounded text-text-muted hover:text-text-main cursor-pointer transition-colors"
              title={rtkExpanded ? 'Hide settings' : 'Configure'}
              aria-label={rtkExpanded ? 'Hide RTK settings' : 'Configure RTK'}
              aria-expanded={rtkExpanded}
            >
              <span class="material-symbols-outlined text-base transition-transform {rtkExpanded ? 'rotate-180' : ''}">
                expand_more
              </span>
            </button>
          {/if}
          <Toggle
            checked={rtkEnabled}
            onChange={() => handleToggleRTK(!rtkEnabled)}
          />
        </div>
      </div>
      <p class="text-sm text-text-muted mt-1">
        git/grep/ls/tree/logs → 60-90% fewer input tokens ({rtkFiltersList.length || 55} OmniRoute filters)
      </p>
    </div>

    {#if rtkEnabled && rtkExpanded}
      <div class="py-4 border-b border-border space-y-4">
        <!-- Sub-tabs: Simple | Advance -->
        <div class="flex items-center justify-between flex-wrap gap-2">
          <div class="inline-flex p-1.5 sm:p-1 rounded-lg bg-surface-2 border border-border">
            <button
              type="button"
              onclick={() => handleSetRtkMode('simple')}
              class="px-3 py-1 rounded text-xs font-medium transition-colors cursor-pointer {rtkMode === 'simple'
                ? 'bg-primary text-white shadow-sm'
                : 'text-text-muted hover:text-text-main'}"
            >
              Simple
            </button>
            <button
              type="button"
              onclick={() => handleSetRtkMode('advance')}
              class="px-3 py-1 rounded text-xs font-medium transition-colors cursor-pointer {rtkMode === 'advance'
                ? 'bg-primary text-white shadow-sm'
                : 'text-text-muted hover:text-text-main'}"
            >
              Advance
            </button>
          </div>
          <span class="text-xs text-text-muted font-mono">mode: {rtkMode}</span>
        </div>

        {#if rtkMode === 'simple'}
          <!-- Simple Tab -->
          <div class="space-y-4 rounded-lg bg-surface-2/40 p-4 border border-border">
            <!-- Intensity pills -->
            <div>
              <p class="text-xs font-medium text-text-muted mb-2">Compression Intensity</p>
              <div class="flex items-center gap-2 flex-wrap">
                {#each [
                  { id: 'minimal', label: 'Minimal', desc: 'Preserve maximal context (2x lines & chars)' },
                  { id: 'standard', label: 'Standard', desc: 'Balanced token savings & context' },
                  { id: 'aggressive', label: 'Aggressive', desc: 'Maximum compression (50% lines & chars)' }
                ] as item}
                  <button
                    type="button"
                    onclick={() => handleSelectRtkIntensity(item.id as any)}
                    class="px-3 py-1.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer {rtkIntensity === item.id
                      ? 'bg-primary text-white border-primary shadow-sm'
                      : 'bg-surface-2 border-border text-text-muted hover:bg-surface-3 hover:text-text-main'}"
                    title={item.desc}
                  >
                    {item.label}
                  </button>
                {/each}
              </div>
            </div>

            <!-- Quick sliders/inputs -->
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <div class="flex flex-col gap-1.5">
                <label for="rtk-max-lines" class="text-xs font-medium text-text-muted flex justify-between">
                  <span>Max Lines per Tool Result</span>
                  <span class="font-mono text-primary">{rtkMaxLines} lines</span>
                </label>
                <input
                  id="rtk-max-lines"
                  type="range"
                  min="20"
                  max="500"
                  step="10"
                  bind:value={rtkMaxLines}
                  onchange={handleRtkLimitsChange}
                  class="accent-primary cursor-pointer w-full"
                />
              </div>

              <div class="flex flex-col gap-1.5">
                <label for="rtk-max-chars" class="text-xs font-medium text-text-muted flex justify-between">
                  <span>Max Characters</span>
                  <span class="font-mono text-primary">{rtkMaxChars} chars</span>
                </label>
                <input
                  id="rtk-max-chars"
                  type="range"
                  min="1000"
                  max="30000"
                  step="1000"
                  bind:value={rtkMaxChars}
                  onchange={handleRtkLimitsChange}
                  class="accent-primary cursor-pointer w-full"
                />
              </div>
            </div>

            <!-- Deduplication toggle -->
            <div class="flex items-center justify-between pt-2 border-t border-border/60">
              <div>
                <p class="text-xs font-medium text-text-main">Consecutive Line Deduplication</p>
                <p class="text-[11px] text-text-muted">Collapse repetitive log entries into "... (repeated N times)"</p>
              </div>
              <Toggle
                checked={rtkDeduplicate}
                onChange={() => handleToggleRtkDeduplicate(!rtkDeduplicate)}
              />
            </div>

            <!-- Enabled category badges -->
            <div class="pt-2 border-t border-border/60">
              <p class="text-xs font-medium text-text-muted mb-2">Active Category Filters</p>
              <div class="flex items-center gap-2 flex-wrap">
                {#each [
                  { id: 'git', label: 'Git (diff/log/status)' },
                  { id: 'build', label: 'Build (tsc/eslint/vite/go)' },
                  { id: 'test', label: 'Test Runners (jest/vitest/pytest)' },
                  { id: 'package', label: 'Package Managers (npm/pnpm/pip)' },
                  { id: 'docker', label: 'Docker / System (containers/ls/ps)' }
                ] as cat}
                  <span class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[11px] font-medium bg-primary/10 text-primary border border-primary/20">
                    <span class="material-symbols-outlined text-[13px]">check_circle</span>
                    {cat.label}
                  </span>
                {/each}
              </div>
            </div>
          </div>
        {:else}
          <!-- Advance Tab -->
          <div class="space-y-4 rounded-lg bg-surface-2/40 p-4 border border-border">
            <!-- Granular filter toggles by category -->
            <div class="space-y-3">
              <div class="flex items-center justify-between">
                <div>
                  <p class="text-xs font-medium text-text-main">Granular Filter Controls (55 Filters)</p>
                  <p class="text-[11px] text-text-muted">Configure active OmniRoute rules per category or toggle individual tool filters</p>
                </div>
                {#if rtkFiltersLoading}
                  <span class="text-xs text-text-muted flex items-center gap-1">
                    <span class="material-symbols-outlined text-xs animate-spin">refresh</span>
                    Loading filters...
                  </span>
                {/if}
              </div>

              {#each [
                { key: 'git', label: 'Git Commands', desc: 'git diff, status, log, branch' },
                { key: 'build', label: 'Compilers & Build', desc: 'tsc, eslint, vite, webpack, go, gradle, make, nx, turbo, ruff, biome' },
                { key: 'test', label: 'Test Runners', desc: 'jest, vitest, pytest, go test, cargo test, playwright' },
                { key: 'package', label: 'Package Managers', desc: 'npm, pnpm, pip, poetry, uv, bundle, composer' },
                { key: 'docker', label: 'Cloud & Containers', desc: 'docker, kubectl, aws, gcloud, gh, terraform, tofu, rsync, curl, wget' },
                { key: 'system', label: 'System Tools', desc: 'ls, ps, df, du, find, grep, stacktraces, json, generic' }
              ] as group}
                {@const catFilters = rtkFiltersList.filter(f => f.category === group.key)}
                {@const isCatOn = rtkCategories[group.key] !== false}
                {@const isExpanded = !!expandedFilterCategories[group.key]}

                <div class="rounded-lg border border-border bg-surface-1 overflow-hidden">
                  <!-- Category Header row -->
                  <div class="flex items-center justify-between p-2.5 bg-surface-2/40 hover:bg-surface-2 transition-colors">
                    <div class="flex items-center gap-2.5 min-w-0 flex-1">
                      <button
                        type="button"
                        onclick={() => toggleFilterCategoryExpand(group.key)}
                        class="p-0.5 rounded text-text-muted hover:text-text-main cursor-pointer"
                        title={isExpanded ? 'Collapse' : 'Expand'}
                      >
                        <span class="material-symbols-outlined text-base transition-transform {isExpanded ? 'rotate-90' : ''}">
                          chevron_right
                        </span>
                      </button>
                      <button type="button" class="min-w-0 flex-1 text-left cursor-pointer bg-transparent border-0 p-0" onclick={() => toggleFilterCategoryExpand(group.key)}>
                        <div class="flex items-center gap-2">
                          <span class="text-xs font-semibold text-text-main">{group.label}</span>
                          <span class="text-[10px] px-1.5 py-0.2 rounded-full font-mono {isCatOn ? 'bg-primary/10 text-primary' : 'bg-surface-3 text-text-muted'}">
                            {catFilters.length} filters
                          </span>
                        </div>
                        <p class="text-[10px] text-text-muted truncate">{group.desc}</p>
                      </button>
                    </div>
                    <div class="flex items-center gap-2 shrink-0 ml-2">
                      <span class="text-[11px] font-medium {isCatOn ? 'text-primary' : 'text-text-muted'}">
                        {isCatOn ? 'Enabled' : 'Disabled'}
                      </span>
                      <Toggle
                        size="sm"
                        checked={isCatOn}
                        onChange={() => handleToggleRtkCategory(group.key)}
                      />
                    </div>
                  </div>

                  <!-- Expanded individual filters list -->
                  {#if isExpanded}
                    <div class="p-3 border-t border-border/60 bg-surface-1 grid grid-cols-1 md:grid-cols-2 gap-2">
                      {#each catFilters as f (f.id)}
                        {@const isFilterOn = rtkFilters[f.id] !== undefined ? rtkFilters[f.id] : isCatOn}
                        <div class="flex items-start justify-between p-2 rounded border border-border/50 bg-surface-2/30 hover:bg-surface-2/60 transition-colors gap-2">
                          <div class="min-w-0 flex-1">
                            <div class="flex items-center gap-1.5">
                              <span class="text-xs font-medium text-text-main">{f.label}</span>
                              <span class="text-[9px] font-mono text-text-muted">({f.id})</span>
                            </div>
                            <p class="text-[10px] text-text-muted leading-tight mt-0.5">{f.description}</p>
                          </div>
                          <Toggle
                            size="sm"
                            checked={isFilterOn}
                            onChange={() => handleToggleIndividualFilter(f.id, group.key)}
                          />
                        </div>
                      {/each}
                    </div>
                  {/if}
                </div>
              {/each}
            </div>

            <!-- Raw output retention selector -->
            <div class="flex items-center justify-between flex-wrap gap-2 pt-2 border-t border-border/60">
              <div>
                <p class="text-xs font-medium text-text-main">Raw Output Retention</p>
                <p class="text-[11px] text-text-muted">Retain uncompressed raw tool execution outputs for debugging</p>
              </div>
              <div class="flex items-center gap-1.5">
                {#each [
                  { id: 'never', label: 'Never' },
                  { id: 'failures', label: 'On Failures' },
                  { id: 'always', label: 'Always' }
                ] as ret}
                  <button
                    type="button"
                    onclick={() => handleSelectRtkRetention(ret.id as any)}
                    class="px-2.5 py-1 rounded text-xs font-medium border transition-colors cursor-pointer {rtkRawRetention === ret.id
                      ? 'bg-primary text-white border-primary'
                      : 'bg-surface-1 border-border text-text-muted hover:bg-surface-2'}"
                  >
                    {ret.label}
                  </button>
                {/each}
              </div>
            </div>

            <!-- Live Test Bench -->
            <div class="pt-3 border-t border-border space-y-2">
              <div class="flex items-center justify-between flex-wrap gap-2">
                <span class="text-xs font-semibold uppercase tracking-wider text-primary flex items-center gap-1.5">
                  <span class="material-symbols-outlined text-sm">science</span>
                  Live Test Bench
                </span>
                <div class="flex items-center gap-1.5">
                  <span class="text-[11px] text-text-muted mr-1">Sample Presets:</span>
                  <button
                    type="button"
                    onclick={() => handleSetRtkPreset('git')}
                    class="px-2 py-0.5 rounded text-[11px] bg-surface-1 border border-border hover:bg-surface-2 cursor-pointer"
                  >
                    git diff
                  </button>
                  <button
                    type="button"
                    onclick={() => handleSetRtkPreset('test')}
                    class="px-2 py-0.5 rounded text-[11px] bg-surface-1 border border-border hover:bg-surface-2 cursor-pointer"
                  >
                    npm test
                  </button>
                  <button
                    type="button"
                    onclick={() => handleSetRtkPreset('docker')}
                    class="px-2 py-0.5 rounded text-[11px] bg-surface-1 border border-border hover:bg-surface-2 cursor-pointer"
                  >
                    docker logs
                  </button>
                </div>
              </div>

              <textarea
                bind:value={rtkTestInput}
                rows={4}
                placeholder="Paste sample tool output here (e.g. git diff, npm test, docker logs)..."
                class="w-full px-3 py-2 text-xs font-mono rounded bg-surface-1 border border-border focus:outline-none focus:ring-1 focus:ring-primary text-text-main"
              ></textarea>

              <div class="flex justify-end gap-2">
                {#if rtkTestInput}
                  <button
                    type="button"
                    onclick={() => { rtkTestInput = ''; rtkTestResult = null; }}
                    class="px-3 py-1.5 rounded text-xs text-text-muted hover:text-text-main cursor-pointer"
                  >
                    Clear
                  </button>
                {/if}
                <button
                  type="button"
                  onclick={handleRunRtkTest}
                  disabled={rtkTestLoading || !rtkTestInput.trim()}
                  class="px-4 py-1.5 rounded-lg text-xs font-medium bg-primary text-white hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer flex items-center gap-1.5 shadow-sm"
                >
                  {#if rtkTestLoading}
                    <span class="material-symbols-outlined text-sm animate-spin">refresh</span>
                    Compressing...
                  {:else}
                    <span class="material-symbols-outlined text-sm">compress</span>
                    Compress Output
                  {/if}
                </button>
              </div>

              {#if rtkTestResult}
                <div class="mt-3 p-3 rounded-lg bg-surface-1 border border-border space-y-3">
                  <!-- Metrics header -->
                  <div class="flex items-center justify-between flex-wrap gap-2 text-xs">
                    <div class="flex items-center gap-2">
                      <span class="px-2 py-0.5 rounded bg-primary/20 text-primary font-mono font-medium">
                        Category: {rtkTestResult.detectedCategory}
                      </span>
                      {#each rtkTestResult.techniquesUsed as tech}
                        <span class="px-2 py-0.5 rounded bg-black/10 dark:bg-white/10 text-[11px] font-mono text-text-muted">
                          {tech}
                        </span>
                      {/each}
                    </div>
                    <div class="flex items-center gap-2 font-mono text-xs">
                      <span class="text-text-muted">Orig: {rtkTestResult.originalTokens} tok</span>
                      <span>→</span>
                      <span class="text-success font-medium">Comp: {rtkTestResult.compressedTokens} tok</span>
                      <span class="px-2 py-0.5 rounded bg-success/20 text-success font-bold">
                        -{rtkTestResult.savedPct}% saved
                      </span>
                    </div>
                  </div>

                  <!-- Compressed Output Preview -->
                  <div class="relative">
                    <pre class="p-2.5 rounded bg-black/5 dark:bg-white/5 font-mono text-[11px] overflow-auto max-h-48 whitespace-pre-wrap">{rtkTestResult.text}</pre>
                    <button
                      type="button"
                      onclick={() => copyToClipboard(rtkTestResult?.text || '')}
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
