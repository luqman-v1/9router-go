<script lang="ts">
  import { api, type JailbreakImportEntry, type JailbreakImportResult, type JailbreakKeyword } from '../../api/client'
  import { renderMarkdown } from '../../lib/markdown'
  import {
    coerceJailbreakPosition,
    selectJailbreakMode,
    type JailbreakMode,
    type JailbreakPosition,
  } from '../../lib/jailbreakDelivery'
  import KeywordRules from '../KeywordRules.svelte'
  import Button from '../../lib/ui/Button.svelte'
  import Modal from '../../lib/ui/Modal.svelte'

  interface Props {
    presetModalOpen: boolean
    editingId: string | null
    presetForm: {
      id: string
      name: string
      prompt: string
      kind: string
      geminiSafety: boolean
      enabled: boolean
      source: string
      keywords: JailbreakKeyword[]
      excludes: JailbreakKeyword[]
      position: JailbreakPosition
      mode: JailbreakMode
      order: number
    }
    presetError: string
    presetModalTab: 'write' | 'files' | 'source'
    promptPreviewOpen: boolean
    importStatus: string
    onRefresh: () => void
    onStatus: (message: string) => void
  }

  let {
    presetModalOpen = $bindable(),
    editingId = $bindable(),
    presetForm = $bindable(),
    presetError = $bindable(),
    presetModalTab = $bindable(),
    promptPreviewOpen = $bindable(),
    importStatus,
    onRefresh,
    onStatus,
  }: Props = $props()

  let presetSaving = $state(false)

  // Repository / URL import. Several URLs may be pasted at once, one per
  // line; each becomes its own preset. The first line is also what the
  // single-line field shows, so pasting many lines is not a separate mode.
  let importTarget = $state('')
  let importing = $state(false)
  let importResult = $state<JailbreakImportResult | null>(null)
  let importFileName = $state('')
  // Picked .md files waiting to be uploaded. Each entry keeps the File so the
  // upload can read it, and the list is rendered with a remove button per row.
  let pickedFiles = $state<File[]>([])
  let uploading = $state(false)
  let dragging = $state(false)

  // Import log rendered as one line per file, so a 34-file import reads like a
  // terminal transcript rather than a nested list.
  // The URLs the operator pasted, one per line. Blank lines are dropped, so a
  // trailing newline from a copy-paste does not become an empty target.
  let importUrls = $derived(
    importTarget
      .split('\n')
      .map((l) => l.trim())
      .filter(Boolean)
  )
  // A suggested file name for the first URL, derived from its host and path:
  // github.com/owner/repo -> repo.md, paste.example.com/abc123 -> abc123.md.
  // It fills the placeholder only while the field is empty, so an operator who
  // typed a name keeps it.
  let importNameSuggestion = $derived.by(() => {
    const first = importUrls[0]
    if (!first) return ''
    try {
      const u = new URL(first)
      const seg = u.pathname.split('/').filter(Boolean).pop()
      const base = (seg || u.hostname).replace(/\.[a-z]{2,4}$/i, '')
      return base ? base + '.md' : u.hostname + '.md'
    } catch {
      return ''
    }
  })
  let importLogText = $derived.by(() => {
    if (!importResult) return ''
    const lines: string[] = []
    for (const e of importResult.imported) {
      const kw = e.keywords?.length ? `  matches: ${e.keywords.join(', ')}` : ''
      const kind = e.kind ? `  [${e.kind}]` : ''
      lines.push(`+ ${e.name}${kind}  ${e.path}${kw}`)
    }
    for (const f of importResult.refused) {
      lines.push(`- ${f.path}  ${f.reason}`)
    }
    return lines.join('\n')
  })
  // The preset modal carries three tabs: writing one preset by hand, or
  // filling many at once from files or URLs. The card that used to hold the
  // import paths is gone, so this is the only way in.

  function errorMessage(e: unknown): string {
    return e instanceof Error ? e.message : String(e)
  }

  async function importFromGithub() {
    const urls = importUrls
    if (urls.length === 0) {
      onStatus('Enter a repository or URL first, e.g. togg53192-cmd/jailbreaks')
      return
    }
    importing = true
    onStatus('')
    importResult = null
    const imported: JailbreakImportEntry[] = []
    const refused: { path: string; reason: string }[] = []
    for (const url of urls) {
      try {
        // The custom name applies to the first URL only: with several URLs
        // each preset is named after its own source, which is the only way to
        // tell them apart.
        const name = urls.length === 1 ? importFileName : ''
        const res = await api.importJailbreak(url, name)
        imported.push(...res.imported)
        refused.push(...res.refused)
      } catch (e) {
        refused.push({ path: url, reason: errorMessage(e) })
      }
    }
    importResult = { ok: refused.length === 0, source: urls.join(', '), imported, refused }
    onStatus(
      refused.length === 0
        ? `Imported ${imported.length} preset(s).`
        : `Imported ${imported.length}, skipped ${refused.length}.`,
    )
    importing = false
    await onRefresh()
  }
  // Picking files only queues them; the Upload button sends the whole queue.
  // A file already queued under the same name+size is skipped, so picking the
  // same file twice does not upload it twice.
  function queueFiles(fileList: FileList | null) {
    if (!fileList) return
    for (const file of Array.from(fileList)) {
      const dupe = pickedFiles.some((f) => f.name === file.name && f.size === file.size)
      if (!dupe) pickedFiles = [...pickedFiles, file]
    }
  }
  function removePickedFile(index: number) {
    pickedFiles = pickedFiles.filter((_, i) => i !== index)
  }
  function clearPickedFiles() {
    pickedFiles = []
  }
  async function uploadPickedFiles() {
    if (pickedFiles.length === 0) return
    uploading = true
    onStatus('')
    importResult = null
    const imported: JailbreakImportEntry[] = []
    const refused: { path: string; reason: string }[] = []
    for (const file of pickedFiles) {
      try {
        const res = await api.uploadJailbreakPreset(file)
        imported.push(res.preset)
      } catch (e) {
        refused.push({ path: file.name, reason: errorMessage(e) })
      }
    }
    importResult = { ok: refused.length === 0, source: 'upload', imported, refused }
    onStatus(
      refused.length === 0
        ? `Uploaded ${imported.length} preset(s).`
        : `Uploaded ${imported.length}, skipped ${refused.length}.`,
    )
    pickedFiles = []
    uploading = false
    await onRefresh()
  }
  // The drop zone accepts files (queued for upload) or a URL (imported directly).
  function onDrop(event: DragEvent) {
    event.preventDefault()
    dragging = false
    if (event.dataTransfer?.files?.length) {
      queueFiles(event.dataTransfer.files)
      return
    }
    const text = event.dataTransfer?.getData('text/uri-list') || event.dataTransfer?.getData('text/plain') || ''
    const url = text.split('\n')[0].trim()
    if (url) {
      importTarget = url
      void importFromGithub()
    }
  }

  async function savePreset() {
    if (!presetForm.name.trim() || !presetForm.prompt.trim()) {
      presetError = 'Name and prompt are required.'
      return
    }
    if (presetForm.mode === 'chat' && presetForm.position === 'append') {
      presetError = 'Chat mode always sends the prompt as a trailing user turn; choose default or system position.'
      return
    }
    presetSaving = true
    presetError = ''
    try {
      await api.saveJailbreakPreset({
        id: presetForm.id.trim() || undefined,
        name: presetForm.name.trim(),
        prompt: presetForm.prompt,
        geminiSafety: presetForm.geminiSafety,
        enabled: presetForm.enabled,
        kind: presetForm.kind.trim() || undefined,
        source: presetForm.source.trim() || undefined,
        keywords: presetForm.keywords,
        excludes: presetForm.excludes,
        // Send both fields explicitly, including empty values: omitting them
        // on a PUT would preserve the previous position/mode server-side.
        position: presetForm.position,
        mode: presetForm.mode,
        order: presetForm.order || undefined,
      })

      presetModalOpen = false
      await onRefresh()
    } catch (e) {
      presetError = errorMessage(e)
    } finally {
      presetSaving = false
    }
  }
