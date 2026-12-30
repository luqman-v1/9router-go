<script lang="ts">
  // Free-pi sign-in.
  //
  // This is deliberately not wired into the generic device-code flow. free-pi's
  // consent screen discloses that ad content receives excerpts of the recent
  // conversation AND that prompts, code, files and responses are saved as traces,
  // used to train models, and may be shared or sold with no opt-out. So the user
  // reads that exact text and ticks a box before any request is sent — and
  // declining leaves no trace upstream, because the backend refuses to fetch even
  // a device code until consent is asserted.
  //
  // The text is fetched from the API rather than duplicated here, so the wording
  // the user reads cannot drift from the version that was recorded.
  import { api, ApiError } from '../../api/client'
  import { nextPollDelay, shouldStopPolling } from '../../lib/freepi-poll'

  interface Props {
    isOpen: boolean
    onClose: () => void
    onConnected: () => void
  }

  let { isOpen, onClose, onConnected }: Props = $props()

  type Phase = 'consent' | 'code' | 'done'

  let phase = $state<Phase>('consent')
  let consentText = $state('')
  let consentVersion = $state('')
  let accepted = $state(false)
  let loadingConsent = $state(false)
  let busy = $state(false)
  let error = $state('')

  let userCode = $state('')
  let verificationUri = $state('')
  // verification_uri_complete has the code pre-filled, so the user just clicks
  // Authorize instead of having to copy the code from one window to another.
  let verificationUriComplete = $state('')
  let sessionId = $state('')
  let pollTimer = $state<ReturnType<typeof setTimeout> | null>(null)
  // Consecutive failed polls. free-pi-cli tolerates up to 6 transient network
  // failures before aborting (src/auth-flow.ts pollForToken). A lower cap lets
  // one flaky request kill an otherwise healthy sign-in: stopPolling() leaves
  // no timer to resume it, so the modal spins forever with no way out.
  let pollFailures = $state(0)
  // Poll cadence in seconds. The server's `retry_after` wins when present,
  // matching the CLI's `Math.max(interval, retryAfter)` sleep between polls.
  let pollInterval = $state(5)
  let codeCopied = $state(false)
  // Seconds since the code was issued. Shown after 45s so a stalled approval is
  // visible as elapsed time rather than an indefinite spinner.
  let waitedSeconds = $state(0)
  let waitedTimer = $state<ReturnType<typeof setInterval> | null>(null)

  $effect(() => {
    if (!isOpen) {
      stopPolling()
      return
    }
    // Open (or reopen) always starts at the gate: an accepted consent must be a
    // deliberate act in this session, not a remembered one.
    phase = 'consent'
    accepted = false
    error = ''
    userCode = ''
    verificationUri = ''
    verificationUriComplete = ''
    sessionId = ''
    pollInterval = 5
    pollFailures = 0
    void loadConsent()
  })
  // Background tabs have their timers throttled by the browser (Android
  // Chrome can stretch a 5s interval to a minute). The user opens GitHub in a
  // new tab to approve, so this modal is *always* backgrounded at the critical
  // moment. Catch up the moment it becomes visible again rather than waiting
  // for a throttled timer to fire.
  $effect(() => {
    if (typeof document === 'undefined') return
    const onVisible = () => {
      if (document.visibilityState === 'visible' && phase === 'code' && sessionId && !busy) {
        if (pollTimer) clearTimeout(pollTimer)
        void pollOnce()
      }
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  })

  async function loadConsent() {
    loadingConsent = true
    error = ''
    try {
      const res = await api.freePiConsent()
      consentText = res.text
      consentVersion = res.version
    } catch (err) {
      error = err instanceof Error ? err.message : String(err)
    } finally {
      loadingConsent = false
    }
  }

  function stopPolling() {
    if (pollTimer) {
      clearTimeout(pollTimer)
      pollTimer = null
    }
    if (waitedTimer) {
      clearInterval(waitedTimer)
      waitedTimer = null
    }
  }

  // copyCode puts the code on the clipboard so it can be pasted on GitHub
  // without transcription mistakes — the code is the one thing that must match
  // exactly, and a mistyped one fails silently as a permanent "pending".
  async function copyCode() {
    try {
      await navigator.clipboard.writeText(userCode)
      codeCopied = true
      setTimeout(() => (codeCopied = false), 2000)
    } catch {
      // Clipboard denied (insecure context): the code is on screen to type.
    }
  }

  function handleKeyDown(event: KeyboardEvent) {
    if (event.key === 'Escape') onClose()
  }

  async function start() {
    if (!accepted || busy) return
    busy = true
    error = ''
    try {
      const res = await api.freePiInitiate(consentVersion)
      sessionId = res.sessionId
      userCode = res.userCode
      verificationUri = res.verificationUri
      verificationUriComplete = res.verificationUriComplete ?? ''
      phase = 'code'
      // The complete URI has the code pre-filled, so the user just clicks
      // Authorize. Without it the popup opens a bare github.com/login/device
      // and the user has to copy the code — which is where the previous hang
      // lived: they re-used an old tab and authorized a dead code.
      const openUrl = verificationUriComplete || verificationUri
      if (typeof window !== 'undefined' && openUrl) {
        window.open(openUrl, '_blank')
      }
      stopPolling()
      // The CLI polls immediately too (src/auth-flow.ts), so an approval that
      // lands between ticks is picked up without waiting a full interval.
      pollInterval = res.interval > 0 ? res.interval : 5
      pollFailures = 0
      void pollOnce()
      waitedSeconds = 0
      waitedTimer = setInterval(() => {
        waitedSeconds += 1
      }, 1000)
    } catch (err) {
      error = err instanceof Error ? err.message : String(err)
    } finally {
      busy = false
    }
  }

  // scheduleNextPoll uses a timeout rather than a fixed interval so each poll
  // can honour the server's cadence. free-pi-cli does the same:
  // `await sleep(Math.max(interval, retryAfter) * 1000)` between polls.
  function scheduleNextPoll(delaySeconds: number) {
    if (!sessionId) return
    pollTimer = setTimeout(() => void pollOnce(), Math.max(delaySeconds, 1) * 1000)
  }

  async function pollOnce() {
    if (!sessionId) return
    let delay = pollInterval
    try {
      const res = await api.freePiPoll(sessionId)
      pollFailures = 0
      error = ''
      if (res.status === 'connected') {
        stopPolling()
        phase = 'done'
        onConnected()
        return
      }
      // consent_required is terminal: polling again cannot fix a login the
      // server never recorded consent for.
      if (res.status === 'consent_required') {
        stopPolling()
        error = res.message || 'free-pi did not record consent for this login. Start again.'
        phase = 'consent'
        accepted = false
        return
      }
      // `retry_after` is GitHub's slow_down signal. Ignore it and the server
      // rate-limits this session into a permanent "pending".
      delay = nextPollDelay(pollInterval, res.retryAfter)
    } catch (err) {
      pollFailures += 1
      const status = err instanceof ApiError ? err.status : 0
      const detail = err instanceof Error ? err.message : String(err)

      // 410 is terminal; other failures get the CLI's six-strike budget with
      // linear backoff. Stopping at 3 used to leave a silent, permanent spinner.
      if (shouldStopPolling(status, pollFailures)) {
        stopPolling()
        error = status === 410
          ? 'This sign-in attempt expired before it completed. Start again — the code is still valid only until it expires.'
          : `Polling stopped after repeated failures: ${detail}. Use Start over to try a new code.`
        if (status !== 410) {
          phase = 'consent'
          accepted = false
        }
        return
      }
      error = detail
      delay = Math.max(delay, pollFailures)
    }
    scheduleNextPoll(delay)
  }

  // restart discards this attempt and mints a fresh code. Useful when a code has
  // already been consumed or approved on a stale page: polling an abandoned
  // session can only ever answer "pending".
  function restart() {
    stopPolling()
    sessionId = ''
    userCode = ''
    verificationUri = ''
    verificationUriComplete = ''
    accepted = false
    error = ''
    pollFailures = 0
    pollInterval = 5
    waitedSeconds = 0
    phase = 'consent'
  }

  function cancel() {
    stopPolling()
    onClose()
  }
</script>

{#if isOpen}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4"
    role="presentation"
    onclick={(e) => e.target === e.currentTarget && cancel()}
    onkeydown={handleKeyDown}
  >
    <div
      class="flex max-h-[85vh] w-full max-w-2xl flex-col rounded-2xl border border-border bg-surface p-5 shadow-xl"
      role="dialog"
      aria-modal="true"
      aria-labelledby="freepi-connect-title"
    >
      <div class="mb-4 flex items-start justify-between gap-4">
        <div>
          <h3 id="freepi-connect-title" class="text-sm font-semibold text-text-main">
            Connect Free Pi
          </h3>
          <p class="mt-0.5 text-xs text-text-muted">
            Sign in with GitHub. Free Pi pays for inference with ads, so it asks you to accept a
            few terms first.
          </p>
        </div>
        <button
          type="button"
          onclick={cancel}
          aria-label="Close"
          class="shrink-0 rounded-md p-1 text-text-muted hover:bg-surface-2 hover:text-text-main"
        >
          <span class="material-symbols-outlined text-[20px]" aria-hidden="true">close</span>
        </button>
      </div>

      {#if error}
        <div class="mb-3 rounded-lg border border-red-500/40 bg-red-500/10 px-3 py-2 text-xs text-red-400">
          {error}
        </div>
      {/if}

      {#if phase === 'consent'}
        {#if loadingConsent}
          <p class="py-6 text-center text-sm text-text-muted">Loading terms…</p>
        {:else}
          <!-- Rendered verbatim: a paraphrase would let the user agree to
               something narrower than what upstream records. -->
          <div class="mb-3 max-h-64 overflow-y-auto rounded-lg border border-border-subtle bg-surface-2 px-3 py-2">
            <pre class="whitespace-pre-wrap break-words font-sans text-[11px] leading-relaxed text-text-main">{consentText}</pre>
          </div>

          <label class="mb-4 flex items-start gap-2 text-xs text-text-main">
            <input
              type="checkbox"
              bind:checked={accepted}
              class="mt-0.5 h-4 w-4 shrink-0 rounded border-border"
            />
            <span>
              I have read and accept these terms (version {consentVersion}), including that my
              prompts, code and responses may be used to train models.
            </span>
          </label>

          <div class="flex items-center justify-end gap-2">
            <button
              type="button"
              onclick={cancel}
              class="rounded-lg border border-border px-3 py-1.5 text-xs font-medium text-text-muted hover:bg-surface-2"
            >
              Decline
            </button>
            <button
              type="button"
              onclick={start}
              disabled={!accepted || busy}
              class="rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-white hover:bg-primary-hover disabled:cursor-not-allowed disabled:opacity-50"
            >
              {busy ? 'Starting…' : 'Accept and sign in'}
            </button>
          </div>
        {/if}
      {:else if phase === 'code'}
        <div class="space-y-3">
          <p class="text-xs text-text-muted">
            Open GitHub and approve the request. This window updates by itself once you do.
          </p>
          <div class="flex flex-wrap items-center gap-3 rounded-lg border border-border-subtle bg-surface-2 px-3 py-3">
            <span class="text-[10px] font-medium uppercase tracking-wide text-text-subtle">Code</span>
            <code class="font-mono text-lg tracking-widest text-text-main">{userCode}</code>
            <button
              type="button"
              onclick={copyCode}
              class="rounded-md border border-border px-2 py-0.5 text-[10px] font-medium text-text-muted hover:bg-surface-3"
            >
              {codeCopied ? 'Copied' : 'Copy'}
            </button>
          </div>
          <!-- The href carries verification_uri_complete (code pre-filled): a
               bare github.com/login/device link loses the code, and since every
               attempt mints a NEW code, landing on the bare page is how a user
               ends up authorising a stale one and waiting forever. -->
          <a
            href={verificationUriComplete || verificationUri}
            target="_blank"
            rel="noreferrer"
            class="flex w-full items-center justify-center gap-2 rounded-lg bg-primary px-3 py-2 text-xs font-medium text-white hover:bg-primary-hover"
          >
            <span class="material-symbols-outlined text-[16px]" aria-hidden="true">open_in_new</span>
            Open GitHub and approve
          </a>
          <p class="flex items-center gap-2 text-xs text-text-muted">
            <span class="material-symbols-outlined animate-spin text-[16px]" aria-hidden="true">progress_activity</span>
            Waiting for authorisation… {#if waitedSeconds > 45}<span class="text-amber-500">({waitedSeconds}s — make sure you approved code {userCode}, not an earlier one)</span>{/if}
          </p>
          <div class="flex justify-end">
            <button
              type="button"
              onclick={restart}
              class="rounded-lg border border-border px-3 py-1.5 text-xs font-medium text-text-muted hover:bg-surface-2"
            >
              Start over
            </button>
          </div>
        </div>
      {:else}
        <div class="space-y-3">
          <p class="flex items-center gap-2 text-sm font-medium text-text-main">
            <span class="material-symbols-outlined text-[18px] text-emerald-500" aria-hidden="true">check_circle</span>
            Connected
          </p>
          <p class="text-xs text-text-muted">
            The connection appears below. Free Pi allows a few concurrent sessions per account; the
            gateway uses exactly one, so adding a second connection for the same account is not
            needed.
          </p>
          <div class="flex justify-end">
            <button
              type="button"
              onclick={cancel}
              class="rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-white hover:bg-primary-hover"
            >
              Done
            </button>
          </div>
        </div>
      {/if}
    </div>
  </div>
{/if}
