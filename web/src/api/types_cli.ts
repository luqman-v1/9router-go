// --- CLI Tools Configuration (Claude Code, Codex, OpenCode, Droid, Crush, Kilo, Cline, Pi, OMP) ---
export interface CliToolSettingsResponse {
  tool: string
  installed: boolean
  has9Router?: boolean
  files?: Array<{ path: string; format: string; purpose: string }>
  plan?: Array<{ path: string; purpose: string; removeFile?: boolean; edits?: Array<{ keyPath: string[] }> }>
  currentConfig?: {
    baseUrl?: string
    apiKey?: string
    hasApiKey?: boolean
    model?: string
    tiers?: Record<string, string>
    autoCompactWindow?: string | number
    compactModel?: string
  }
  message?: string
}

export interface CliToolSettingsApplyPayload {
  baseUrl: string
  apiKey?: string
  model?: string
  models?: unknown[]
  tiers?: Record<string, string>
  autoCompactWindow?: string
  /** Claude-only: the model its conversation-compaction turns are served by. Empty removes the override. */
  compactModel?: string
}

export interface CliToolSettingsApplyResponse {
  success: boolean
  tool: string
  changed: boolean
  backups?: string[]
  message?: string
}

export interface HeadroomStatusResponse {
  installed?: boolean
  running?: boolean
  python?: string | null
  localUrl?: boolean
  canStart?: boolean
  managedPid?: number | null
  path?: string | null
  version?: string | null
  extras?: { code?: boolean; ml?: boolean }
  url?: string
  engine?: 'builtin' | 'external'
  error?: string
}

export interface HeadroomExtrasResponse {
  version?: string | null
  extras?: { code?: boolean; ml?: boolean }
  available?: string[]
  log?: string
  error?: string
}

export interface ProxyPool {
  id: string
  name: string
  type: 'http' | 'socks5' | 'vercel' | 'cloudflare' | 'deno' | 'netlify' | string
  proxyUrl?: string
  urls?: string[]
  noProxy?: string
  strictProxy?: boolean
  isActive: boolean
  testStatus?: 'passed' | 'failed' | 'unknown' | string
  latency?: number
  lastTestedAt?: string | null
  boundConnectionCount?: number
  createdAt?: string
  updatedAt?: string
  [key: string]: unknown
}

/** Payload accepted by POST /api/connections (upstream POST /api/providers). */
export interface CreateConnectionPayload {
  id?: string
  provider: string
  authType: string
  name?: string
  displayName?: string
  apiKey?: string
  data?: string
  priority?: number
  testStatus?: 'active' | 'unknown' | string
  proxyPoolId?: string | null
  defaultModel?: string
  /** Operator flag: keep serving while the rate-limit cooldown is active. */
  ignoreRateLimit?: boolean
  providerSpecificData?: Record<string, unknown>
}

/** Result of POST /api/providers/validate. supported=false means this backend
 * has no probe for the provider, so the UI must not claim the key is invalid. */
export interface ValidateProviderResult {
  supported: boolean
  valid: boolean
  error?: string
}

export interface ProviderNode {
  id: string
  type: string
  name: string
  prefix?: string
  apiType?: string
  baseUrl?: string
  /**
   * The custom tail of the provider id, without the "openai-compatible-chat-"
   * literal in front of it. Empty for a node created before the field existed.
   */
  urlSuffix?: string
  /** True when the id tail is the random fallback rather than a chosen value. */
  urlSuffixGenerated?: boolean
  createdAt?: string
  updatedAt?: string
  /**
   * The node's capacity policy plus what it has spent against it. Filled by the
   * list endpoint, so the dashboard never has to make a second call to discover
   * what a node is currently allowed.
   */
  limits?: ProviderNodeLimits
}

/** Availability of a live candidate provider namespace or composed id. */
export interface ProviderNodeFieldAvailability {
  value: string
  status: 'available' | 'taken' | 'invalid' | 'automatic' | 'random'
  reason?: string
  providerId?: string
}