</script>

{#if presetModalOpen}
  <Modal
    isOpen={presetModalOpen}
    onClose={() => (presetModalOpen = false)}
    title={editingId
      ? 'Edit preset'
      : presetModalTab === 'files'
        ? 'New preset from files'
        : presetModalTab === 'source'
          ? 'New preset from URLs'
          : 'New preset'}
    size="lg"
    icon={editingId ? 'edit' : presetModalTab === 'files' ? 'upload_file' : presetModalTab === 'source' ? 'cloud_download' : 'note_add'}
  >
    {#if !editingId}
      <!-- Three tabs. Write builds one preset field by field; the other two
           fill many presets at once and have no fields to fill, only a source
           and a result log. Editing an existing preset is always Write — the
           import paths create, they never modify. -->
      <div class="grid grid-cols-3 gap-2 mb-5" role="tablist" aria-label="Preset source">
        <button
          type="button"
          role="tab"
          aria-selected={presetModalTab === 'write'}
          onclick={() => (presetModalTab = 'write')}
          class="flex items-center justify-center gap-1.5 rounded-[8px] border px-3 py-2 text-xs font-medium transition-colors {presetModalTab === 'write'
            ? 'border-brand-500 bg-brand-500/10 text-text-main'
            : 'border-transparent text-text-muted hover:border-border hover:text-text-main'}"
        >
          <span class="material-symbols-outlined text-[16px]">edit</span>
          Write
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={presetModalTab === 'files'}
          onclick={() => (presetModalTab = 'files')}
          class="flex items-center justify-center gap-1.5 rounded-[8px] border px-3 py-2 text-xs font-medium transition-colors {presetModalTab === 'files'
            ? 'border-brand-500 bg-brand-500/10 text-text-main'
            : 'border-transparent text-text-muted hover:border-border hover:text-text-main'}"
        >
          <span class="material-symbols-outlined text-[16px]">upload_file</span>
          From files
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={presetModalTab === 'source'}
          onclick={() => (presetModalTab = 'source')}
          class="flex items-center justify-center gap-1.5 rounded-[8px] border px-3 py-2 text-xs font-medium transition-colors {presetModalTab === 'source'
            ? 'border-brand-500 bg-brand-500/10 text-text-main'
            : 'border-transparent text-text-muted hover:border-border hover:text-text-main'}"
        >
          <span class="material-symbols-outlined text-[16px]">cloud_download</span>
          From URL
        </button>
      </div>
    {/if}
    {#if editingId || presetModalTab === 'write'}
    <div class="space-y-4">
      <label class="block space-y-1.5">
        <span class="text-xs text-text-muted">ID</span>
        <input
          type="text"
          bind:value={presetForm.id}
          disabled={!!editingId}
          placeholder="expert-coder"
          class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm outline-none focus:border-brand-500 disabled:opacity-50"
        />
        {#if editingId}
          <span class="text-[11px] text-text-subtle">
            The id is what bindings and keyword rules already point at, so it cannot change here.
          </span>
        {/if}
      </label>
      <label class="block space-y-1.5">
        <span class="text-xs text-text-muted">Name</span>
        <input
          type="text"
          bind:value={presetForm.name}
          placeholder="Expert Coder"
          class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm outline-none focus:border-brand-500"
        />
      </label>
      <label class="block space-y-1.5">
        <span class="text-xs text-text-muted">Prompt</span>
        <textarea
          bind:value={presetForm.prompt}
          aria-label="Preset prompt"
          rows="6"
          class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm font-code outline-none focus:border-brand-500 resize-y"
        ></textarea>
        <button
          type="button"
          onclick={() => (promptPreviewOpen = !promptPreviewOpen)}
          class="text-[11px] text-text-muted hover:text-brand-500 hover:underline"
        >
          {promptPreviewOpen ? 'Hide preview' : 'Preview markdown'}
        </button>
        {#if promptPreviewOpen && presetForm.prompt.trim()}
          <div class="mt-1 p-3 rounded-[10px] bg-surface-2 border border-border-subtle max-h-60 overflow-y-auto">
            <div class="prose-jailbreak text-xs text-text-main leading-relaxed">
              {@html renderMarkdown(presetForm.prompt)}
            </div>
          </div>
        {/if}
      </label>
      <div class="grid gap-4 sm:grid-cols-2">
        <label class="block space-y-1.5">
          <span class="text-xs text-text-muted">Source file name</span>
          <input
            type="text"
            bind:value={presetForm.source}
            placeholder="expert.md"
            class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm outline-none focus:border-brand-500"
          />
        </label>
        <label class="block space-y-1.5">
          <span class="text-xs text-text-muted">Kind</span>
          <input
            type="text"
            bind:value={presetForm.kind}
            list="jailbreak-kinds"
            placeholder="SOUL, PERSONA, AGENTS, LOAD…"
            class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm outline-none focus:border-brand-500"
          />
        </label>
      </div>
      <p class="text-[11px] text-text-subtle">
        Kind is the instruction-file convention this preset came from — filled in automatically on import
        from a name such as SOUL.md or AGENTS.md; leave empty for a prompt about a model.
      </p>
      <datalist id="jailbreak-kinds">
        {#each ['AGENTS', 'CLAUDE', 'GEMINI', 'CURSORRULES', 'WINDSURF', 'COPILOT', 'SOUL', 'PERSONA', 'IDENTITY', 'CHARACTER', 'LOAD', 'SYSTEM', 'RULES', 'POLICY', 'MODELFILE', 'CONFIG'] as kind (kind)}
          <option value={kind}></option>
        {/each}
      </datalist>
      <label class="flex items-center gap-2 cursor-pointer select-none">
        <input type="checkbox" bind:checked={presetForm.enabled} class="w-4 h-4 accent-brand-500" />
        <span class="text-sm text-text-main">Preset enabled</span>
      </label>
      <p class="text-xs text-text-muted">
        Disabled presets stay in the library but never inject. Imported, uploaded and synced presets start disabled.
      </p>
      <label class="flex items-center gap-2 cursor-pointer select-none">
        <input type="checkbox" bind:checked={presetForm.geminiSafety} class="w-4 h-4 accent-brand-500" />
        <span class="text-sm text-text-main">Relax Gemini safety filters</span>
      </label>
      <div class="grid gap-4 sm:grid-cols-2">
        <label class="block space-y-1.5">
          <span class="text-xs text-text-muted">Position</span>
          <select
            aria-label="Prompt position"
            value={presetForm.position}
            onchange={(e) =>
              (presetForm.position = coerceJailbreakPosition(
                (e.currentTarget as HTMLSelectElement).value,
                presetForm.mode,
              ))}
            class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm outline-none focus:border-brand-500"
          >
            <option value="">Default — prepend as system prompt</option>
            <option value="system">System — prepend as system prompt</option>
            <option value="append" disabled={presetForm.mode === 'chat'}>Append — after the original content</option>
          </select>
          <span class="block text-[11px] text-text-subtle">
            Default and System both prepend the prompt; Append adds it after the existing conversation.
          </span>
        </label>
        <label class="block space-y-1.5">
          <span class="text-xs text-text-muted">Mode</span>
          <select
            aria-label="Prompt mode"
            value={presetForm.mode}
            onchange={(e) => {
              const next = selectJailbreakMode((e.currentTarget as HTMLSelectElement).value, presetForm.position)
              presetForm.mode = next.mode
              presetForm.position = next.position
            }}
            class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm outline-none focus:border-brand-500"
          >
            <option value="">System prompt — default</option>
            <option value="chat">Chat — trailing user turn</option>
          </select>
          <span class="block text-[11px] text-text-subtle">
            Chat mode sends the prompt as a final user message for endpoints without a system slot.
          </span>
        </label>
      </div>
      <KeywordRules
        label="Keywords (include)"
        hint="Every model id matching one of these rules resolves to this preset — across providers and combo legs."
        rules={presetForm.keywords}
        onchange={(next) => (presetForm.keywords = next)}
      />
      <KeywordRules
        label="Excludes (deny)"
        hint="Models matching one of these rules never get this preset, even when a keyword above matches."
        rules={presetForm.excludes}
        onchange={(next) => (presetForm.excludes = next)}
      />
      {#if presetError}<p class="text-xs text-error">{presetError}</p>{/if}
      <div class="flex justify-end gap-2 pt-4 border-t border-border-subtle">
        <Button variant="secondary" size="md" onclick={() => (presetModalOpen = false)}>Cancel</Button>
        <Button variant="primary" size="md" onclick={savePreset} disabled={presetSaving}>{presetSaving ? 'Saving…' : 'Save'}</Button>
      </div>
    </div>
    {:else if presetModalTab === 'files'}
      <div
        class="space-y-3"
        role="group"
        aria-label="Import from files"
        ondragover={(e) => {
          e.preventDefault()
          dragging = true
        }}
        ondragleave={(e) => {
          if (e.currentTarget === e.target) dragging = false
        }}
        ondrop={onDrop}
      >
        <p class="text-xs text-text-subtle">
          Pick or drop several files at once. The file name becomes the preset name and its keyword
          chain, so a preset covers that model on every provider and combo leg.
        </p>
        <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-text-subtle">
          <span class="font-medium">Accepted:</span>
          <span class="font-code text-text-muted">.md</span>
          <span class="font-code text-text-muted">.markdown</span>
          <span class="font-code text-text-muted">.txt</span>
          <span class="text-border">·</span>
          <span>instruction files such as</span>
          <span class="font-code text-text-muted">SOUL.md</span>
          <span class="font-code text-text-muted">AGENTS.md</span>
          <span class="font-code text-text-muted">CLAUDE.md</span>
          <span class="font-code text-text-muted">PERSONA.md</span>
          <span class="font-code text-text-muted">LOAD.md</span>
        </div>
        <label
          class="relative flex h-[calc(6*1.5rem+1rem+2px)] w-full cursor-pointer flex-col items-center justify-center gap-1 rounded-[10px] border border-dashed border-border bg-surface-2 px-3 py-2 text-center transition-colors {dragging
            ? 'border-brand-500 bg-brand-500/10'
            : 'hover:border-border'} {uploading ? 'opacity-50' : ''}"
        >
          <input
            type="file"
            accept=".md,.markdown,.txt"
            multiple
            onchange={(e) => {
              queueFiles(e.currentTarget.files)
              e.currentTarget.value = ''
            }}
            disabled={uploading}
            aria-label="Pick prompt files"
            class="absolute inset-0 h-full w-full cursor-pointer opacity-0"
          />
          <span class="material-symbols-outlined text-[22px] text-text-subtle">upload_file</span>
          <span class="text-xs font-medium text-text-main">
            {dragging ? 'Drop to queue' : 'Pick or drop several files'}
          </span>
          <span class="text-[11px] text-text-subtle">
            .md .markdown .txt — one Upload sends the whole queue
          </span>
        </label>
        {#if pickedFiles.length > 0}
          <ul class="divide-y divide-border rounded-[10px] border border-border-subtle">
            {#each pickedFiles as file, index (file.name + '|' + file.size)}
              <li class="flex items-center gap-3 px-3 py-2">
                <span class="material-symbols-outlined text-[16px] text-text-subtle shrink-0">description</span>
                <span class="text-xs text-text-main truncate flex-1">{file.name}</span>
                <span class="text-[11px] text-text-subtle shrink-0">{(file.size / 1024).toFixed(1)} KB</span>
                <button
                  type="button"
                  onclick={() => removePickedFile(index)}
                  aria-label={`Remove ${file.name}`}
                  class="text-text-subtle hover:text-error leading-none shrink-0"
                >
                  <span class="material-symbols-outlined text-[16px]">close</span>
                </button>
              </li>
            {/each}
          </ul>
        {/if}
        <div class="flex flex-wrap items-center justify-center gap-2 pt-4 border-t border-border-subtle">
          <Button variant="primary" size="sm" class="min-w-[140px]" onclick={uploadPickedFiles} disabled={uploading || pickedFiles.length === 0}>
            {uploading ? 'Uploading…' : pickedFiles.length > 1 ? `Upload ${pickedFiles.length} files` : 'Upload'}
          </Button>
          {#if pickedFiles.length > 0}
            <button type="button" onclick={clearPickedFiles} class="text-xs text-text-muted hover:text-error hover:underline">
              Clear all
            </button>
          {/if}
        </div>
        {#if importStatus}<p class="text-xs text-text-muted text-center">{importStatus}</p>{/if}
      </div>
    {:else}
      <div class="space-y-4">
        <p class="text-xs text-text-subtle">
          One URL per line. A GitHub repository pulls every prompt file in it; any other http(s)
          address — GitLab, pastebin, hastebin, a raw file — is read as one prompt.
        </p>
        <textarea
          bind:value={importTarget}
          rows="6"
          placeholder={'owner/repo, owner/repo@branch\nhttps://github.com/owner/repo\nhttps://gitlab.com/owner/repo/-/raw/main/SOUL.md\nhttps://paste.example.com/abc123'}
          aria-label="Repositories or URLs to import, one per line"
          class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-sm font-code placeholder:text-text-subtle outline-none focus:border-brand-500 resize-y"
        ></textarea>
        <div class="flex flex-wrap items-center justify-center gap-2">
          <input
            type="text"
            bind:value={importFileName}
            placeholder={importNameSuggestion || 'my-prompt.md (optional)'}
            aria-label="Custom file name for imported preset"
            class="w-[240px] px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-sm text-text-main placeholder:text-text-subtle"
          />
          <Button variant="primary" size="sm" class="min-w-[140px]" onclick={importFromGithub} disabled={importing}>
            {importing ? 'Importing…' : importUrls.length > 1 ? `Import ${importUrls.length} URLs` : 'Import'}
          </Button>
        </div>
        {#if importUrls.length > 1}
          <p class="text-[11px] text-text-subtle text-center">
            Each URL becomes its own preset, named after its source.
          </p>
        {/if}
        {#if importStatus}<p class="text-xs text-text-muted text-center">{importStatus}</p>{/if}
      </div>
    {/if}
    {#if importResult}
      <div class="space-y-1 pt-4 mt-4 border-t border-border-subtle">
        <h3 class="text-xs font-semibold text-text-main">
          Import log
          <span class="text-text-subtle font-normal">
            ({importResult.imported.length} imported, {importResult.refused.length} skipped)
          </span>
        </h3>
        <textarea
          readonly
          value="{importLogText}"
          rows="{Math.min(12, Math.max(4, importResult.imported.length + importResult.refused.length))}"
          aria-label="Import log"
          class="w-full px-3 py-2 rounded-[10px] bg-surface-2 border border-border-subtle text-text-main text-[11px] font-code leading-relaxed outline-none resize-y"
        ></textarea>
      </div>
    {/if}
  </Modal>
{/if}
