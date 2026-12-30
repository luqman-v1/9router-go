export interface DatabaseStats {
  databaseSizeBytes: number
  reclaimableBytes: number
  requestDetailsCount: number
  usageHistoryCount: number
  usageHistoryOldestTimestamp?: string
  usageHistoryNewestTimestamp?: string
}

export interface PruneUsageResult {
  success: boolean
  dryRun: boolean
  wouldDelete?: number
  pruned?: number
  carriedTokens?: number
  cutoff: string
}
// Typed API client for 9router-go Native Dashboard

export interface ProviderConnection {
  id: string
  usageEligible?: boolean
  provider: string
  authType: string
  name: string | null
  email: string | null
  priority: number | null
  isActive: number // 1 or 0
  data: string // JSON string
  createdAt: string
  updatedAt: string
  /** The connection's own default model (data JSON `defaultModel`). */
  defaultModel?: string
  /** Masked hint of the stored credential; the raw secret is never listed. */
  apiKeyMasked?: string
  testStatus?: string | null
  lastError?: string | null
  lastErrorModel?: string | null
  lastErrorSource?: 'chat' | null
  displayName?: string | null
  assignedModel?: string | null
  mediaEnabled?: boolean
  isMediaActive?: boolean
  disabledKinds?: string[]
  /** Operator flag: keep serving while the account-scoped rate-limit cooldown is active. */
  ignoreRateLimit?: boolean
  providerSpecificData?: {
    assignedModel?: string | null
    disabledKinds?: string[]
    mediaEnabled?: boolean
    isMediaActive?: boolean
    [key: string]: unknown
  }
}

export interface Combo {
  id: string
  name: string
  kind: string | null
  models: string // JSON array string
  strategy: string
  createdAt: string
  updatedAt: string
  /** Raw JSON of the combo's smart rules. Absent means the combo has none. */
  matchRules?: string
  /** Combo-specific system prompt; unset falls back to the global custom prompt. */
  customPrompt?: string
  /** Derived server-side: the members the rules currently own. */
  autoMembers?: string[]
}

/** One smart-select rule: a pattern plus the membership it currently owns. */
export interface SmartRule {
  id: string
  pattern: string
  mode: 'glob' | 'keyword' | 'regex'
  effect: 'include' | 'exclude'
  enabled: boolean
  /** 0 means unlimited. */
  maxMembers: number
  allKinds: boolean
  resolved?: string[]
  excluded?: string[]
}

/** What one rule would contribute, as the preview endpoint reports it. */
export interface SmartRulePreview {
  id: string
  matched: number
  applied: number
  capped: boolean
}

/** The dry run of a rule list against the live model set. */
export interface ComboRulesPreview {
  combo: string
  candidates: number
  models: string[]
  added: string[]
  removed: string[]
  rules: SmartRulePreview[]
}
/** Resolved server-side capabilities for one catalog model. */
export interface ModelCaps {
  vision: boolean
  search: boolean
  reasoning: boolean
  /** Uncensored / unrestricted — accepts prompts a filtered model refuses. */
  jailbreak: boolean
  contextWindow: number
  maxOutput: number
  /** Selectable thinking levels, or empty for a model without reasoning. */
  thinkingLevels: string[]
  free?: boolean
}

/** One model row on the Models page. */
export interface ModelInventoryEntry {
  id: string
  name?: string
  custom?: boolean
  disabled: boolean
}

/**
 * One provider group on the Models page. `provider` is the storage alias the
 * disabledModels list is written under — the same key the provider detail page
 * uses, so both surfaces edit one list.
 */
export interface ModelInventoryProvider {
  provider: string
  id: string
  /** "combos" for the synthetic combo group; absent for a provider group. */
  kind?: 'combos' | string
  label?: string
  connected: boolean
  active: boolean
  models: ModelInventoryEntry[]
}

/** Pre-flight verdict from GET /api/models/route-check. */
export interface ModelRouteCheck {
  routable: boolean
  provider?: string
  reason?: 'no_active_connection' | 'unresolved' | string
}