export interface ProviderNodeAvailability {
  prefix: ProviderNodeFieldAvailability
  urlSuffix: ProviderNodeFieldAvailability
}

/**
 * ProviderNodeLimits mirrors the Go side (ProviderNodeLimitsResponse). Live
 * figures (`rpmUsedWindow`, `activeConcurrency`) come from the gateway's own
 * limiter and read 0 when nothing has been metered yet.
 */
export interface ProviderNodeLimits {
  rpm: number
  tpm: number
  concurrency: number
  tokenQuota: number
  queueTimeoutMs: number
  /** Per-wait bound against the node's upstream (issue #2686). 0 inherits the global totalRequestTimeoutMs. */
  upstreamTimeoutMs: number
  quotaResetId: number
  contractExpiresAt?: string
  usedTokens: number
  expired: boolean
  rpmUsedWindow: number
  activeConcurrency: number
  /** Per-period spend budget (issue #2689), USD micros; 0 = no ceiling. */
  costLimitMicros: number
  /** daily | weekly | monthly | total; absent reads as the monthly default. */
  costPeriod?: string
  costAlertPct: number
  costHardCutoff: boolean
  /** The state the dispatch gate enforces right now. */
  budgetSpendMicros: number
  /** ok | approaching | exhausted; absent when no ceiling is set. */
  budgetStatus?: string
  budgetResetAt?: string
}

/**
 * ProviderNodeLimitsPatch is the write side. Every field is optional and an
 * omitted field keeps its stored value — sending `0` is what clears one, and the
 * distinction is the whole reason this is a separate call from updateProviderNode.
 */
export interface ProviderNodeLimitsPatch {
  rpm?: number
  tpm?: number
  concurrency?: number
  tokenQuota?: number
  queueTimeoutMs?: number
  /** Whole-call (non-stream) / per-chunk-gap (stream) bound in ms; 0 inherits the global. */
  upstreamTimeoutMs?: number
  /** RFC3339 or a date (YYYY-MM-DD); "" clears the expiry. */
  contractExpiresAt?: string
  /** USD micros; 0 clears the spend budget. */
  costLimitMicros?: number
  costPeriod?: string
  costAlertPct?: number
  costHardCutoff?: boolean
}

/**
 * CustomModelBatchEntry is one line of a bulk save. Capabilities travel per entry
 * even though the dashboard sends them uniformly for the whole paste (D10): the
 * endpoint stays general, and a caller that already holds per-entry values is not
 * forced to collapse them into one set.
 */
export interface CustomModelBatchEntry {
  id: string
  name?: string
  type?: string
  vision?: boolean
  reasoning?: boolean
  contextWindow?: number
  maxOutput?: number
}

export interface SystemVersionInfo {
  currentVersion: string
  latestVersion?: string
  hasUpdate?: boolean
  downloadUrl?: string
  releaseNotes?: string
  goVersion?: string
  os?: string
  arch?: string
  checkedAt?: string
}
export interface FreebuffInitiateResponse {
  loginUrl: string
  authCode: string
  fingerprintId: string
  fingerprintHash: string
  expiresAt: string
}

export interface FreebuffPollResponse {
  status: 'authorized' | 'pending' | 'expired'
  connectionId?: string
  user?: {
    id?: string
    name?: string
    email?: string
  }
}

export interface ConnectionQuotaInfo {
  used?: number
  total?: number
  resetAt?: string
  remainingPercentage?: number
  remaining?: number
  unlimited?: boolean
  displayName?: string
  name?: string
  modelKey?: string
}

export interface ConnectionUsageResponse {
  plan?: string
  /** Server's own flag: the provider cannot separate the seats behind this label. */
  planAmbiguous?: boolean
  message?: string
  quotas?: Record<string, ConnectionQuotaInfo> | ConnectionQuotaInfo[]
  error?: string
  /** ZCode-only: plans the account may claim right now (e.g. Weekend Build). */
  claimable?: ZcodeClaimablePlan[]
}

