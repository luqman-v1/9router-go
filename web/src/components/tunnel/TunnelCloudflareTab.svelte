<script lang="ts">
  import { Check, Copy, Eye, EyeOff, Loader2, RotateCcw, Wrench } from 'lucide-svelte'
  import { api } from '../../api/client'
  import { copyToClipboard } from '../../lib/clipboard'

  interface Props {
    tunnelEnabled: boolean
    tunnelRunning: boolean
    publicUrl: string
    tunnelUrl: string
    localOrigin: string
    tunnelMode: 'quick' | 'named' | 'auto'
    currentTunnelMode: string
    tunnelShortId: string
    tunnelWorkerUrl: string
    tunnelToken: string
    tunnelCustomDomain: string
    tunnelCfApiToken: string
    tunnelCfAccountId: string
    tunnelCfZone: string
    tunnelConfigChanged: boolean
  }

  let {
    tunnelEnabled,
    tunnelRunning,
    publicUrl,
    tunnelUrl,
    localOrigin,
    tunnelMode = $bindable('quick'),
    currentTunnelMode,
    tunnelShortId = $bindable(''),
    tunnelWorkerUrl = $bindable(''),
    tunnelToken = $bindable(''),
    tunnelCustomDomain = $bindable(''),
    tunnelCfApiToken = $bindable(''),
    tunnelCfAccountId = $bindable(''),
    tunnelCfZone = $bindable(''),
    tunnelConfigChanged,
  }: Props = $props()

  const defaultWorkerUrl = 'https://abc-tunnel.us'

  let copiedId = $state<string | null>(null)
  let showTunnelToken = $state(false)
  let showCfApiToken = $state(false)
  let isSavingWorkerUrl = $state(false)
  let workerUrlSaved = $state(false)
  let isRepairingOrigin = $state(false)
  let originRepairMessage = $state('')
  let originRepairError = $state(false)

  function copy(text: string, id: string) {
    copyToClipboard(text)
    copiedId = id
    setTimeout(() => {
      if (copiedId === id) copiedId = null
    }, 2000)
  }

  function selectTunnelMode(mode: 'quick' | 'named' | 'auto') {
    tunnelMode = mode
    tunnelCfAccountId = ''
    tunnelCfZone = ''
  }

  async function resetTunnelWorkerUrl() {
    tunnelWorkerUrl = defaultWorkerUrl
    workerUrlSaved = false
    isSavingWorkerUrl = true
    try {
      await api.updateSettings({ tunnelWorkerUrl: '' })
      workerUrlSaved = true
    } catch (err) {
      alert(`Failed to reset mapping service: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isSavingWorkerUrl = false
    }
  }

  // Repair the tunnel's ingress rule. The server rewrites it against the port
  // this gateway is actually listening on, which is the value the operator
  // cannot see from the Zero Trust dashboard.
  async function repairTunnelOrigin() {
    isRepairingOrigin = true
    originRepairMessage = ''
    originRepairError = false
    try {
      const res = await api.repairTunnelOrigin()
      if (res.error) throw new Error(res.error)
      originRepairMessage = `Ingress rule now points at ${res.hostname ?? ''} → port ${res.port ?? ''}.`
    } catch (err) {
      originRepairError = true
      originRepairMessage = err instanceof Error ? err.message : String(err)
    } finally {
      isRepairingOrigin = false
    }
  }

  // Save the mapping service. Blank restores the built-in default, which is
  // what an operator clearing the field means — not "stop registering". The
  // confirmation is explicit because the field used to save on blur, where a
  // mis-click outside the modal closed it and the operator could not tell
  // whether the value had been stored.
  async function saveTunnelWorkerUrl() {
    const next = tunnelWorkerUrl.trim()
    isSavingWorkerUrl = true
    workerUrlSaved = false
    try {
      await api.updateSettings({ tunnelWorkerUrl: next })
      workerUrlSaved = true
    } catch (err) {
      alert(`Failed to update mapping service: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isSavingWorkerUrl = false
    }
  }

  // The stable URL the current shortId and mapping service will produce.
  //
  // The shape mirrors what the gateway actually serves: the worker maps
  // `r<shortId>` as a subdomain of its own host, so `https://abc-tunnel.us` with
  // shortId `ajaja` becomes `https://rajaja.abc-tunnel.us`. Deriving it from the
  // field the operator is editing means the preview follows what they type,
  // including a self-hosted mapping service, instead of describing a URL they
  // have to assemble in their head.
  let previewStableUrl = $derived.by(() => {
    const id = tunnelShortId.trim()
    if (!id) return ''
    const raw = tunnelWorkerUrl.trim() || 'https://abc-tunnel.us'
    const withScheme = raw.includes('://') ? raw : 'https://' + raw
    let host = withScheme
      .replace(/^https?:\/\//, '')
      .replace(/\/+$/, '')
    if (host === '') return ''
    return `https://r${id}.${host}`
  })
</script>

          <!-- ── STATUS ─────────────────────────────────────────────── -->
          <section class="space-y-2">
            <h4 class="text-xs font-semibold text-text-main">Status</h4>
            {#if tunnelEnabled && tunnelRunning}
              <div class="rounded-xl border border-brand-500/25 bg-brand-500/5 p-3 space-y-2">
                <!-- The dot and the word are all this line carries. The URL used
                     to sit beside them, which repeated the field directly below
                     it — the same address, twice, one row apart. The status line
                     answers "is it up"; the field below answers "what is the
                     address". Neither needs the other's job. -->
                <div class="flex items-center gap-2">
                  <span class="w-1.5 h-1.5 rounded-full bg-success shrink-0"></span>
                  <p class="text-xs font-semibold text-text-main">Connected</p>
                </div>
                <div class="flex items-center gap-2">
                  <code class="flex-1 min-w-0 font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main break-all sm:truncate">
                    {publicUrl || tunnelUrl}
                  </code>
                  <button
                    type="button"
                    onclick={() => copy(publicUrl || tunnelUrl, 'tunnel_settings_url')}
                    class="p-2 hover:bg-surface-2 rounded-lg text-text-muted hover:text-brand-500 transition-colors shrink-0 cursor-pointer border border-border"
                    title="Copy tunnel URL"
                  >
                    {#if copiedId === 'tunnel_settings_url'}
                      <Check class="w-4 h-4 text-success" />
                    {:else}
                      <Copy class="w-4 h-4" />
                    {/if}
                  </button>
                </div>
              </div>
            {:else if tunnelEnabled}
              <div class="rounded-xl border border-amber-500/25 bg-amber-500/5 p-3 flex items-center gap-2">
                <Loader2 class="w-4 h-4 animate-spin text-amber-500 shrink-0" />
                <p class="text-xs text-amber-600 dark:text-amber-400">Connecting…</p>
              </div>
            {:else}
              <div class="rounded-xl border border-border bg-surface-2/50 p-3">
                <p class="text-xs text-text-muted">Not connected.</p>
              </div>
            {/if}
          </section>

          <!-- ── METHOD ───────────────────────────────────────────────
               A radio group, not a row of buttons and not a tab set. Only one
               method can be active — there is one origin port and one
               cloudflared — so this is an exclusive choice with a consequence,
               which is what a radio means. Buttons announced nothing about
               exclusivity, and tabs would have implied the other methods were
               merely out of view rather than switched off. -->
          <section class="space-y-3 pt-4 border-t border-border">
            <!-- A dropdown rather than a radio group. The three methods are
                 mutually exclusive, which a select states as plainly as a radio
                 group — and it costs one line instead of three, leaving the
                 modal short enough that the configuration below is reachable
                 without scrolling. The description of the selected method sits
                 directly under it, so nothing is lost by not listing all three
                 at once.

                 The label is the only heading: a section <h4> above it repeated
                 the same word, so the field read as two stacked titles. The
                 label is also what announces the dropdown to a screen reader
                 and what focuses it when clicked — an <h4> does neither.

                 The three names describe who does the work, which is the only
                 distinction an operator choosing between them can act on.
                 "Quick Free" names what the operator gets — a working public
                 URL at no cost and no setup — rather than the mechanism, which
                 is Cloudflare's business and not theirs. "Your Own" says the
                 tunnel already belongs to them; "Existing Tunnel" compared it
                 to another one they do not have. "Automatic Setup" replaces
                 "Managed Tunnel", which borrowed Cloudflare's
                 "remotely-managed" — a distinction about where the config file
                 lives, not about anything the operator chooses. All three modes
                 are managed by this gateway, so the word carried no information.

                 "Zero Trust" is deliberately not used: it is the name of the
                 dashboard, not of the tunnel. -->
            <div class="space-y-1.5">
              <label for="tunnel-method" class="text-xs font-semibold text-text-main">Connection Method</label>
              <select
                id="tunnel-method"
                value={tunnelMode}
                onchange={(e) => selectTunnelMode(e.currentTarget.value as 'quick' | 'named' | 'auto')}
                class="w-full text-sm bg-bg border border-border rounded-lg px-3 py-2 text-text-main cursor-pointer focus:outline-none focus:border-brand-500/50"
              >
                <option value="quick">Quick Free</option>
                <option value="named">Your Own</option>
                <option value="auto">Automatic Setup</option>
              </select>
              <p class="text-[11px] text-text-muted leading-relaxed">
                {#if tunnelMode === 'quick'}
                  <!-- Fastest of the three and the only one that needs nothing at
                       all — no account, no token, no domain. The cost is stated
                       in the same breath: the address is not yours to choose,
                       which is the whole reason the other two modes exist. -->
                  Fastest of the three and needs nothing at all — no account, no token, no domain. You get a
                  <span class="font-mono">*.trycloudflare.com</span> address plus a stable alias from the mapping service,
                  though the address itself is not yours to choose.{#if currentTunnelMode === 'quick' && tunnelRunning}<span
                    class="text-brand-500 font-semibold">· active</span
                  >{/if}
                {:else if tunnelMode === 'named'}
                  <!-- The step count is stated here too, so the comparison is
                       visible from both sides. An operator reading only this
                       mode's description has no reason to look at the others;
                       one reading both sees the trade rather than a list of
                       requirements. -->
                  Most steps of the three, but no API token needed. Create the tunnel yourself in the Cloudflare dashboard,
                  then paste its token here along with a hostname whose DNS you have pointed at it yourself.{#if currentTunnelMode ===
                    'named' &&
                    tunnelRunning}<span class="text-brand-500 font-semibold">· active</span>{/if}
                {:else}
                  <!-- The step count leads, because it is the reason to pick this
                       mode and the thing an operator cannot see: the token
                       requirement below reads as a cost, and on its own it is
                       enough to send someone back to the mode with six manual
                       steps. Stating the trade in one line lets them decide
                       instead of guessing. -->
                  Fewest steps of the three, but you need a Cloudflare API token first. The gateway then creates the tunnel,
                  its route and its DNS record for you — no Zero Trust dashboard, no ingress rule to type by hand. Needs a
                  token with <span class="font-mono">Tunnel:Edit</span> and <span class="font-mono">Zone:DNS:Edit</span>.{#if currentTunnelMode ===
                    'auto' &&
                    tunnelRunning}<span class="text-brand-500 font-semibold">· active</span>{/if}
                {/if}
              </p>
            </div>
            <!-- The consequence of switching, stated where the choice is made
                 rather than only in a confirmation afterwards. An operator
                 comparing methods needs to know the cost before picking, not
                 after. -->
            <p class="text-[11px] text-text-subtle leading-relaxed">
              {#if tunnelRunning && (publicUrl || tunnelUrl)}
                <!-- The URL is named rather than described as "the old URL". An
                     operator who has already handed the address to a client
                     needs to know which one to update, and "the old URL" makes
                     them go and look. -->
                Switching method disconnects <span class="font-mono text-text-muted break-all">{publicUrl || tunnelUrl}</span> and
                builds a new one — expect a short outage, and that address stops working.
              {:else}
                Switching method disconnects the current tunnel and builds a new one — expect a short outage, and the old URL
                stops working.
              {/if}
            </p>
          </section>

          <!-- ── CONFIGURATION ──────────────────────────────────────── -->
          <section class="space-y-3 pt-4 border-t border-border">
            <h4 class="text-xs font-semibold text-text-main">Configuration</h4>

            {#if tunnelMode === 'quick'}
              <div class="space-y-1.5">
                <label for="tunnel-shortid" class="text-xs font-semibold text-text-main">
                  Short ID <span class="font-normal text-text-subtle">(optional)</span>
                </label>
                <div class="relative">
                  <!-- The `r` is part of the URL the worker serves, so it is a
                       fixed prefix rather than something the operator types. It
                       sits inside the same field instead of beside it: two
                       boxes read as two values to fill in, and the operator is
                       left working out which one the `r` belongs to.

                       It is a span behind the input rather than a second input,
                       so the field stays one control with one caret. The span
                       takes no pointer events — a click on the `r` lands on the
                       input and puts the caret where the operator expected. -->
                  <span
                    class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 font-mono text-sm text-text-subtle select-none"
                    aria-hidden="true">r</span
                  >
                  <input
                    id="tunnel-shortid"
                    type="text"
                    bind:value={tunnelShortId}
                    placeholder="e.g. mygateway"
                    maxlength="20"
                    oninput={(e) => {
                      // The `r` is drawn inside the field, so an operator who
                      // types one anyway would produce `rr…` in the public URL
                      // — and the worker only routes the single-prefix form.
                      // Strip it as they type rather than rejecting the whole
                      // value, which would look like the field is broken.

                      // Mirrors ResolveShortID on the server: the typed prefix
                      // is trimmed, and trimming repeats while the result still
                      // looks prefixed, because an operator who pasted
                      // `rrajaja` typed it twice. The same rule runs
                      // server-side because this handler is bypassable by a
                      // direct API call.
                      const typed = e.currentTarget.value
                      if (typed.length > 3 && typed.startsWith('r')) {
                        e.currentTarget.value = typed.replace(/^r+/, '')
                      }
                    }}
                    class="w-full font-mono text-sm bg-bg border border-border rounded-lg pl-7 pr-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                  />
                </div>
                <p class="text-[11px] text-text-subtle leading-relaxed">
                  Lowercase letters, digits and hyphens (3-20 chars). The <span class="font-mono">r</span> is added for you —
                  your stable URL becomes
                  <!-- The address is the one thing in this paragraph the operator
                       has to read carefully, and it was the same colour as the
                       prose around it — so the sentence read as an explanation
                       rather than a result. Brand-500 is the accent the rest of
                       this modal already uses for the live value, which keeps
                       "this is the thing you get" consistent across screens. -->
                  <span class="font-mono text-brand-500">r{tunnelShortId.trim() || 'yourid'}.abc-tunnel.us</span>.
                  Leave empty for a random one. Not used by the other methods, which already have a fixed address.
                </p>
              </div>
            {/if}
            {#if tunnelMode === 'quick'}
              <div class="space-y-1.5">
                <label for="tunnel-worker-url" class="text-xs font-semibold text-text-main">
                  Mapping service <span class="font-normal text-text-subtle">(optional)</span>
                </label>
                <div class="flex items-center gap-2">
                  <input
                    id="tunnel-worker-url"
                    type="text"
                    bind:value={tunnelWorkerUrl}
                    placeholder="https://abc-tunnel.us"
                    class="flex-1 min-w-0 font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                  />
                  <button
                    type="button"
                    onclick={saveTunnelWorkerUrl}
                    disabled={isSavingWorkerUrl}
                    class="shrink-0 py-2 px-3 rounded-lg bg-surface-2 hover:bg-surface-3 border border-border text-xs font-semibold text-text-main transition cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                  >
                    {isSavingWorkerUrl ? 'Saving…' : 'Save'}
                  </button>
                  <button
                    type="button"
                    onclick={resetTunnelWorkerUrl}
                    disabled={isSavingWorkerUrl || tunnelWorkerUrl.trim() === defaultWorkerUrl}
                    title="Reset to the default mapping service"
                    aria-label="Reset mapping service to default"
                    class="shrink-0 p-2 hover:bg-surface-2 rounded-lg text-text-muted hover:text-brand-500 transition-colors cursor-pointer border border-border disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <RotateCcw class="w-3.5 h-3.5" />
                  </button>
                </div>
                <p class="text-[11px] text-text-subtle leading-relaxed">
                  A quick tunnel's <span class="font-mono">*.trycloudflare.com</span> address changes on every reconnect. This
                  service records your short ID against the current address, so one stable URL keeps working across reconnects.
                  Leave empty for the default; only change it if you run your own.
                </p>
                <!-- What the URL will be, before the tunnel is running. Once it
                     is running the address is already on screen — in the status
                     card's own field, with its copy button — so repeating it
                     here with a second copy button and a third paragraph
                     explaining it added three rows that said nothing new. The
                     preview below covers the only case that is not already
                     answered elsewhere: what the operator is about to get. -->
                {#if !publicUrl && previewStableUrl}
                  <p class="text-[11px] text-text-subtle leading-relaxed">
                    Your stable URL will be
                    <span class="font-mono text-brand-500">{previewStableUrl}</span> once the tunnel is running.
                  </p>
                {/if}
                {#if workerUrlSaved}
                  <p class="text-[11px] text-success">Saved.</p>
                {/if}
              </div>
            {/if}
            {#if tunnelMode === 'named'}
              <!-- The origin the operator must configure on the Cloudflare side.
                   Shown from the running gateway rather than typed out, because a
                   stale port here is what sends the connector at localhost:20128
                   while the gateway listens on 20130.

                   It sits above the hostname field on purpose: the operator reads
                   what to point at on the Cloudflare side, then types the hostname
                   that routing belongs to. Below the field it read as an
                   afterthought to a value already entered. -->
              <div class="rounded-xl border border-brand-500/25 bg-brand-500/5 p-3 space-y-2">
                <p class="text-xs font-semibold text-text-main">Point your hostname at this gateway</p>
                <p class="text-[11px] text-text-muted leading-relaxed">
                  In Cloudflare Zero Trust → Networks → Tunnels → your tunnel → Public Hostname, set the service to:
                </p>
                <div class="flex items-center gap-2">
                  <code class="flex-1 min-w-0 font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main break-all sm:truncate">
                    {localOrigin}
                  </code>
                  <button
                    type="button"
                    onclick={() => copy(localOrigin, 'tunnel_origin')}
                    class="p-2 hover:bg-surface-2 rounded-lg text-text-muted hover:text-brand-500 transition-colors shrink-0 cursor-pointer border border-border"
                    title="Copy origin address"
                  >
                    {#if copiedId === 'tunnel_origin'}
                      <Check class="w-4 h-4 text-success" />
                    {:else}
                      <Copy class="w-4 h-4" />
                    {/if}
                  </button>
                </div>
                <p class="text-[11px] text-text-subtle leading-relaxed">
                  Service type <span class="font-mono">HTTP</span>, and use the address exactly as shown — the port is this
                  gateway's own. A different port is the usual cause of a tunnel that connects but never answers.
                </p>
                {#if tunnelCfApiToken.trim()}
                  <!-- The repair writes the ingress rule through the Cloudflare API,
                       which is only possible when the Auto Setup token is saved.
                       Without it the operator has to make the change by hand in the
                       Zero Trust dashboard, so the button is withheld rather than
                       offered and then refused. -->
                  <div class="pt-1">
                    <button
                      type="button"
                      onclick={repairTunnelOrigin}
                      disabled={isRepairingOrigin}
                      class="inline-flex items-center gap-1.5 py-2 px-3 rounded-lg bg-surface-2 hover:bg-surface-3 border border-border text-xs font-semibold text-text-main transition cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                    >
                      <Wrench class="w-3.5 h-3.5" />
                      {isRepairingOrigin ? 'Repairing…' : 'Repair origin'}
                    </button>
                    <p class="text-[11px] text-text-subtle leading-relaxed pt-1.5">
                      Rewrites the tunnel's ingress rule to point at <span class="font-mono">{localOrigin}</span>. Use it when
                      the tunnel connects but never answers.
                    </p>
                    {#if originRepairMessage}
                      <p class="text-[11px] pt-1 {originRepairError ? 'text-error' : 'text-success'}">
                        {originRepairMessage}
                      </p>
                    {/if}
                  </div>
                {/if}
              </div>
            {/if}
            {#if tunnelMode !== 'quick'}
              <div class="space-y-1.5">
                <label for="tunnel-domain" class="text-xs font-semibold text-text-main">Public Hostname</label>
                <input
                  id="tunnel-domain"
                  type="text"
                  bind:value={tunnelCustomDomain}
                  placeholder="router.example.com"
                  class="w-full font-mono text-sm bg-bg border border-border rounded-lg px-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                />
                <p class="text-[11px] text-text-subtle leading-relaxed">
                  {tunnelMode === 'auto'
                    ? 'The subdomain that will point at this gateway. Its DNS record is created for you on the zone below.'
                    : 'The hostname you routed to this tunnel in Cloudflare Zero Trust. It must be listed as a Public Hostname on the tunnel, and its DNS must resolve through Cloudflare.'}
                </p>
              </div>
            {#if tunnelMode === 'named'}

            {/if}

              <div class="space-y-1.5">
                <label for="tunnel-token" class="text-xs font-semibold text-text-main">Tunnel Token</label>
                <div class="flex items-center gap-2">
                  <input
                    id="tunnel-token"
                    type={showTunnelToken ? 'text' : 'password'}
                    bind:value={tunnelToken}
                    placeholder="eyJhIjoi..."
                    autocomplete="off"
                    class="flex-1 min-w-0 font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                  />
                  <button
                    type="button"
                    onclick={() => (showTunnelToken = !showTunnelToken)}
                    class="p-2 hover:bg-surface-2 rounded-lg text-text-muted hover:text-brand-500 transition-colors shrink-0 cursor-pointer border border-border"
                    title={showTunnelToken ? 'Hide token' : 'Show token'}
                    aria-label={showTunnelToken ? 'Hide tunnel token' : 'Show tunnel token'}
                  >
                    {#if showTunnelToken}
                      <EyeOff class="w-4 h-4" />
                    {:else}
                      <Eye class="w-4 h-4" />
                    {/if}
                  </button>
                </div>
                <p class="text-[11px] text-text-subtle leading-relaxed">
                  From Cloudflare Zero Trust → Networks → Tunnels → your tunnel → Install connector. You can paste the whole
                  command — the token is picked out of it.
                </p>
              </div>
            {/if}
            {#if tunnelMode === 'auto'}
              <div class="space-y-3 rounded-xl border border-border bg-surface-2/50 p-3">
                <div class="space-y-1.5">
                  <label for="tunnel-cf-token" class="text-xs font-semibold text-text-main">Cloudflare API Token</label>
                  <div class="flex items-center gap-2">
                    <input
                      id="tunnel-cf-token"
                    type={showCfApiToken ? 'text' : 'password'}
                    bind:value={tunnelCfApiToken}
                    placeholder="eyJhIjoi..."
                    autocomplete="off"
                    class="flex-1 min-w-0 font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                  />
                  <button
                    type="button"
                    onclick={() => (showCfApiToken = !showCfApiToken)}
                    class="p-2 hover:bg-surface-2 rounded-lg text-text-muted hover:text-brand-500 transition-colors shrink-0 cursor-pointer border border-border"
                    title={showCfApiToken ? 'Hide token' : 'Show token'}
                    aria-label={showCfApiToken ? 'Hide Cloudflare API token' : 'Show Cloudflare API token'}
                  >
                    {#if showCfApiToken}
                      <EyeOff class="w-4 h-4" />
                    {:else}
                      <Eye class="w-4 h-4" />
                    {/if}
                  </button>
                  </div>
                  <p class="text-[11px] text-text-subtle leading-relaxed">
                    Create one at My Profile → API Tokens with <span class="font-mono">Cloudflare Tunnel:Edit</span> on the
                    account and <span class="font-mono">Zone:DNS:Edit</span> on your zone. Used once to create the tunnel and
                    its DNS record; it is not stored.
                  </p>
                </div>
                <div class="space-y-1.5">
                  <label for="tunnel-cf-zone" class="text-xs font-semibold text-text-main">Zone</label>
                  <input
                    id="tunnel-cf-zone"
                    type="text"
                    bind:value={tunnelCfZone}
                    placeholder="example.com"
                    class="w-full font-mono text-sm bg-bg border border-border rounded-lg px-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                  />
                  <p class="text-[11px] text-text-subtle leading-relaxed">
                    The domain on your Cloudflare account that will host the hostname above.
                  </p>
                </div>
                <div class="space-y-1.5">
                  <label for="tunnel-cf-account" class="text-xs font-semibold text-text-main">
                    Account ID <span class="font-normal text-text-subtle">(optional)</span>
                  </label>
                  <input
                    id="tunnel-cf-account"
                    type="text"
                    bind:value={tunnelCfAccountId}
                    placeholder="auto-detected"
                    class="w-full font-mono text-xs bg-bg border border-border rounded-lg px-3 py-2 text-text-main placeholder:text-text-subtle focus:outline-none focus:border-brand-500/50"
                  />
                  <p class="text-[11px] text-text-subtle leading-relaxed">
                    Leave empty unless your token reaches more than one account.
                  </p>
                </div>
              </div>
            {/if}
          </section>


          <!-- ── PENDING CHANGES ──────────────────────────────────────
               Information only. The action that applies it lives in the footer,
               beside Disable, so both actions on a running tunnel sit together
               and neither scrolls out of reach. A button here would vanish the
               moment the operator scrolled down to read the configuration. -->
          {#if tunnelEnabled && tunnelConfigChanged}
            <div class="rounded-xl border border-amber-500/25 bg-amber-500/5 p-3 space-y-1">
              <p class="text-xs font-semibold text-amber-700 dark:text-amber-300">Unsaved changes</p>
              <p class="text-[11px] text-amber-700 dark:text-amber-300 leading-relaxed">
                Applying them disconnects the current tunnel and builds a new one — expect a short outage, and the current URL
                stops working until the new tunnel is up. Press <span class="font-semibold">Restart</span> below to apply them, or
                to rebuild the tunnel as it stands.
              </p>
            </div>
          {/if}