/**
 * A model the gateway has confirmed is gone upstream.
 *
 * `status` is "gone" when a live request drew an HTTP 410 naming the model,
 * "retired" when a catalogue sync found it absent from a complete list, and
 * "cooldown" when a live failure marked it temporarily unavailable for a
 * fixed window (5 minutes). A cooldown is transient: it never overwrites a
 * permanent "gone" or "retired" record, and it lapses on its own.
 */
export interface ModelDeprecation {
  provider: string
  model: string
  status: 'gone' | 'retired' | 'cooldown' | ''
  message?: string
  /** The upstream's own replacement, when it named one. */
  successor?: string
  detectedAt?: string
  /** RFC3339 UTC. Only set for status "cooldown"; the badge lapses after it. */
  cooldownUntil?: string
}

/** Deprecations keyed "<provider>/<model>" — the same key a combo entry uses. */
export type ModelDeprecationMap = Record<string, ModelDeprecation>

export interface APIKey {
  id: string
  /**
   * The stored secret. Empty for a caller authenticated with an engine client
   * key, and for rows created before #199, whose plaintext was hashed away and
   * cannot be recovered — the UI falls back to `keyDisplay` in both cases.
   */
  key: string
  name: string | null
  /**
   * Operator-facing free-text note on the key (#2626). Empty or null when
   * unset; the server trims it and stores a blank one as cleared.
   */
  note?: string | null
  machineId: string | null
  isActive: number
  createdAt: string
  /** Masked secret, same length as the key itself, e.g. `sk-6••008f`. Always present. */
  keyDisplay?: string
  /** Rate limits. 0 means unlimited. */
  rateLimitRpm?: number
  rateLimitRph?: number
  rateLimitRpd?: number
  rateLimitTpm?: number
  rateLimitConcurrency?: number
  /** Lifetime prompt+completion token budget. 0 means unlimited. */
  tokenQuota?: number
  /** Context window one request from this key may use, in tokens. 0 means the model's own window. */
  contextLimit?: number
  /** Spend recorded against tokenQuota since the budget was last reset (#365). */
  usedTokens?: number
  /** How long a request waits for a free concurrency slot, in ms. 0 uses the server default. */
  queueTimeoutMs?: number
  /** RFC3339 UTC. Empty means the key never expires. */
  expiresAt?: string
  lastUsedAt?: string
  usedCount?: number
  /** Free-form JSON object, e.g. { customerId, priceCents }. */
  metadata?: string
  /** Plan template this key inherits from. Empty means no plan. */
  planId?: string
  /** Per-period cost budget, in integer USD micros (1e-6 of a dollar). 0 means no cost limit. */
  limitMicros?: number
  /** Per-period token budget. 0 means no token limit. */
  limitTokens?: number
  /** Window the budget resets on. Empty means monthly — the engine's default. */
  budgetPeriod?: PlanPeriod
  /** Warn at this percentage of the period budget, 0-100. 0 means no warning. */
  alertPct?: number
  /** True when exhausted requests are refused with 402; false when they only carry a warning header. */
  hardCutoff?: boolean
}

export interface APIKeyPolicy {
  rateLimitRpm?: number
  rateLimitRph?: number
  rateLimitRpd?: number
  rateLimitTpm?: number
  rateLimitConcurrency?: number
  /** Lifetime token budget. 0 means unlimited. */
  tokenQuota?: number
  /** Context window one request from this key may use, in tokens. 0 means the model's own window. */
  contextLimit?: number
  /** Concurrency queue timeout in ms. 0 uses the server default. */
  queueTimeoutMs?: number
  expiresAt?: string
  metadata?: string
  /** Renames the key. An empty string clears the stored name. */
  name?: string
  /**
   * Operator-facing free-text note. Always sent as a string — empty clears
   * the stored note, because the server reads a missing field as "leave it
   * alone" and null would leave the note in place.
   */
  note?: string
  /** Plan template to inherit. An empty string detaches the key. */
  planId?: string
/**
   * Per-period cost budget, in integer USD micros (1e-6 of a dollar). Always send
   * a number: the server treats an omitted field as "keep stored value" and an
   * explicit 0 as "disable", so 0 is how the operator clears a cost limit.
   */
  limitMicros?: number
  /** Per-period token budget. 0 means no token limit. */
  limitTokens?: number
  /** Window the budget resets on: "daily" | "weekly" | "monthly" | "total". Always sent; empty means monthly. */
  budgetPeriod?: string
  /** Warn at this percentage of the period budget, 0-100. 0 means no warning. */
  alertPct?: number
  /** True when exhausted requests are refused with 402; false when they only carry a warning header. */
  hardCutoff?: boolean
  /** Model allowlist, in the shape the policy route writes it whole.
   *  `restricted` accompanies `allow`: an omitted flag means "unrestricted", so
   *  sending only `allow` does not restrict a key. */
  access?: { restricted?: boolean; allow: string[] }
}