// Usage dashboard (Details section): heatmap cells, lifetime cards, node health.
export interface UsageDailyPoint {
  date: string
  requests: number
  tokens: number
  cost: number
}
export interface UsageTopModel {
  model: string
  provider?: string
  tokens: number
}
export interface UsageLifetime {
  totalRequests: number
  totalTokens: number
  peakTokens: number
  peakDate: string
  currentStreak: number
  longestStreak: number
  topModel: UsageTopModel | null
  cacheHitRate: number | null
  successRate: number | null
}
export interface UsageNodeHealth {
  name?: string
  model?: string
  provider: string
  requests: number
  errors: number
  successRate: number
  avgLatencyMs: number | null
  avgTtftMs: number | null
  avgSpeed: number | null
  hasPerfData: boolean
  score: number | null
  promptTokens: number
  completionTokens: number
  cost: number
  lastUsed: string
}
export interface UsageDashboardResponse {
  daily: UsageDailyPoint[]
  nodes: UsageNodeHealth[]
  models: UsageNodeHealth[]
  lifetime: UsageLifetime | null
}

/** One client API key's spend inside the window. */
export interface UsageByAPIKeyItem {
  /** The apiKeys row the spend belongs to; empty when the key was deleted. */
  id: string
  name: string
  /** The masked key, in the form the usage ledger stores. */
  key: string
  /** The masked key in the API keys page's own form. */
  keyDisplay: string
  /** Whether the key is still enabled. */
  active: boolean
  requests: number
  errors: number
  promptTokens: number
  completionTokens: number
  cachedTokens: number
  cost: number
  /** When the key last made a request inside the window. */
  lastUsed: string
}

export interface UsageByAPIKeyTotals {
  requests: number
  errors: number
  promptTokens: number
  completionTokens: number
  cachedTokens: number
  cost: number
}

export interface UsageByAPIKeyResponse {
  period: string
  keys: UsageByAPIKeyItem[]
  totals: UsageByAPIKeyTotals
}

// Codex reset credits. `selectionToken` is the field the dashboard selects
// with; `code` carries the typed refusal the server raised (e.g. no_credit vs
// nothing_to_reset) so the modal can say which happened.
export interface CodexResetCredit {
  selectionToken: string
  resetType?: string
  status?: string
  grantedAt?: string
  expiresAt?: string
  title?: string
  description?: string
}

export interface CodexResetCreditListResponse {
  credits: CodexResetCredit[]
  availableCount: number
  error?: string
  code?: string
}

export interface CodexResetCreditConsumeResponse {
  outcome: 'reset' | 'alreadyRedeemed' | 'error'
  selectionToken?: string
  idempotencyKey?: string
  error?: string
  code?: string
}

/**
 * AutoClaw desktop-agent credits (Zai account points), served from the local
 * snapshot the collector writes — see GET /api/usage/autoclaw-credits.
 */
export interface AutoClawCredits {
  total: number
  rewardPoints?: number | null
  ledger: Array<{ description: string; date: string; amount: number }>
  capturedAt: string
  source: string
}

// GLM Reset Cards (Z.ai international). Mirrors the Go GLMResetCard and
// GLMResetCardsResponse types.
export interface GLMResetCard {
  recordId: string
  type: 'FIVE_HOUR' | 'WEEK'
  expiresAt: string // RFC3339 UTC
}

export interface GLMResetCardsResponse {
  availableCount: number
  cards: GLMResetCard[]
  error?: string
}

export interface GLMResetCardRedeemResponse {
  reset: boolean
  alreadyUsed?: boolean
  uncertain?: boolean
  code: string
  message: string
  recordId: string
  type: string
  requestId: string
  error?: string
}

// ZCode claimable plan campaign (e.g. Weekend Build). Mirrors the Go
// zcodeClaimablePlan and zcodeClaimResult types.
export interface ZcodeClaimablePlan {
  planId: string
  name: string
  description?: string
  priority: number
  totalTokens: number
  allowanceDay?: number
  period?: string
}

export interface ZcodeClaimableResponse {
  connectionId: string
  plans: ZcodeClaimablePlan[]
}

