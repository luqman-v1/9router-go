<script lang="ts">
  import { Sliders } from 'lucide-svelte'
  import Card from '../../lib/ui/Card.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'

  interface Props {
    fallbackStrategy: string
    stickyRoundRobinLimit: number
    comboStrategy: string
    comboMemberAttemptCap: number
    totalRequestTimeoutMs: number
    forceFallback: boolean
    qoderCheckin: boolean
    minimaxCheckin: boolean
    autoclawCheckin: boolean
    codexPlanOrderEnabled: boolean
    codexPlanOrderTiers: string[]
    onDirty?: () => void
  }

  let {
    fallbackStrategy = $bindable(),
    stickyRoundRobinLimit = $bindable(),
    comboStrategy = $bindable(),
    comboMemberAttemptCap = $bindable(),
    totalRequestTimeoutMs = $bindable(),
    forceFallback = $bindable(),
    qoderCheckin = $bindable(),
    minimaxCheckin = $bindable(),
    autoclawCheckin = $bindable(),
    codexPlanOrderEnabled = $bindable(),
    codexPlanOrderTiers = $bindable(),
    onDirty,
  }: Props = $props()

  function markUnsaved() {
    onDirty?.()
  }
</script>

    <!-- SECTION 4: Routing Strategy & Limits -->
    <Card padding="md" class="space-y-4">
      <div class="flex items-center gap-2 pb-2 border-b border-border">
        <Sliders class="w-4 h-4 text-brand-500" />
        <h2 class="text-sm font-bold text-text-main">Default Routing Strategy</h2>
      </div>

      <div class="space-y-3 text-xs">
        <div class="space-y-1">
          <label for="fallback-strat" class="block font-semibold text-text-main">Connection Fallback Strategy</label>
          <select
            id="fallback-strat"
            bind:value={fallbackStrategy}
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs text-text-main focus:outline-none focus:border-brand-500"
          >
            <option value="failover">Failover (Try next on error/rate-limit)</option>
            <option value="round-robin">Round Robin (Distribute requests across all connections)</option>
            <option value="least-busy">
              Least Busy (Send each request to the least-loaded connection)
            </option>
            <option value="sticky-round-robin">Sticky Round-Robin (Keep active connection up to limit)</option>
          </select>
        </div>

        {#if fallbackStrategy === 'sticky-round-robin'}
          <div class="space-y-1">
            <label for="sticky-limit" class="block font-semibold text-text-main">Sticky Request Limit</label>
            <input
              id="sticky-limit"
              type="number"
              bind:value={stickyRoundRobinLimit}
              min="1"
              max="100"
              class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs font-mono text-text-main focus:outline-none focus:border-brand-500"
            />
            <p class="text-[11px] text-text-subtle">
              Number of consecutive requests routed to the same credential before rotating.
            </p>
          </div>
        {/if}

        <div class="space-y-1">
          <label for="combo-strat" class="block font-semibold text-text-main">Combo Routing Mode</label>
          <select
            id="combo-strat"
            bind:value={comboStrategy}
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs text-text-main focus:outline-none focus:border-brand-500"
          >
            <option value="first-model">First Model (Always try primary model first)</option>
            <option value="round-robin">Round Robin (Rotate starting model)</option>
          </select>
        </div>

        <div class="space-y-1">
          <label for="combo-member-cap" class="block font-semibold text-text-main"
            >Combo Member Attempt Cap</label
          >
          <input
            id="combo-member-cap"
            type="number"
            bind:value={comboMemberAttemptCap}
            min="0"
            max="10"
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs font-mono text-text-main focus:outline-none focus:border-brand-500"
          />
          <p class="text-[11px] text-text-subtle">
            How many failed accounts one combo member may spend before the combo moves to its
            next model. <strong>0 (default) means off</strong>: the member tries every account it
            has. <strong>3</strong> is the suggested value when you turn it on. Values are
            capped at 10, which is the most the member loop will ever try.
          </p>
        </div>

        <div class="space-y-1">
          <label for="total-request-timeout" class="block font-semibold text-text-main"
            >Total Request Timeout (ms)</label
          >
          <input
            id="total-request-timeout"
            type="number"
            bind:value={totalRequestTimeoutMs}
            min="0"
            step="1000"
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs font-mono text-text-main focus:outline-none focus:border-brand-500"
          />
          <p class="text-[11px] text-text-subtle">
            How long one chat request may run end to end, headers plus body. <strong
              >0 (default) means off.</strong
            > This exists to reclaim a hung upstream, not to cut a slow one: reasoning models
            legitimately stream for many minutes, so keep this well above any real generation.
            A request cut by it fails with HTTP 504.
          </p>
        </div>

        <Toggle
          checked={forceFallback}
          size="sm"
          label="Force Fallback (all accounts cooling down)"
          onChange={(v: boolean) => (forceFallback = v)}
        />
        <p class="text-[11px] text-text-subtle">
          When every account is in cooldown, send the request through the account that
          frees up first instead of failing. Requests can still be rejected upstream.
        </p>

        <Toggle
          checked={qoderCheckin}
          size="sm"
          label="Qoder daily credit check-in"
          onChange={(v: boolean) => (qoderCheckin = v)}
        />
        <p class="text-[11px] text-text-subtle">
          Claim Qoder and Qoder CN daily credits automatically every 30 minutes.
          Last result per account is available at <code>GET /api/qoder/checkins</code>.
        </p>

        <Toggle
          checked={minimaxCheckin}
          size="sm"
          label="MiniMax Code daily check-in"
          onChange={(v: boolean) => (minimaxCheckin = v)}
        />
        <p class="text-[11px] text-text-subtle">
          Claim MiniMax Code daily check-in credits automatically every 30 minutes.
          Last result per account is available at <code>GET /api/minimax/checkins</code>.
        </p>

        <Toggle
          checked={autoclawCheckin}
          size="sm"
          label="AutoClaw daily check-in"
          onChange={(v: boolean) => (autoclawCheckin = v)}
        />
        <p class="text-[11px] text-text-subtle">
          Claim AutoClaw daily sign-in credits automatically every 30 minutes.
          Last result per account is available at <code>GET /api/autoclaw/checkins</code>.
        </p>

        <Toggle
          checked={codexPlanOrderEnabled}
          size="sm"
          label="Codex plan order"
          onChange={(v: boolean) => (codexPlanOrderEnabled = v)}
        />
        <p class="text-[11px] text-text-subtle">
          Rank eligible Codex connections by the tier order below before the manual
          priority order. <strong>Off (default) changes nothing.</strong> While on, it
          replaces the rotation strategy for Codex: tier order instead of round-robin
          spread. Explicit pins and session affinity still win, and stored priorities
          are never rewritten.
        </p>

        {#if codexPlanOrderEnabled}
          <div class="space-y-1">
            <label for="codex-plan-order-tiers" class="block font-semibold text-text-main"
              >Codex tier order (most preferred first)</label
            >
            <input
              id="codex-plan-order-tiers"
              type="text"
              value={codexPlanOrderTiers.join(', ')}
              onchange={(e: Event) => {
                const raw = (e.currentTarget as HTMLInputElement).value
                codexPlanOrderTiers = raw
                  .split(',')
                  .map((t) => t.trim().toLowerCase())
                  .filter((t) => t.length > 0)
                markUnsaved()
              }}
              placeholder="pro, plus, free"
              class="w-full px-3 py-2 rounded-lg bg-bg border border-border text-xs font-mono text-text-main focus:outline-none focus:border-brand-500"
            />
            <p class="text-[11px] text-text-subtle">
              Comma-separated tiers, most preferred first. Known tiers:
              <code>free</code>, <code>plus</code>, <code>pro</code>, <code>team</code>,
              <code>enterprise</code>, <code>edu</code>, and <code>go</code> for accounts
              whose own stored plan says so. Tiers you leave out stay eligible and rank
              after the listed ones, in manual order.
            </p>
          </div>
        {/if}

      </div>
    </Card>