/**
 * A key's period budget as the budget engine sees it: the ceiling, what has
 * already been spent against it in the open window, and where the two stand
 * relative to each other.
 */
export interface ApiKeyBudget {
  id: string
  /** Cost ceiling for the open window, integer USD micros. 0 means no cost limit. */
  limitMicros: number
  /** Token ceiling for the open window. 0 means no token limit. */
  limitTokens: number
  /** Window the numbers reset on. */
  period: PlanPeriod
  /** Warning threshold, 0-100. 0 means no warning. */
  alertPct: number
  /** True when exhausted requests are refused with 402; false when they only carry a warning header. */
  hardCutoff: boolean
  /** A budget is armed when at least one axis has a nonzero ceiling. */
  armed: boolean
  /** Spend recorded in the open window, integer USD micros. */
  spentMicros: number
  /** Spend recorded in the open window, tokens. */
  spentTokens: number
  /** What is left on each axis before the window resets. */
  remainingMicros: number
  remainingTokens: number
  /** RFC3339 UTC. Empty for the "total" period, which never resets. */
  resetAt: string
  /** "ok", "approaching" (past alertPct) or "exhausted". */
  status: 'ok' | 'approaching' | 'exhausted'
  /** Present when spend cannot be measured — e.g. a key whose secret was hashed away. */
  note?: string
}
/** A reusable policy template (F-3). Keys inherit its limits as defaults. */
export interface Plan {
  id: string
  name: string
  description: string
  limitMicros: number
  limitTokens: number
  rpmLimit: number
  tpmLimit: number
  rphLimit: number
  rpdLimit: number
  concurrencyLimit: number
  period: PlanPeriod
  alertPct: number
  hardCutoff: boolean
  allowedModels: string[]
  createdAt: string
  updatedAt: string
}

export type PlanPeriod = 'daily' | 'weekly' | 'monthly' | 'total'

/** A plan write. Omitted fields keep their stored value on update. */
export type PlanInput = Partial<Omit<Plan, 'id' | 'createdAt' | 'updatedAt'>>

export interface GuardrailPolicy {
  id: string
  tenantId: string
  scope: string
  scopeId: string
  name: string
  enabled: boolean
  config: string
  createdAt: string
  updatedAt: string
}

export interface LoginLockout {
  ip: string
  fails: number
  lockLevel: number
  lockUntil: string
  lastFailAt: string
}

/** One ranked client IP on the spam ranking (issue #2661). */
export interface SpamIPRow {
  rank: number
  ip: string
  country: string
  flag: string
  requests: number
  errors: number
  rate429: number
  uniqueKeys: number
  keys: string[]
  firstSeen: string
  lastSeen: string
}

/** One ranked masked client key on the spam ranking. */
export interface SpamKeyRow {
  rank: number
  apiKeyMasked: string
  requests: number
  errors: number
  rate429: number
  uniqueIps: number
  firstSeen: string
  lastSeen: string
}

export interface SpamTotals {
  requests: number
  errors: number
  rate429: number
  uniqueIps: number
  uniqueKeys: number
}