export interface ZcodeClaimResponse {
  claimed: boolean
  planId: string
  code: number
  message?: string
}

export interface FreebuffSessionSwitchResponse {
  status: 'active'
  currentModel: string
  instanceId?: string
  expiresAt?: string
  /** False when the session was already on the requested model. */
  switched: boolean
  /** Freebucks the server credited back for the released session. */
  freebucksRefund?: number
}

export interface FreebuffSessionStatusResponse {
  status: 'active' | 'queued' | 'ended' | 'none' | 'unauthorized' | 'banned' | 'country_blocked'
  /** Account this report describes — set so the UI can name it. */
  connectionId?: string
  connectionName?: string
  currentModel?: string
  instanceId?: string
  expiresAt?: string
  accessTier?: string
  countryCode?: string
  /** Present when the server refuses this region, even on an active session. */
  countryBlockReason?: string
  /** Sessions the account has left today, for the model in currentModel. */
  rateLimit?: {
    model?: string
    limit?: number
    recentCount?: number
    poolLabel?: string
    resetAt?: string
    resetTimeZone?: string
  }
  freebucks?: {
    balance?: number
    daily?: {
      limit?: number
      spent?: number
      remaining?: number
      resetAt?: string
      resetTimeZone?: string
    }
    wallet?: {
      balance?: number
      monthlyBonus?: number
    }
    planId?: string | null
    prices?: Record<string, number>
    [key: string]: unknown
  }
}
export interface RequireLoginResponse {
  requireLogin: boolean
  tunnelDashboardAccess?: boolean
  tunnelUrl?: string
  tailscaleUrl?: string
  hasPassword?: boolean
  authMode?: string
  authenticated?: boolean
}

export interface LoginResponse {
  success: boolean
  mustChangePassword?: boolean
  error?: string
  retryAfter?: number
  resetHint?: string
  remainingBeforeLock?: number
  /** Set when the password verified but the TOTP second factor rejected the code. */
  totpRequired?: boolean
}

// TOTP second factor for dashboard login (issue #2663).
export interface TotpStatus {
  enabled: boolean
  backupCodesRemaining: number
  hasPendingSetup: boolean
}

export interface TotpSetupResponse {
  secret: string
  otpauthUrl: string
  backupCodes: string[]
}

export interface TotpActionResult {
  success: boolean
  enabled?: boolean
  error?: string
  setup?: TotpSetupResponse
}

export interface SemanticCacheStats {
  memoryEntries: number
  dbEntries: number
  hits: number
  misses: number
  hitRate: string
  tokensSaved: number
}

export interface PromptCacheProviderStats {
  requests: number
  totalRequests?: number
  cachedRequests?: number
  inputTokens: number
  cachedTokens: number
  cacheCreationTokens: number
}

export interface PromptCacheMetrics {
  totalRequests: number
  requestsWithCacheControl: number
  totalInputTokens: number
  totalCachedTokens: number
  totalCacheCreationTokens: number
  tokensSaved: number
  estimatedCostSaved: number
  byProvider: Record<string, PromptCacheProviderStats>
  byModel?: Record<string, PromptCacheProviderStats>
  lastUpdated: string
  /** The window these numbers describe, echoed from the request. */
  period?: string
  /** Distinct providers/models left out of the breakdowns by the server cap. */
  truncatedProviders?: number
  truncatedModels?: number
}

export interface CacheTrendPoint {
  timestamp: string
  requests: number
  cachedRequests: number
  inputTokens: number
  cachedTokens: number
  cacheCreationTokens: number
}

export interface CacheStatsResponse {
  semanticCache: SemanticCacheStats
  promptCache: PromptCacheMetrics | null
  trend: CacheTrendPoint[]
  idempotency: {
    activeKeys: number
    windowMs: number
  }
  config?: {
    semanticCacheEnabled: boolean
  }
}

export interface CacheEntryMeta {
  id: string
  signature: string
  model: string
  hit_count: number
  tokens_saved: number
  created_at: string
  expires_at: string
}

