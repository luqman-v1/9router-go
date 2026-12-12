<script lang="ts">
  import {
    api,
    type CodexResetCredit,
    type GLMResetCard,
    type ProviderConnection,
    type ZcodeClaimablePlan,
  } from '../api/client'
  import {
    getCodexResetCreditExpiryLabel,
    getResetCreditConfirmation,
    getResetCreditWindowTitle,
    newResetCreditIdempotencyKey,
  } from '../lib/codexResetCredit'

  interface Props {
    request: { kind: 'codex' | 'glm' | 'zcode'; conn: ProviderConnection | null; n: number }
    onQuotaRefresh: (connectionId: string, provider: string) => Promise<void>
    resetCreditConsuming?: boolean
    glmResetCardConsuming?: boolean
    zcodeClaimConsuming?: boolean
  }

  let {
    request,
    onQuotaRefresh,
    resetCreditConsuming = $bindable(false),
    glmResetCardConsuming = $bindable(false),
    zcodeClaimConsuming = $bindable(false),
  }: Props = $props()

  let lastRequest = 0
  $effect(() => {
    const req = request
    if (!req.conn || req.n === lastRequest) return
    lastRequest = req.n
    if (req.kind === 'codex') void openResetCredits(req.conn)
    else if (req.kind === 'glm') void openGlmResetCards(req.conn)
    else void openZcodeClaims(req.conn)
  })

  // Codex reset credits. The counter on the row only says how many are left;
  // opening the chooser is what lists them, so the button costs nothing until
  // it is used.
  let resetCreditConn = $state<ProviderConnection | null>(null)
  let resetCreditList = $state<CodexResetCredit[]>([])
  let resetCreditSelected = $state('')
  let resetCreditLoading = $state(false)
  let resetCreditError = $state('')
  // One key per open session, reused across a retry so a double submit or a
  // retried request cannot redeem the same credit twice.
  let resetCreditIdempotencyKey = $state('')
  // availableCount drives the empty-state wording: a positive count with an
  // empty list means the details could not be read, which is a different
  // situation from having no credits at all.
  let resetCreditCount = $state(0)
  let resetCreditConfirming = $state(false)
  let resetCreditPending = $state<CodexResetCredit | null>(null)

  // GLM Reset Cards (Z.ai international). Mirrors the Codex reset credits flow.
  let glmResetCardConn = $state<ProviderConnection | null>(null)
  let glmResetCardList = $state<GLMResetCard[]>([])
  let glmResetCardSelected = $state('')
  let glmResetCardLoading = $state(false)
  let glmResetCardError = $state('')
  let glmResetCardCount = $state(0)
  let glmResetCardConfirming = $state(false)
  let glmResetCardPending = $state<GLMResetCard | null>(null)

  // Redeeming spends the credit for good, so the chooser is two-step: pick a
  // credit, then confirm the irreversible action. Ported from OmniRoute's
  // CodexResetCreditsModal.
  function requestResetCredit(credit: CodexResetCredit) {
    if (resetCreditConsuming) return
    resetCreditPending = credit
    resetCreditConfirming = true
    resetCreditError = ''
  }

  function backToResetCreditList() {
    if (resetCreditConsuming) return
    resetCreditConfirming = false
    resetCreditPending = null
    resetCreditError = ''
  }


  function closeResetCredits() {
    if (resetCreditConsuming) return
    resetCreditConn = null
    resetCreditList = []
    resetCreditSelected = ''
    resetCreditError = ''
    resetCreditCount = 0
    resetCreditConfirming = false
    resetCreditPending = null
    resetCreditIdempotencyKey = ''
  }

  async function openResetCredits(conn: ProviderConnection) {
    resetCreditConn = conn
    resetCreditList = []
    resetCreditSelected = ''
    resetCreditError = ''
    resetCreditCount = 0
    resetCreditConfirming = false
    resetCreditPending = null
    // Mint here, not at declare time: an empty key is not "no key", it is a
    // key the server replaces with a fresh one per request, which is exactly
    // the double-redeem this was meant to prevent. Every attempt within one
    // open session then shares a key, so a retried or double-submitted confirm
    // cannot spend a second credit.
    resetCreditIdempotencyKey = newResetCreditIdempotencyKey()
    resetCreditLoading = true
    try {
      const res = conn.provider === 'claude'
        ? await api.listClaudeResetCredits(conn.id)
        : await api.listCodexResetCredits(conn.id)
      if (res?.error) {
        resetCreditError = res.error
        resetCreditList = []
        return
      }
      resetCreditList = res?.credits ?? []
      resetCreditCount = res?.availableCount ?? 0
      // The server returns them soonest-expiry first, so the default choice is
      // the one that frees the quota soonest.
      resetCreditSelected = resetCreditList[0]?.selectionToken ?? ''
    } catch (err) {
      resetCreditError = err instanceof Error ? err.message : 'Failed to load reset credits.'
    } finally {
      resetCreditLoading = false
    }
  }

  async function confirmResetCredit() {
    const conn = resetCreditConn
    const credit = resetCreditPending
    // The token is carried from the confirm step, not the radio selection, so
    // exactly the credit the warning was shown for is the one that gets spent.
    // An empty key would let the server mint a fresh one per request, which is
    // the double-spend this guard exists to prevent — refuse rather than send one.
    if (!conn || !credit || resetCreditConsuming || !resetCreditIdempotencyKey) return
    resetCreditConsuming = true
    resetCreditError = ''
    try {
      const res = conn.provider === 'claude'
        ? await api.consumeClaudeResetCredit(conn.id, credit.selectionToken, resetCreditIdempotencyKey)
        : await api.consumeCodexResetCredit(conn.id, credit.selectionToken, resetCreditIdempotencyKey)
      if (res?.error) {
        resetCreditError = res.error
        return
      }
      resetCreditConn = null
      resetCreditList = []
      resetCreditSelected = ''
      // The quota windows are what the user reset, so re-read them rather than
      // leaving a stale reading on screen.
      await onQuotaRefresh(conn.id, conn.provider)
    } catch (err) {
      resetCreditError = err instanceof Error ? err.message : 'Failed to redeem the reset credit.'
    } finally {
      resetCreditConsuming = false
    }
  }

  // GLM Reset Cards handlers
  function requestGlmResetCard(credit: GLMResetCard) {
    if (glmResetCardConsuming) return
    glmResetCardPending = credit
    glmResetCardConfirming = true
    glmResetCardError = ''
  }

  function backToGlmResetCardList() {
    if (glmResetCardConsuming) return
    glmResetCardConfirming = false
    glmResetCardPending = null
    glmResetCardError = ''
  }

  function closeGlmResetCards() {
    if (glmResetCardConsuming) return
    glmResetCardConn = null
    glmResetCardList = []
    glmResetCardSelected = ''
    glmResetCardError = ''
    glmResetCardCount = 0
    glmResetCardConfirming = false
    glmResetCardPending = null
  }

  async function openGlmResetCards(conn: ProviderConnection) {
    glmResetCardConn = conn
    glmResetCardList = []
    glmResetCardSelected = ''
    glmResetCardError = ''
    glmResetCardCount = 0
    glmResetCardConfirming = false
    glmResetCardPending = null
    glmResetCardLoading = true
    try {
      const res = await api.getGlmResetCards(conn.id)
      if (res?.error) {
        glmResetCardError = res.error
        glmResetCardList = []
        return
      }
      glmResetCardList = res?.cards ?? []
      glmResetCardCount = res?.availableCount ?? 0
      // The server returns them soonest-expiry first, so the default choice is
      // the one that frees the quota soonest.
      glmResetCardSelected = glmResetCardList[0]?.recordId ?? ''
    } catch (err) {
      glmResetCardError = err instanceof Error ? err.message : 'Failed to load GLM reset cards.'
    } finally {
      glmResetCardLoading = false
    }
  }

  async function confirmGlmResetCard() {
    const conn = glmResetCardConn
    const credit = glmResetCardPending
    if (!conn || !credit || glmResetCardConsuming) return
    glmResetCardConsuming = true
    glmResetCardError = ''
    try {
      const res = await api.redeemGlmResetCard(conn.id, { recordId: credit.recordId, type: credit.type })
      if (res?.error) {
        glmResetCardError = res.error
        return
      }
      if (!res?.reset) {
        glmResetCardError = res?.message || 'Failed to redeem the reset card.'
        return
      }
      glmResetCardConn = null
      glmResetCardList = []
      glmResetCardSelected = ''
      // The quota windows are what the user reset, so re-read them rather than
      // leaving a stale reading on screen.
      await onQuotaRefresh(conn.id, conn.provider)
    } catch (err) {
      glmResetCardError = err instanceof Error ? err.message : 'Failed to redeem the GLM reset card.'
    } finally {
      glmResetCardConsuming = false
    }
  }

  // ZCode claimable plans (e.g. the Weekend Build campaign). The list comes
  // from the server preview; claiming spends a one-time grant, so it always
  // goes through a confirmation step.
  let zcodeClaimConn = $state<ProviderConnection | null>(null)
  let zcodeClaimList = $state<ZcodeClaimablePlan[]>([])
  let zcodeClaimLoading = $state(false)
  let zcodeClaimError = $state('')
  let zcodeClaimConfirming = $state(false)
  let zcodeClaimPending = $state<ZcodeClaimablePlan | null>(null)

  function closeZcodeClaims() {
    if (zcodeClaimConsuming) return
    zcodeClaimConn = null
    zcodeClaimList = []
    zcodeClaimError = ''
    zcodeClaimConfirming = false
    zcodeClaimPending = null
  }

  async function openZcodeClaims(conn: ProviderConnection) {
    zcodeClaimConn = conn
    zcodeClaimList = []
    zcodeClaimError = ''
    zcodeClaimConfirming = false
    zcodeClaimPending = null
    zcodeClaimLoading = true
    try {
      const res = await api.getZcodeClaimable(conn.id)
      // Highest priority first: the server lists the campaign plans in its
      // own order, and priority is what marks the headline offer.
      zcodeClaimList = [...(res?.plans ?? [])].sort((a, b) => b.priority - a.priority)
    } catch (err) {
      zcodeClaimError = err instanceof Error ? err.message : 'Failed to load claimable ZCode plans.'
    } finally {
      zcodeClaimLoading = false
    }
  }

  function requestZcodeClaim(plan: ZcodeClaimablePlan) {
    if (zcodeClaimConsuming) return
    zcodeClaimPending = plan
    zcodeClaimConfirming = true
    zcodeClaimError = ''
  }

  function backToZcodeClaimList() {
    if (zcodeClaimConsuming) return
    zcodeClaimConfirming = false
    zcodeClaimPending = null
    zcodeClaimError = ''
  }

  function formatZcodeTokens(n: number): string {
    if (!Number.isFinite(n) || n <= 0) return '0'
    return new Intl.NumberFormat(undefined, { maximumFractionDigits: 1, notation: 'compact' }).format(n)
  }

  async function confirmZcodeClaim() {
    const conn = zcodeClaimConn
    const plan = zcodeClaimPending
    if (!conn || !plan || zcodeClaimConsuming) return
    zcodeClaimConsuming = true
    zcodeClaimError = ''
    try {
      const res = await api.claimZcodePlan(conn.id, plan.planId)
      if (!res?.claimed) {
        zcodeClaimError = res?.message || 'Failed to claim the ZCode plan.'
        return
      }
      zcodeClaimConn = null
      zcodeClaimList = []
      // The claimed grant shows up as a new quota row, so re-read usage.
      await onQuotaRefresh(conn.id, conn.provider)
    } catch (err) {
      zcodeClaimError = err instanceof Error ? err.message : 'Failed to claim the ZCode plan.'
    } finally {
      zcodeClaimConsuming = false
    }
  }