/** One per-request row of the spam capture's recent log. Masked keys only. */
export interface SpamRecentRow {
  timestamp: string
  clientIp: string
  country: string
  flag: string
  apiKeyMasked: string
  status: string
  statusCode: number
}

export interface BlockedIPEntry {
  ip: string
  country: string
  blockedAt: string
  reason: string
  blockedBy: string
}

export type SpamPeriod = '24h' | '7d' | '30d' | 'all'

export interface SpamRankingResponse {
  period: SpamPeriod
  byIp: SpamIPRow[]
  byKey: SpamKeyRow[]
  totals: SpamTotals
  recent: SpamRecentRow[]
  blocked: BlockedIPEntry[]
}


export interface GuardrailLog {
  id: string
  tenantId: string
  apiKeyId?: string
  provider?: string
  model?: string
  detector: string
  direction: string
  action: string
  severity?: string
  reason?: string
  findings?: string
  createdAt: string
}

/** Read-only trigger statistics: one total per detector over the window. */
export interface GuardrailStats {
  days: number
  totals: Record<string, number>
}

export interface VaultStatus {
  enabled: boolean
  sealedCount: number
  plaintextCount: number
}

export interface ProviderStrategyConfig {
  proxyPoolId?: string
  rotateStrategy?: string
  strictModelAssignment?: boolean
  [key: string]: unknown
}

export interface Settings {
  appName?: string
  appLogoUrl?: string
  requireApiKey?: boolean
  appDescription?: string
  appTagline?: string
  loginLogo?: string
  trayAppName?: string
  trayIcon?: string
  tunnelDashboardAccess?: boolean
  tunnelWatchdogEnabled?: boolean
  tailscaleWatchdogEnabled?: boolean
  hideUnusedTunnel?: boolean
  tunnelWorkerUrl?: string
  rtkEnabled?: boolean
  rtkMode?: 'simple' | 'advance' | string
  rtkIntensity?: 'minimal' | 'standard' | 'aggressive' | string
  rtkMaxLines?: number
  rtkMaxChars?: number
  rtkDeduplicate?: boolean
  rtkCategories?: Record<string, boolean>
  rtkFilters?: Record<string, boolean>
  rtkRawRetention?: 'never' | 'failures' | 'always' | string
  /** Folds a tool result that repeats an identical earlier one in the same conversation. */
  toolDedupEnabled?: boolean
  /**
   * Context compaction: folds tool outputs behind the protected head and tail
   * of the conversation into head/tail stubs once the request outgrows the
   * serving model's context budget.
   */
  compactEnabled?: boolean
  /**
   * Safe deterministic cleanup: merges blank-line runs and strips trailing
   * line whitespace (fenced code stays byte-identical) and drops a later
   * system/developer message equal to an earlier one.
   */
  safeCleanupEnabled?: boolean
  cavemanEnabled?: boolean
  cavemanMode?: 'simple' | 'advance' | string
  cavemanLevel?: string
  cavemanAutoClarity?: boolean
  cavemanLanguage?: string
  cavemanInputMode?: boolean
  cavemanPreserveKeywords?: string
  ponytailEnabled?: boolean
  ponytailLevel?: string
  adhdEnabled?: boolean
  adhdLevel?: string
  headroomEnabled?: boolean
  headroomAutostart?: boolean
  headroomEngine?: 'builtin' | 'external'
  headroomUrl?: string
  headroomTimeoutMs?: number
  headroomKompress?: boolean
  /** Qoder / Qoder CN daily-credit check-in. */
  qoderCheckin?: boolean
  /** MiniMax Code daily check-in (每日签到). */
  minimaxCheckin?: boolean
  semanticCacheEnabled?: boolean
  /**
   * Exact-match response cache: a byte-identical request is answered from the
   * gateway without a provider call. Independent of the semantic cache — no
   * similarity matching, only identity.
   */
  promptCacheEnabled?: boolean
  semanticCacheTTL?: number
  // Prompt-cache window 9router pins on Claude head anchors: "5m" (default) or "1h".
  claudeCacheTtl?: '5m' | '1h'
  semanticCacheMaxEntries?: number
  autoUpdate?: boolean
  /** Dashboard security & SSO (profile page, Next parity). */
  requireLogin?: boolean
  hasPassword?: boolean
  authMode?: string
  ssoType?: string
  oidcIssuerUrl?: string
  oidcClientId?: string
  /**
   * OIDC client secret for confidential clients. The server strips it from
   * GET /api/settings responses, so it is write-only here: the form never
   * pre-fills it and only sends it when the operator typed a new value.
   */
  oidcClientSecret?: string
  oidcScopes?: string
  oidcLoginLabel?: string
  samlEntryPoint?: string
  samlIssuer?: string
  samlCert?: string
  samlLoginLabel?: string
  samlAttributeEmail?: string
  samlAttributeName?: string
  /** Routing and network preferences (profile page). */
  fallbackStrategy?: string
  comboStrategy?: string
  stickyRoundRobinLimit?: number
  comboStickyRoundRobinLimit?: number
  /** Serve requests from the account that frees up first when all are cooling down. */
  forceFallback?: boolean
  enableObservability?: boolean
  /** Global system prompt: prefix leads the system prompt, suffix ends it. */
  systemPromptEnabled?: boolean
  systemPromptPrefix?: string
  systemPromptSuffix?: string
  outboundProxyEnabled?: boolean
  outboundProxyUrl?: string
  outboundNoProxy?: string
  providerStrategies?: Record<string, ProviderStrategyConfig>
  /**
   * Codex plan order: rank eligible Codex connections by the operator's tier
   * list before the manual `priority` order. Off by default; the stored
   * priority rows are never rewritten (internal/handlers/chat/codex_plan_order.go).
   */
  codexPlanOrderEnabled?: boolean
  codexPlanOrderTiers?: string[]
  /**
   * Sidebar layout: the entry ids the operator hid, and the arrangement they
   * moved the entries into. The canonical id list lives in web/src/lib/nav.ts;
   * the server only checks the shape
   * (internal/handlers/dashboard/navvisibility.go).
   */
  navVisibility?: { hidden?: string[]; order?: string[] }
  /**
   * Display currency for every cost surface. Costs themselves are stored in USD;
   * see web/src/lib/currency.ts for the catalog and the formatting rules.
   */
  displayCurrency?: {
    code?: string
    rates?: Record<string, number>
    showBoth?: boolean
    updatedAt?: string
  }
  [key: string]: unknown
}