export interface CacheEntriesResponse {
  entries: CacheEntryMeta[]
  pagination: {
    page: number
    limit: number
    total: number
    totalPages: number
  }
}

/** One provider/model pair's circuit breaker snapshot. */
export interface ModelBreakerStatus {
  /** `closed` serves normally; `cooling` sits out a cooldown; `disabled` needs a reset. */
  state: 'closed' | 'cooling' | 'disabled'
  provider: string
  model: string
  /** Consecutive model-scoped failures since the last success. */
  failures: number
  /** Cooldown cycles already served, which is what makes the next one longer. */
  cooldowns: number
  /** Milliseconds until the pair is probed again. 0 when there is no timer. */
  retryAfterMs: number
}

/** The panel response: held-back pairs ordered first by the backend. */
export interface ModelBreakerStatusResponse {
  models: ModelBreakerStatus[]
}

export interface CompressionModeStats {
  count: number
  tokensSaved: number
  avgSavingsPct: number
  skipped?: number
}

export interface CompressionProviderStats {
  count: number
  tokensSaved: number
}

export interface CompressionModelStats {
  count: number
  tokensSaved: number
  avgSavingsPct: number
}

export interface CompressionHourBucket {
  hour: string
  count: number
  tokensSaved: number
}

export interface CompressionRealUsage {
  requestsWithReceipts: number
  promptTokens: number
  completionTokens: number
  totalTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  estimatedUsdSaved: number
  bySource?: Record<string, number>
}

export interface CompressionTopSaver {
  requestId: string
  timestamp: string
  provider: string
  model: string
  mode: string
  originalTokens: number
  compressedTokens: number
  tokensSaved: number
  savingsPct: number
  durationMs: number
  estimatedUsd: number
}

export interface CompressionAnalyticsSummary {
  totalRequests: number
  totalTokensSaved: number
  avgSavingsPct: number
  avgDurationMs: number
  byMode: Record<string, CompressionModeStats>
  byProvider: Record<string, CompressionProviderStats>
  byModel?: Record<string, CompressionModelStats>
  /** The window these numbers describe, echoed from the request. */
  period?: string
  /** Hourly series over `period`. */
  trend: CompressionHourBucket[]
  /** Distinct providers/models left out of the breakdowns by the server cap. */
  truncatedProviders?: number
  truncatedModels?: number
  totalSkipped?: number
  bySkipReason?: Record<string, number>
  validationFallbacks: number
  realUsage: CompressionRealUsage
  roiTokensPerMs?: number
  topSavers?: CompressionTopSaver[]
}
/** Jailbreak: the default injected document (upstream decolua/9router parity). */
export interface JailbreakDoc {
  prompt: string
  geminiSafety: boolean
  source?: string
  /** Instruction-file convention: AGENTS, SOUL, PERSONA, LOAD, … */
  kind?: string
  id?: string
  name?: string
  /** Models matching one of these rules resolve to this preset. */
  keywords?: JailbreakKeyword[]
  /** Models matching one of these rules never get this preset. */
  excludes?: JailbreakKeyword[]
  /** Explicit on/off switch. An absent value on a synced preset means off. */
  enabled?: boolean
  /** Operator arrangement position in the preset list. */
  order?: number
  /**
   * Where the prompt lands in the outbound body. "" and "system" prepend it as
   * the system prompt (the default a legacy or imported preset keeps);
   * "append" places it after the original content.
   */
  position?: string
  /**
   * What kind of turn the prompt travels as. "" sends it as a system prompt;
   * "chat" sends it as a scripted trailing user turn for endpoints with no
   * system prompt slot.
   */
  mode?: string
  /**
   * Scope of one client API key: empty is every key, a non-empty id makes this
   * preset visible only to requests that present that key. The resolver
   * prefers a key-scoped match over the global one.
   */
  apiKeyId?: string
  /** RFC3339 UTC stamp the store filled on first write. */
  createdAt?: string
  /** RFC3339 UTC stamp of the last write. */
  updatedAt?: string
  /**
   * Provenance of a preset the auto-sync worker wrote: the repository it came
   * from ("owner/repo@ref") and the file inside it. A preset carrying both is
   * rewritten by every pass of that source; one carrying neither was typed,
   * uploaded or imported by hand and sync never touches it.
   */
  syncOrigin?: string
  syncPath?: string
}