</script>

{#if resetCreditConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px]"
      onclick={closeResetCredits}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Redeem a {resetCreditConn?.provider === 'claude' ? 'Claude' : 'Codex'} reset credit</h2>
        <button
          type="button"
          onclick={closeResetCredits}
          disabled={resetCreditConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if resetCreditConfirming && resetCreditPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Redeem this reset credit?</p>
              <p class="mt-1 text-sm text-text-muted">{getResetCreditConfirmation(resetCreditPending)}</p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">{getResetCreditWindowTitle(resetCreditPending)}</p>
          {#if getCodexResetCreditExpiryLabel(resetCreditPending.expiresAt).relative}
            <p class="mt-0.5 text-[11px] text-text-muted">
              Expires in {getCodexResetCreditExpiryLabel(resetCreditPending.expiresAt).relative}
            </p>
          {/if}
        </div>
        {#if resetCreditError}
          <p class="mt-3 text-xs text-red-500">{resetCreditError}</p>
        {/if}
      {:else}
      <p class="text-xs text-text-muted mb-4">
        Redeeming a credit resets the {resetCreditConn?.provider === 'claude' ? 'Claude' : 'Codex'} usage window immediately instead of waiting for the
        countdown to run out.
      </p>

      {#if resetCreditLoading}
        <p class="text-sm text-text-muted py-4 text-center">Loading reset credits…</p>
      {:else if resetCreditError && resetCreditList.length === 0}
        <p class="text-sm text-red-500 py-4 text-center">{resetCreditError}</p>
      {:else if resetCreditList.length === 0 && resetCreditCount > 0}
        <p class="text-sm text-text-muted py-4 text-center">
          Credit details are currently unavailable. Refresh and try again.
        </p>
      {:else if resetCreditList.length === 0}
        <p class="text-sm text-text-muted py-4 text-center">No reset credits are available on this account.</p>
      {:else}
        <div class="space-y-2 max-h-64 overflow-y-auto">
          {#each resetCreditList as credit, index (credit.selectionToken)}
            <div
              class="flex flex-col gap-3 rounded-lg border px-3 py-2.5 sm:flex-row sm:items-center {resetCreditSelected ===
              credit.selectionToken
                ? 'border-primary/40 bg-primary/5'
                : 'border-border-subtle'}"
            >
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium text-text-main">
                  {getResetCreditWindowTitle(credit)}
                  {#if index === 0}
                    <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                  {/if}
                </span>
                {#if getCodexResetCreditExpiryLabel(credit.expiresAt).relative}
                  <span class="block text-[11px] text-text-muted">
                    Expires in {getCodexResetCreditExpiryLabel(credit.expiresAt).relative} · {getCodexResetCreditExpiryLabel(credit.expiresAt).absolute}
                  </span>
                {:else}
                  <span class="block text-[11px] text-text-muted">No expiry date</span>
                {/if}
                {#if credit.description}
                  <span class="block text-[11px] text-text-subtle mt-0.5">{credit.description}</span>
                {/if}
              </span>
              <button
                type="button"
                onclick={() => requestResetCredit(credit)}
                disabled={resetCreditConsuming}
                class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
              >
                Redeem
              </button>
            </div>
          {/each}
        </div>

        {#if resetCreditError}
          <p class="mt-3 text-xs text-red-500">{resetCreditError}</p>
        {/if}
      {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if resetCreditConfirming && resetCreditPending}
          <button
            type="button"
            onclick={backToResetCreditList}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmResetCredit}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {resetCreditConsuming ? 'Redeeming…' : 'Redeem credit'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeResetCredits}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}

{#if glmResetCardConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px]"
      onclick={closeGlmResetCards}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Redeem a GLM reset card</h2>
        <button
          type="button"
          onclick={closeGlmResetCards}
          disabled={glmResetCardConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if glmResetCardConfirming && glmResetCardPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Redeem this reset card?</p>
              <p class="mt-1 text-sm text-text-muted">
                This will immediately reset your GLM quota window. The card will be consumed permanently.
              </p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">
            {glmResetCardPending.type === 'FIVE_HOUR' ? '5-Hour Reset' : 'Weekly Reset'}
          </p>
          <p class="mt-0.5 text-[11px] text-text-muted">
            Expires {new Date(glmResetCardPending.expiresAt).toLocaleString()}
          </p>
        </div>
        {#if glmResetCardError}
          <p class="mt-3 text-xs text-red-500">{glmResetCardError}</p>
        {/if}
      {:else}
      <p class="text-xs text-text-muted mb-4">
        Redeeming a card resets the GLM usage window immediately instead of waiting for the
        countdown to run out. FIVE_HOUR cards reset the 5-hour window; WEEK cards reset the weekly quota.
      </p>

      {#if glmResetCardLoading}
        <p class="text-sm text-text-muted py-4 text-center">Loading reset cards…</p>
      {:else if glmResetCardError && glmResetCardList.length === 0}
        <p class="text-sm text-red-500 py-4 text-center">{glmResetCardError}</p>
      {:else if glmResetCardList.length === 0 && glmResetCardCount > 0}
        <p class="text-sm text-text-muted py-4 text-center">
          Card details are currently unavailable. Refresh and try again.
        </p>
      {:else if glmResetCardList.length === 0}
        <p class="text-sm text-text-muted py-4 text-center">No reset cards are available on this account.</p>
      {:else}
        <div class="space-y-2 max-h-64 overflow-y-auto">
          {#each glmResetCardList as credit, index (credit.recordId)}
            <div
              class="flex flex-col gap-3 rounded-lg border px-3 py-2.5 sm:flex-row sm:items-center {glmResetCardSelected ===
              credit.recordId
                ? 'border-primary/40 bg-primary/5'
                : 'border-border-subtle'}"
            >
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium text-text-main">
                  {credit.type === 'FIVE_HOUR' ? '5-Hour Reset' : 'Weekly Reset'}
                  {#if index === 0}
                    <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                  {/if}
                </span>
                <span class="block text-[11px] text-text-muted">
                  Expires {new Date(credit.expiresAt).toLocaleString()}
                </span>
              </span>
              <button
                type="button"
                onclick={() => requestGlmResetCard(credit)}
                disabled={glmResetCardConsuming}
                class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
              >
                Redeem
              </button>
            </div>
          {/each}
        </div>

        {#if glmResetCardError}
          <p class="mt-3 text-xs text-red-500">{glmResetCardError}</p>
        {/if}
      {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if glmResetCardConfirming && glmResetCardPending}
          <button
            type="button"
            onclick={backToGlmResetCardList}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmGlmResetCard}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {glmResetCardConsuming ? 'Redeeming…' : 'Redeem card'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeGlmResetCards}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}

{#if zcodeClaimConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px]"
      onclick={closeZcodeClaims}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Claim a ZCode plan</h2>
        <button
          type="button"
          onclick={closeZcodeClaims}
          disabled={zcodeClaimConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if zcodeClaimConfirming && zcodeClaimPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Claim this plan?</p>
              <p class="mt-1 text-sm text-text-muted">
                The grant is added to this account once. This cannot be undone.
              </p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">{zcodeClaimPending.name}</p>
          <p class="mt-0.5 text-[11px] text-text-muted">
            {formatZcodeTokens(zcodeClaimPending.totalTokens)} tokens
            {zcodeClaimPending.allowanceDay ? 'per day' : 'one-time'}
          </p>
          {#if zcodeClaimPending.description}
            <p class="mt-0.5 text-[11px] text-text-subtle">{zcodeClaimPending.description}</p>
          {/if}
        </div>
        {#if zcodeClaimError}
          <p class="mt-3 text-xs text-red-500">{zcodeClaimError}</p>
        {/if}
      {:else}
        <p class="text-xs text-text-muted mb-4">
          These plans are offered to this account right now. Claiming adds the grant to your ZCode
          quota immediately.
        </p>

        {#if zcodeClaimLoading}
          <p class="text-sm text-text-muted py-4 text-center">Loading claimable plans…</p>
        {:else if zcodeClaimError && zcodeClaimList.length === 0}
          <p class="text-sm text-red-500 py-4 text-center">{zcodeClaimError}</p>
        {:else if zcodeClaimList.length === 0}
          <p class="text-sm text-text-muted py-4 text-center">No claimable plans are available on this account.</p>
        {:else}
          <div class="space-y-2 max-h-64 overflow-y-auto">
            {#each zcodeClaimList as plan, index (plan.planId)}
              <div class="flex flex-col gap-3 rounded-lg border border-border-subtle px-3 py-2.5 sm:flex-row sm:items-center">
                <span class="min-w-0 flex-1">
                  <span class="block text-sm font-medium text-text-main">
                    {plan.name}
                    {#if index === 0}
                      <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                    {/if}
                  </span>
                  <span class="block text-[11px] text-text-muted">
                    {formatZcodeTokens(plan.totalTokens)} tokens
                    {plan.allowanceDay ? `· ${formatZcodeTokens(plan.allowanceDay)}/day` : '· one-time'}
                  </span>
                  {#if plan.description}
                    <span class="block text-[11px] text-text-subtle mt-0.5">{plan.description}</span>
                  {/if}
                </span>
                <button
                  type="button"
                  onclick={() => requestZcodeClaim(plan)}
                  disabled={zcodeClaimConsuming}
                  class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
                >
                  Claim
                </button>
              </div>
            {/each}
          </div>

          {#if zcodeClaimError}
            <p class="mt-3 text-xs text-red-500">{zcodeClaimError}</p>
          {/if}
        {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if zcodeClaimConfirming && zcodeClaimPending}
          <button
            type="button"
            onclick={backToZcodeClaimList}
            disabled={zcodeClaimConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmZcodeClaim}
            disabled={zcodeClaimConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {zcodeClaimConsuming ? 'Claiming…' : 'Claim plan'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeZcodeClaims}
            disabled={zcodeClaimConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}