/**
 * One provider's outbound header overrides. `builtinHeaders` is what the
 * registry already sends on this provider's requests; `blockedHeaders` is the
 * set an override may never carry (credentials, framing, destination), so the
 * UI can disable those fields instead of discovering them through a 400.
 */
export interface ProviderOverridesResponse {
  provider: string
  headers: Record<string, string>
  builtinHeaders: Record<string, string>
  blockedHeaders: string[]
}

/** One editable capability field, as the server describes it. */
export interface ModelCapsField {
  key: string
  label: string
  desc: string
  type: 'boolean' | 'number'
}

/**
 * The per-model capability editor's payload. `capsOverride` holds only what the
 * operator pinned (absent key = Auto); `detected` is what the gateway currently
 * resolves, so an Auto field shows the real number rather than a placeholder.
 */
export interface ModelCapsOverrideResponse {
  provider: string
  model: string
  capsOverride: Record<string, boolean | number>
  detected: Record<string, unknown>
  fields: ModelCapsField[]
  maxTokens: number
}

export interface TunnelStatusResponse {
  tunnel?: {
    enabled?: boolean
    settingsEnabled?: boolean
    tunnelUrl?: string
    publicUrl?: string
    running?: boolean
    state?: string
    /** An enable is in flight; a second start would 409. */
    reconnecting?: boolean
    mode?: string
    shortId?: string
    customDomain?: string
    token?: string
    cfApiToken?: string
    previousUrl?: string
    rotatedAt?: string
    workerUrl?: string
    reachable?: boolean
    everReachable?: boolean
    connectingLabel?: string
  }
  tailscale?: {
    enabled?: boolean
    settingsEnabled?: boolean
    tunnelUrl?: string
    running?: boolean
    loggedIn?: boolean
    installed?: boolean
    reachable?: boolean
    everReachable?: boolean
    authUrl?: string
    authMode?: string
    authKey?: string
    statusText?: string
    repairTunnelOrigin?: boolean
  }
  download?: {
    downloading?: boolean
    progress?: number
  }
}