/** One GitHub collection the preset library auto-syncs from. */
export interface JailbreakSyncSource {
  id: string
  /** Anything the GitHub import accepts: owner/repo, a GitHub URL, or a raw file URL. */
  target: string
  /** Branch, tag or sha to follow. Empty follows the repository default. */
  ref?: string
  /** Paused sources are kept and never fetched. */
  enabled: boolean
  /** Label the panel shows; derived from the target when absent. */
  name?: string
  lastSyncAt?: string
  lastError?: string
  lastResult?: JailbreakSyncResult
}

/** What one pass of one source did. */
export interface JailbreakSyncResult {
  written: number
  updated: number
  orphaned: number
  failed: number
  files?: JailbreakSyncFile[]
}

/** One file of one pass. */
export interface JailbreakSyncFile {
  path: string
  preset?: string
  /** "written" | "updated" | "unchanged" | "orphaned" | "failed" */
  action: string
  reason?: string
}

/**
 * One model filter rule, shared by the include and exclude lists.
 * `mode` is `word` (default, whole token), `partial` (substring) or `regex`.
 */
export interface JailbreakKeyword {
  text: string
  mode?: string
}

/** One model's binding: whether injection is armed and which preset it uses. */
export interface JailbreakModelConfig {
  enabled: boolean
  presetId: string
  /** Empty is every key; a key-scoped binding outranks the same model's global one. */
  apiKeyId?: string
}

/** The global exclude list: models matching these rules are never injected. */
export interface JailbreakExcludes {
  excludes: JailbreakKeyword[]
}

/** One preset a GitHub import wrote. */
export interface JailbreakImportEntry {
  id: string
  name: string
  path: string
  /** Instruction-file convention: AGENTS, SOUL, PERSONA, LOAD, … */
  kind?: string
  keywords: string[]
}

/** One file a GitHub import skipped, with the reason. */
export interface JailbreakImportRefusal {
  path: string
  reason: string
}

/** The result of importing a prompt collection from GitHub. */
export interface JailbreakImportResult {
  ok: boolean
  source: string
  imported: JailbreakImportEntry[]
  refused: JailbreakImportRefusal[]
}

/** Why one model id resolved (or did not resolve) to a preset. */
export interface JailbreakMatch {
  injected: boolean
  /** global-exclude | exact-binding | key-binding | key-disabled | variant | keyword | preset-exclude | empty-prompt | no-match */
  reason: string
  presetId?: string
  presetName?: string
  keyword?: string
  matchedId?: string
  detail?: string
}
// One MiniMax Code account's last daily check-in outcome, as the background
// loop records it. Mirrors internal/minimaxcheckin.Result.
export interface MiniMaxCheckinResult {
  outcome: 'claimed' | 'done' | 'inactive' | 'ineligible' | 'failed'
  credit: number
  streak: number
  message?: string
  provider: string
  account: string
  accountId: string
  checkedAt: string
}

// One AutoClaw account's last daily sign-in outcome. Mirrors
// internal/autoclawcheckin.Result. AutoClaw has no background loop: this is
// recorded only when the operator presses Claim in the Quota Tracker.
export interface AutoClawCheckinResult {
  outcome: 'claimed' | 'done' | 'inactive' | 'ineligible' | 'failed'
  credit: number
  message?: string
  provider: string
  account: string
  accountId: string
  checkedAt: string
}

// One live agent-skills search hit. Mirrors dashboard.SkillSearchResult; only
// the fields the dashboard renders are passed through from GitHub.
export interface SkillSearchHit {
  name: string
  fullName: string
  description: string
  url: string
  stars: number
  owner: string
  avatar: string
}

// One curated cold-start entry of the agent-skills featured list.
export interface FeaturedSkill {
  name: string
  repo: string
  why: string
  install: string
}
