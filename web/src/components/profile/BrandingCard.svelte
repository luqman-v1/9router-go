<script lang="ts">
  import { Sliders, Upload } from 'lucide-svelte'
  import Card from '../../lib/ui/Card.svelte'
  import Input from '../../lib/ui/Input.svelte'
  import { api } from '../../api/client'

  interface Props {
    appName: string
    appLogoUrl: string
    appDescription: string
    appTagline: string
    loginLogo: string
    trayAppName: string
    trayIcon: string
    onRefresh?: () => void
  }

  let isUploadingLogo = $state(false)
  let logoUploadError = $state('')
  let logoFileInput = $state<HTMLInputElement | null>(null)

  /** Uploads the white-label logo and adopts the URL the gateway stored it
      under. The upload writes appLogoUrl on the server, so the field is
      refreshed from the response rather than guessed here. */
  async function uploadLogoFile(file: File) {
    isUploadingLogo = true
    logoUploadError = ''
    try {
      const res = await api.uploadLogo(file)
      appLogoUrl = res.appLogoUrl
      onRefresh?.()
    } catch (err) {
      logoUploadError = err instanceof Error ? err.message : String(err)
    } finally {
      isUploadingLogo = false
    }
  }
  /** Reads the picked file off the input and clears it afterwards, so choosing
      the same file twice in a row fires change again. The File is captured
      before the reset: clearing the input drops its files list. */
  function handleLogoFileSelected(e: Event) {
    const input = e.target as HTMLInputElement
    const file = input.files?.[0]
    input.value = ''
    if (file) uploadLogoFile(file)
  }

  let {
    appName = $bindable(),
    appLogoUrl = $bindable(),
    appDescription = $bindable(),
    appTagline = $bindable(),
    loginLogo = $bindable(),
    trayAppName = $bindable(),
    trayIcon = $bindable(),
    onRefresh,
  }: Props = $props()
</script>

    <!-- SECTION: White-label branding. The sidebar renders these two values, so
         the card is the only place the product name and logo are set. An empty
         value falls back to the project defaults, which is what an operator who
         never opens this card keeps. -->
    <Card padding="md" class="space-y-4">
      <div class="flex items-center gap-2 pb-2 border-b border-border">
        <Sliders class="w-4 h-4 text-brand-500" />
        <h2 class="text-sm font-bold text-text-main">White-label branding</h2>
      </div>
      <p class="text-xs text-text-muted">
        Customize the name and logo shown in the dashboard sidebar. Leave blank to use the 9router-go defaults.
      </p>
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Application name</span>
        <Input bind:value={appName} placeholder="9router-go" />
      </label>
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Logo URL</span>
        <Input bind:value={appLogoUrl} placeholder="https://example.com/logo.png" />
        <span class="text-[11px] text-text-subtle">An HTTPS URL, or a local absolute path such as /logo.png</span>
      </label>
      <!-- Upload writes the file into the gateway's own data directory and
           rewrites the URL above, so an operator with no public host still
           gets a branded sidebar: the <img> points at this gateway. -->
      <div class="flex items-center gap-2">
        <input
          type="file"
          accept=".png,.svg,.webp,.jpg,.jpeg,image/png,image/svg+xml,image/webp,image/jpeg"
          bind:this={logoFileInput}
          onchange={handleLogoFileSelected}
          class="hidden"
        />
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border border-border-subtle bg-surface-2 px-3 py-2 text-xs font-medium text-text-main transition-colors hover:border-brand-500/40 disabled:opacity-50"
          disabled={isUploadingLogo}
          onclick={() => logoFileInput?.click()}
        >
          <Upload class="h-3.5 w-3.5" />
          {isUploadingLogo ? 'Uploading…' : 'Upload image'}
        </button>
        <span class="text-[11px] text-text-subtle">PNG, SVG, WebP or JPEG · max 2 MB</span>
      </div>
      {#if logoUploadError}
        <p class="text-[11px] font-medium text-error">{logoUploadError}</p>
      {/if}
      {#if appLogoUrl}
        <div class="flex items-center gap-3 rounded-lg bg-surface-2 p-3">
          <img src={appLogoUrl} alt="Logo preview" class="h-10 w-10 rounded object-contain" />
          <span class="text-xs text-text-muted">Preview</span>
        </div>
      {/if}
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Application description</span>
        <textarea
          bind:value={appDescription}
          placeholder="A short description shown in the dashboard footer."
          rows="3"
          class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs text-text-main focus:outline-none focus:border-brand-500"
        ></textarea>
      </label>
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Tagline</span>
        <Input bind:value={appTagline} placeholder="Your gateway, your rules" />
        <span class="text-[11px] text-text-subtle">Shown on the login screen beneath the app name.</span>
      </label>
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Login logo URL</span>
        <Input bind:value={loginLogo} placeholder="https://example.com/login-logo.png" />
        <span class="text-[11px] text-text-subtle">An HTTPS URL, or a local absolute path such as /login-logo.png</span>
      </label>
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Tray app name</span>
        <Input bind:value={trayAppName} placeholder="9router-go" />
        <span class="text-[11px] text-text-subtle">Name shown in the system tray companion.</span>
      </label>
      <label class="block space-y-1">
        <span class="text-xs font-medium text-text-main">Tray icon URL</span>
        <Input bind:value={trayIcon} placeholder="https://example.com/tray-icon.ico" />
        <span class="text-[11px] text-text-subtle">An HTTPS URL for the tray companion icon (.ico, .png).</span>
      </label>
    </Card>