// --- Hermes per-profile configuration (upstream decolua/9router#4660) ---

/** One Hermes profile as reported by `GET /api/cli-tools/hermes-profiles`. */
export interface HermesProfile {
  name: string
  dir: string
  isDefault: boolean
  displayName: string | null
  command: string
  alias: string | null
  model: string | null
  baseUrl: string | null
  has9Router: boolean
}

export interface HermesProfilesResponse {
  profiles: HermesProfile[]
}

/** The top-level `model:` block of `~/.hermes/config.yaml`. */
export interface HermesModelBlock {
  default: string
  provider: string
  base_url: string
  api_key: string
}

/** The top-level `delegation:` block. */
export interface HermesDelegationBlock {
  model: string
  provider: string
  base_url: string
}

/** One entry of the `auxiliary:` map, keyed by role id. */
export interface HermesAuxRole {
  model: string
  provider: string
  base_url: string
}

export interface HermesSettings {
  model: HermesModelBlock | null
  delegation: HermesDelegationBlock | null
  auxiliary: Record<string, HermesAuxRole>
}

export interface HermesSettingsResponse {
  installed: boolean
  profile?: { name: string; dir: string; isDefault: boolean }
  settings: HermesSettings | null
  has9Router?: boolean
  configPath?: string
  message?: string
}

/** One `{ role, model }` pair in an apply payload. `default` is the main block. */
export interface HermesSelection {
  role: string
  model: string
}

export interface HermesApplyPayload {
  profile?: string
  baseUrl: string
  apiKey?: string | null
  model?: string
  selections?: HermesSelection[]
  applyToAll?: boolean
}

export interface HermesApplyResult {
  profile: string
  status: 'updated' | 'skipped' | 'failed'
  reason?: string
}

export interface HermesApplyResponse {
  success: boolean
  bulk?: boolean
  results?: HermesApplyResult[]
  updated?: number
  skipped?: number
  message?: string
  error?: string
  profile?: { name: string; dir: string; isDefault: boolean }
  configPath?: string
}

export interface HermesResetResponse {
  success: boolean
  profile?: string
  removed?: { model: boolean; delegation: boolean; auxiliary: string[] }
  kept?: string[]
  message?: string
  error?: string
}

export type * from './types_cli'

// Chaos Mode (OmniRoute parity): fan one task out to the selected providers
// and compare the answers.
export interface ChaosProviderOverride {
  providerId: string
  modelId?: string
  enabled?: boolean
}

export interface ChaosConfig {
  enabled: boolean
  defaultMode: 'parallel' | 'collaborative'
  providerOverrides: ChaosProviderOverride[]
  systemPrompt?: string
  timeoutMs: number
  maxTokens: number
}

export interface ChaosRunInput {
  task: string
  providers?: string[]
  mode?: 'parallel' | 'collaborative'
  systemPrompt?: string
  maxTokens?: number
}

export interface ChaosModelResult {
  providerId: string
  providerName: string
  modelId: string
  status: 'success' | 'error' | 'skipped'
  content: string | null
  error?: string
  durationMs: number
}

export interface ChaosRunResult {
  task: string
  mode: 'parallel' | 'collaborative'
  startedAt: string
  totalProviders: number
  totalResults: number
  models: ChaosModelResult[]
  summary?: string
}

// Trust inbox (issue #2664): one durable operator-visible event the bell reads.
export interface TrustEvent {
  id: number
  kind: string
  level: string
  subject: string | null
  title: string
  detail: string | null
  createdAt: string
  read: boolean
}

export interface NotificationsList {
  events: TrustEvent[]
  unread: number
}

export interface NotificationActionResult {
  ok: boolean
  cleared?: number
  id?: number
}
