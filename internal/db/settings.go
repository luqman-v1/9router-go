package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"9router/proxy/internal/pricing"
)

// ComboStrategy defines routing strategy, sticky limit, and judge model for a combo.
// The Smart* fields configure the "smart" strategy (System One routing, #623).
type ComboStrategy struct {
	Strategy    string `json:"strategy,omitempty"`
	StickyLimit int    `json:"stickyLimit,omitempty"`
	JudgeModel  string `json:"judgeModel,omitempty"`
	// IntentModel is the small model that reads each new turn and returns which
	// intent label it is, so a combo can serve a strong model and a cheap one
	// from one name. Empty means intent routing is off for this combo.
	IntentModel string `json:"intentModel,omitempty"`
	// IntentVocabulary is the comma-separated label set the classifier answers
	// from. Empty means the same.
	IntentVocabulary string `json:"intentVocabulary,omitempty"`
	// IntentMembers maps a combo entry ("provider/model") to the labels it
	// serves, as JSON: {"openai/gpt-4o":["strong"]}. An entry absent from it
	// serves every label.
	IntentMembers string `json:"intentMembers,omitempty"`
	// Weights holds optional per-model weights for round-robin rotation.
	Weights map[string]int `json:"weights,omitempty"`
	// FirstTokenTimeoutMs bounds every combo candidate except the last until
	// its first usable response; zero disables it. The last candidate keeps
	// the global deadline, so the setting never makes a combo fail sooner.
	FirstTokenTimeoutMs int `json:"firstTokenTimeoutMs,omitempty"`
	// FirstTokenGraceMs is how long a model that timed out is left out of the
	// combo chain before it is tried again. Nil means DefaultFirstTokenGraceMs;
	// an explicit zero re-includes the model on the very next request.
	FirstTokenGraceMs *int `json:"firstTokenGraceMs,omitempty"`
	// SmartPolicy is "smart" (adaptive switch, default), "strict" (lock the
	// first evaluated model for the session), "per-turn" (no stickiness), or
	// "custom" (SmartCustomThreshold governs switching).
	SmartPolicy string `json:"smartPolicy,omitempty"`
	// SessionSticky nil means true; an explicit false forces per-turn.
	SessionSticky *bool `json:"sessionSticky,omitempty"`
	// ConfidenceThreshold is the 0-1 confidence a System One choice must
	// reach before the session switches away from its pinned model.
	ConfidenceThreshold *float64 `json:"confidenceThreshold,omitempty"`
	// RouterModel overrides the System One model that evaluates the route
	// (default oc/jev-1.13-free).
	RouterModel string `json:"routerModel,omitempty"`
	// RespectStoredOrder skips the rotation strategy and walks the combo's
	// stored model list in order, so the ordering the operator arranged in the
	// editor is the fallback chain the gateway tries. It does NOT skip
	// ReorderByCapabilities: a request that needs vision must still float a
	// capable model to the front, or the chain would offer a text-only model
	// and fail. The "smart" strategy always orders the models itself (System
	// One evaluation plus session stickiness) and keeps the combo's own order
	// on every failure path, so this flag is a no-op there.
	RespectStoredOrder bool     `json:"respectStoredOrder,omitempty"`
	FallbackCombos     []string `json:"fallbackCombos,omitempty"`
	// BudgetCalls caps how many requests this combo may serve inside one
	// budget window. Zero (the default) means unlimited. Reaching the ceiling
	// withholds the combo for the rest of the window, so the caller falls
	// through to whatever it would have used without the combo.
	//
	// The counter is process-local and in memory: a restart opens a fresh
	// window, because a durable counter would come back from an outage still
	// capped from before it, which is a spend the operator cannot account for.
	BudgetCalls int `json:"budgetCalls,omitempty"`
	// BudgetWindowMs is the window a BudgetCalls ceiling spans. Zero means
	// DefaultBudgetWindowMs.
	BudgetWindowMs int `json:"budgetWindowMs,omitempty"`
	// ContextWindowMode selects how the combo advertises its context window
	// in /v1/models: "min" narrows to the smallest seat window, "max"
	// advertises the largest seat window, and "custom" advertises the
	// explicit ContextWindow regardless of what the seats can serve. Absent
	// defaults to min so a combo only promises what every seat agrees on.
	ContextWindowMode string `json:"contextWindowMode,omitempty"`
	// ContextWindow is the explicit window advertised when ContextWindowMode
	// is "custom". Zero means "not set" and the combo falls back to min.
	ContextWindow int `json:"contextWindow,omitempty"`
}

// BudgetCallsMax is the largest per-window ceiling the settings parser
// accepts. A JSON number arrives as float64, so an unvalidated value can be
// stored as an int that has wrapped negative — and a negative ceiling reads as
// "unlimited" at the gate, which is the one thing a budget must never be.
//
// The dashboard refuses the same value (MAX_BUDGET_CALLS), so the two agree on
// what a stored budget means rather than the server silently normalizing it.
const BudgetCallsMax = 1000000

const (
	// ComboWindowModeMin advertises the narrowest seat window: the combo can
	// only promise what every seat can serve. The zero value (unset mode)
	// resolves to this mode, so existing combos keep their current behaviour.
	ComboWindowModeMin = "min"

	// ComboWindowModeMax advertises the widest seat window: a fallback chain
	// that fails past a small-window seat can still serve a long-prompt turn
	// on a large-window seat, so advertising only the minimum undersells the
	// chain.
	ComboWindowModeMax = "max"

	// ComboWindowModeCustom advertises the operator-declared ContextWindow
	// regardless of what the seats report.
	ComboWindowModeCustom = "custom"
)

const DefaultFirstTokenGraceMs = 5 * 60 * 1000

// FirstTokenGrace resolves the effective grace period in milliseconds.
func (c ComboStrategy) FirstTokenGrace() int {
	if c.FirstTokenGraceMs == nil {
		return DefaultFirstTokenGraceMs
	}
	return *c.FirstTokenGraceMs
}

// ProviderStrategy defines routing and proxy pool options for a specific
// provider.
//
// The dashboard saves two independent rotations to this provider. The
// `isNoAuth` block of the provider card writes pool rotation to
// `rotateStrategy`, and the round-robin toggle writes connection rotation to
// `fallbackStrategy`. GetSettings used to fold both into RotateStrategy, which
// made saving one silently arm the other.
//
// ProxyRotateStrategy and ConnRotateStrategy now keep them apart.
// RotateStrategy keeps reading `rotateStrategy` first and falling back to
// `fallbackStrategy`, so a provider that sets only one still gets a strategy —
// and that fallback is why pool rotation must stay behind a NoAuth gate: for a
// keyed provider `rotateStrategy` is an account-rotation value and must never
// steer egress. See connRotationStrategy in the chat package.
type ProviderStrategy struct {
	ProxyPoolID           string `json:"proxyPoolId,omitempty"`
	RotateStrategy        string `json:"rotateStrategy,omitempty"` // "none", "round-robin", "random", "sticky"
	StickyLimit           int    `json:"stickyLimit,omitempty"`
	StrictModelAssignment bool   `json:"strictModelAssignment,omitempty"`
	ProxyRotateStrategy   string `json:"proxyRotateStrategy,omitempty"`
	ConnRotateStrategy    string `json:"connRotateStrategy,omitempty"`
}

// CapacityAdapterEntry defines settings for an input-modality capability adapter pool.
type CapacityAdapterEntry struct {
	Enabled    bool     `json:"enabled"`
	RoundRobin bool     `json:"roundRobin"`
	Models     []string `json:"models"`
}

// PerModelRateLimitSettings is the stored configuration for per-model caps on
// custom providers. Every field is optional; an absent block means "not
// configured", which the resolver reads as its built-in default.
type PerModelRateLimitSettings struct {
	// Enabled gates the whole feature. Nil means "on" — the limit only ever
	// applies to custom providers, and the default is generous enough that an
	// operator who never touched this should not notice it.
	Enabled  *bool `json:"enabled,omitempty"`
	Limit    int   `json:"limit,omitempty"`
	WindowMs int   `json:"windowMs,omitempty"`
	// Overrides keys by provider id, or by "provider/model" for a single model.
	Overrides map[string]*PerModelRateLimitOverride `json:"overrides,omitempty"`
}

// PerModelRateLimitOverride narrows or widens the limit for one provider or one
// provider+model. A nil field inherits from the enclosing block.
type PerModelRateLimitOverride struct {
	Enabled  *bool `json:"enabled,omitempty"`
	Limit    int   `json:"limit,omitempty"`
	WindowMs int   `json:"windowMs,omitempty"`
}

// HookConfig is one operator-defined HTTP hook — the LiteLLM custom-callback
// surface adapted to a single Go binary: instead of embedded Python callbacks,
// the gateway POSTs the request (or response) JSON to a settings-defined URL.
// Ordering is list order. A hook fails open by default: a timeout, a refused
// connection or a 5xx is logged and the request proceeds. Blocking turns that
// failure into a refusal the client sees. A hook's own 4xx on a pre-call
// stage is a rejection regardless of this flag — it is the hook's verdict,
// not an infrastructure failure.
type HookConfig struct {
	URL       string `json:"url"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
	Blocking  bool   `json:"blocking,omitempty"`
}

// TotalRequestTimeoutSetting is the settings key for the end-to-end request
// bound. It lives beside the parser that reads it, so the key is named once
// instead of in a literal the parser and a caller could drift apart on.
const TotalRequestTimeoutSetting = "totalRequestTimeoutMs"

// SettingsData represents token saver, combo routing, and general settings stored in the settings table.
type SettingsData struct {
	RTKEnabled      bool            `json:"rtkEnabled"`
	RTKMode         string          `json:"rtkMode,omitempty"`
	RTKIntensity    string          `json:"rtkIntensity,omitempty"`
	RTKMaxLines     int             `json:"rtkMaxLines,omitempty"`
	RTKMaxChars     int             `json:"rtkMaxChars,omitempty"`
	RTKDeduplicate  bool            `json:"rtkDeduplicate,omitempty"`
	RTKCategories   map[string]bool `json:"rtkCategories,omitempty"`
	RTKFilters      map[string]bool `json:"rtkFilters,omitempty"`
	RTKRawRetention string          `json:"rtkRawRetention,omitempty"`
	// TagBudgets caps spend per tag (issue #2716): a request's metadata.tags
	// (plus the key's defaultTag) are matched against these normalized tag
	// keys, and a tag whose measured spend has reached its ceiling refuses
	// the request with the key budget's 402. Nil means no tag budget is
	// configured, which is the default and leaves every request untouched.
	TagBudgets map[string]TagBudgetConfig `json:"tagBudgets,omitempty"`
	// ModelBudgets caps spend per model (issue #2718), the same shape the tag
	// budget's entry carries: one USD-micros ceiling over one budgetPeriod
	// window per entry, whose key names a model exactly or as a glob. Nil
	// means no model budget is configured, which is the default and leaves
	// every request untouched.
	ModelBudgets            map[string]TagBudgetConfig `json:"modelBudgets,omitempty"`
	CavemanEnabled          bool                       `json:"cavemanEnabled"`
	CavemanMode             string                     `json:"cavemanMode,omitempty"`
	CavemanLevel            string                     `json:"cavemanLevel"`
	CavemanAutoClarity      bool                       `json:"cavemanAutoClarity,omitempty"`
	CavemanLanguage         string                     `json:"cavemanLanguage,omitempty"`
	CavemanInputMode        bool                       `json:"cavemanInputMode,omitempty"`
	CavemanPreserveKeywords string                     `json:"cavemanPreserveKeywords,omitempty"`
	// CavemanScopes scopes the Caveman switch and level to one API key or one
	// model. Keys "key:<api key id>" and plain model ids (with an optional
	// trailing "*") read as their own Caveman setting; an unset field falls
	// back to the scope below it and ultimately to the global Caveman* fields.
	CavemanScopes       map[string]CavemanScope `json:"cavemanScopes,omitempty"`
	PonytailEnabled     bool                    `json:"ponytailEnabled"`
	PonytailLevel       string                  `json:"ponytailLevel"`
	ADHDEnabled         bool                    `json:"adhdEnabled"`
	ADHDLevel           string                  `json:"adhdLevel"`
	SystemPromptEnabled bool                    `json:"systemPromptEnabled"`
	SystemPromptPrefix  string                  `json:"systemPromptPrefix,omitempty"`
	SystemPromptSuffix  string                  `json:"systemPromptSuffix,omitempty"`
	// SystemPromptPresets carries the named custom-prompt presets (upstream
	// parity decolua/9router@a7a2848f). Nil keeps the legacy single-prompt
	// behaviour driven by the two slots above.
	SystemPromptPresets *SystemPromptPresetConfig `json:"systemPromptPresets,omitempty"`
	HeadroomUrl         string                    `json:"headroomUrl"`
	// HeadroomEnabled is the master switch for in-flight compression. It is
	// separate from HeadroomUrl because the URL has a default the panel fills
	// in, so "a URL exists" cannot stand in for "the operator turned this on".
	// Off by default: an unconfigured proxy must not be a slow path on every
	// request.
	HeadroomEnabled bool `json:"headroomEnabled"`
	// HeadroomAutostart launches the local Headroom proxy daemon on 9router boot.
	// It is decoupled from HeadroomEnabled so operators who run Headroom standalone or
	// selectively toggle request compression still have the proxy ready on startup.
	HeadroomAutostart bool `json:"headroomAutostart"`
	// HeadroomEngine selects the compression engine: "builtin" runs in-process
	// with no dependency, "external" posts to HeadroomUrl. Empty means "builtin",
	// so an existing settings row that never set the field gets the in-process
	// engine rather than a proxy nobody installed.
	HeadroomEngine    string `json:"headroomEngine,omitempty"`
	HeadroomCodeAware bool   `json:"headroomCodeAware"`
	HeadroomKompress  bool   `json:"headroomKompress"`
	HeadroomTimeoutMs int    `json:"headroomTimeoutMs"`
	ReaAllowEnabled   bool   `json:"reaAllowEnabled"`
	// ToolDedupEnabled folds a tool result that repeats an identical earlier
	// one in the same conversation into a short reference. Off by default:
	// it rewrites request content, so the operator turns it on.
	ToolDedupEnabled bool `json:"toolDedupEnabled"`
	// CompactEnabled folds tool outputs older than the protected head and tail
	// of the conversation into head/tail stubs once the request exceeds the
	// serving model's context budget. Off by default: like the other lossy
	// savers, it rewrites request content, so the operator turns it on.
	CompactEnabled bool `json:"compactEnabled"`
	// SafeCleanupEnabled merges blank-line runs, strips trailing line
	// whitespace (fenced code stays byte-identical) and drops a later
	// system/developer message equal to an earlier one. Lossless formatting
	// cleanup ported from OmniRoute's lite mode; off by default like every
	// stage that rewrites request content, so the operator turns it on.
	SafeCleanupEnabled bool `json:"safeCleanupEnabled"`
	// PromptCacheEnabled arms the exact-match response cache on its own
	// switch. It used to be reachable only through SemanticCacheEnabled, which
	// made the safest cache layer hostage to the riskiest one; every reference
	// router (OpenRouter, Cloudflare AI Gateway, LiteLLM) ships exact matching
	// as its own setting. Off by default, like the semantic cache.
	PromptCacheEnabled bool `json:"promptCacheEnabled"`
	// PromptTemplatesEnabled turns on the template://<slug> message expansion
	// (issue #2706). Off by default: like every stage that rewrites request
	// content, the operator turns it on. The 9ROUTER_PROMPT_TEMPLATES (or
	// upstream-compatible OMNIROUTE_PROMPT_TEMPLATES) environment variable
	// overrides this flag in both directions when it is set.
	PromptTemplatesEnabled  bool `json:"promptTemplatesEnabled"`
	SemanticCacheEnabled    bool `json:"semanticCacheEnabled"`
	SemanticCacheTTL        int  `json:"semanticCacheTTL,omitempty"`
	SemanticCacheMaxEntries int  `json:"semanticCacheMaxEntries,omitempty"`
	// IdempotencyWindowMs is the replay window for writes carrying an
	// idempotency key, in milliseconds. Zero leaves the middleware's own
	// default in place, which is the window the OmniRoute contract ships.
	IdempotencyWindowMs int `json:"idempotencyWindowMs,omitempty"`
	// ClaudeCacheTTL picks the prompt-cache window for the head anchors 9router
	// writes onto Claude requests: "5m" (default) or "1h". The two are billed
	// differently — a cache write costs 1.25x at 5m and 2x at 1h — and which is
	// cheaper depends on how long the operator's sessions pause between turns.
	// Empty means "5m", so a row that never set it keeps the default.
	ClaudeCacheTTL             string `json:"claudeCacheTtl,omitempty"`
	AutoUpdate                 bool   `json:"autoUpdate"`
	FallbackStrategy           string `json:"fallbackStrategy,omitempty"`
	StickyRoundRobinLimit      int    `json:"stickyRoundRobinLimit,omitempty"`
	ForceFallback              bool   `json:"forceFallback,omitempty"`
	ComboStrategy              string `json:"comboStrategy,omitempty"`
	ComboStickyRoundRobinLimit int    `json:"comboStickyRoundRobinLimit,omitempty"`
	SeatAttemptBudgetMs        int    `json:"seatAttemptBudgetMs,omitempty"`
	// ComboMemberAttemptCap bounds the failed accounts one combo member may
	// spend before the combo moves on. Off (0) by default: enabling it shortens
	// a member's chance to find a healthy account, which is an operator's
	// decision, not a default. See ComboMemberAttemptCapFor.
	ComboMemberAttemptCap int `json:"comboMemberAttemptCap,omitempty"`
	// TotalRequestTimeoutMs bounds one chat request end to end, headers plus
	// body. Off (0) by default: it exists to reclaim a hung upstream, not to
	// cut a slow one, and enabling it is the operator's call.
	TotalRequestTimeoutMs int                             `json:"totalRequestTimeoutMs,omitempty"`
	ComboStrategies       map[string]ComboStrategy        `json:"comboStrategies,omitempty"`
	ProviderStrategies    map[string]ProviderStrategy     `json:"providerStrategies,omitempty"`
	CapacityAdapter       map[string]CapacityAdapterEntry `json:"capacityAdapter,omitempty"`
	ProviderOverrides     map[string]ProviderOverrides    `json:"providerOverrides,omitempty"`
	// PerModelRateLimit caps requests per model on CUSTOM providers, so one hot
	// model cannot drain a shared endpoint's quota. Nil means "not configured",
	// which the resolver reads as the built-in default.
	PerModelRateLimit *PerModelRateLimitSettings `json:"perModelRateLimit,omitempty"`
	// UserModelPricing is the operator price overlay (OmniRoute
	// catalogUserPricing.ts, pricing source `user`): provider -> model ->
	// per-1M-token rates that win over the synced catalog and the built-in
	// tables in cost accounting and in GET /v1/models. Nil means "no
	// operator prices", which leaves every catalog rate in force.
	UserModelPricing    map[string]map[string]pricing.ModelPricing `json:"userModelPricing,omitempty"`
	EnableObservability bool                                       `json:"enableObservability"`
	ObservabilityMode   string                                     `json:"observabilityMode,omitempty"`
	// Tail sampling for requestDetails traces (Langfuse-style): when enabled,
	// an ERROR trace is always kept, a SUCCESS trace slower than
	// TraceTailSlowMs is always kept, and every other success trace survives
	// with probability TraceTailSampleRate. Off by default: an operator who
	// never asked for sampling keeps every row the observability mode wrote
	// before it.
	TraceTailSamplingEnabled bool `json:"traceTailSamplingEnabled,omitempty"`
	// Pointer, not value: an explicit 0% rate ("drop every fast trace") must
	// stay distinct from an unset one, which reads as the default 10%.
	TraceTailSampleRate *float64 `json:"traceTailSampleRate,omitempty"`
	TraceTailSlowMs     int      `json:"traceTailSlowMs,omitempty"`
	RetentionDays       int      `json:"retentionDays,omitempty"`
	MaxRequestRecords   int      `json:"maxRequestRecords,omitempty"`
	// UsageHistoryRetentionDays bounds how far back the usage ledger is kept.
	// It is a separate knob from RetentionDays on purpose: that one governs
	// requestDetails, which is diagnostics nothing bills from, while this one
	// deletes billing rows. Folding them into one control would mean an operator
	// trimming a diagnostic log silently shortened their usage history — and
	// the two are wanted at different lengths, since a month of request bodies
	// is a lot of disk and a month of per-request counters is not.
	//
	// 0 means "keep forever", which is the default: the ledger is only pruned
	// when an operator asks for it. See usage_retention_ledger.go.
	UsageHistoryRetentionDays int                         `json:"usageHistoryRetentionDays,omitempty"`
	ProviderThinking          map[string]ProviderThinking `json:"providerThinking,omitempty"`
	// Uptime Kuma (or any Push-Monitor-compatible) heartbeat. Off by default:
	// an operator who has not configured a push URL must not have the gateway
	// dialling anything on a timer.
	UptimeKumaEnabled  bool   `json:"uptimeKumaEnabled,omitempty"`
	UptimeKumaPushURL  string `json:"uptimeKumaPushUrl,omitempty"`
	UptimeKumaInterval int    `json:"uptimeKumaInterval,omitempty"`
	// Operator-configured outbound webhook notifications (issues #2665,
	// #2684): one generic URL plus per-event flags, everything off by
	// default. The secret rides secretSettingKeys, so GET /api/settings and
	// backups never carry it; the flags-only endpoints live in
	// internal/handlers/dashboard/settings_webhook.go.
	WebhookEnabled bool                `json:"webhookEnabled,omitempty"`
	WebhookUrl     string              `json:"webhookUrl,omitempty"`
	WebhookSecret  string              `json:"webhookSecret,omitempty"`
	WebhookEvents  WebhookEventsConfig `json:"webhookEvents,omitempty"`
	// StreamRecoveryEnabled opts into the transparent holdback retry of
	// truncated upstream streams (issue #2713): the opening SSE window is
	// held briefly, so an upstream truncation that happens before any byte
	// reaches the client is retried invisibly. Off by default — holding the
	// opening window costs time-to-first-token on every streaming request.
	// STREAM_RECOVERY_ENABLED wins over this field in either direction.
	StreamRecoveryEnabled bool `json:"streamRecoveryEnabled,omitempty"`
	// BudgetReservationDisabled turns the in-flight reservation hold off
	// (issue #2720, the analog of LiteLLM's disable_budget_reservation).
	// Default on: the hold is what keeps concurrent requests from jointly
	// overshooting a budget ceiling between two ledger reads. The flag is
	// read fresh per request, so flipping it takes effect without a restart.
	BudgetReservationDisabled bool `json:"budgetReservationDisabled,omitempty"`
	// StreamLengthContinuationEnabled opts into the bounded continuation
	// after a genuine upstream finish_reason "length" (issue #2713): the
	// terminal frames are held back and ONE extra request goes to the same
	// connection, prefilled with the delivered text, under token, deadline
	// and held-byte caps. A limit the client set itself is never extended.
	// STREAM_LENGTH_CONTINUATION_ENABLED wins over this field.
	StreamLengthContinuationEnabled bool `json:"streamLengthContinuationEnabled,omitempty"`
	// White-label branding (Settings > White-label branding card). Empty means
	// the project default: the sidebar and login screen fall back to the
	// built-in name and favicon. LoginLogo and TrayIcon stay separate from
	// AppLogoUrl because the login tile and the tray render at different sizes
	// and may be a different mark entirely.
	AppName        string `json:"appName,omitempty"`
	AppLogoURL     string `json:"appLogoUrl,omitempty"`
	AppDescription string `json:"appDescription,omitempty"`
	AppTagline     string `json:"appTagline,omitempty"`
	LoginLogoURL   string `json:"loginLogo,omitempty"`
	TrayAppName    string `json:"trayAppName,omitempty"`
	TrayIconURL    string `json:"trayIcon,omitempty"`

	// AutoBackupEnabled turns the daily full database snapshot on. On by
	// default: an operator must opt out, not in — losing the database to a
	// bad import is unrecoverable without a copy (9router-pro pro.3/pro.5).
	AutoBackupEnabled bool `json:"autoBackupEnabled"`
	// AutoBackupKeep is how many daily snapshots survive retention.
	AutoBackupKeep int `json:"autoBackupKeep,omitempty"`
	// CodexPlanOrderEnabled turns on tier-first ordering for Codex connection
	// rotation. Off by default: an operator who never asked for it must keep
	// today's routing exactly.
	CodexPlanOrderEnabled bool `json:"codexPlanOrderEnabled,omitempty"`
	// CodexPlanOrderTiers is the operator's ordered tier list, most preferred
	// first. Entries outside codexplan.KnownTiers are dropped on write, so the
	// stored list can only hold tiers the resolver knows how to rank.
	CodexPlanOrderTiers []string `json:"codexPlanOrderTiers,omitempty"`
	// PreCallHooks and PostCallHooks are the operator's HTTP hooks around the
	// request/response lifecycle (issue #2715, LiteLLM async_pre_call_hook /
	// async_post_call_success_hook adapted to HTTP callouts). Both nil is the
	// default: zero hooks configured makes zero network calls and the
	// request path is byte-identical to the pre-hook behaviour.
	PreCallHooks  []HookConfig `json:"preCallHooks,omitempty"`
	PostCallHooks []HookConfig `json:"postCallHooks,omitempty"`
	// DefaultKeyBudgetMicros and DefaultKeyBudgetPeriod are the copy-on-create
	// budget pair (issue #2724, LiteLLM's default_key_generate_params): a key
	// whose create request sets no budget is stored with this ceiling, while an
	// explicit create-request budget — including an explicit 0, "no budget" —
	// always wins. Editing the pair later never touches existing keys. Period
	// uses the same daily|weekly|monthly|total vocabulary the apiKeys
	// budgetPeriod column does; zero micros means no default, which is the
	// default state and fully backward compatible.
	DefaultKeyBudgetMicros int64  `json:"defaultKeyBudgetMicros,omitempty"`
	DefaultKeyBudgetPeriod string `json:"defaultKeyBudgetPeriod,omitempty"`
}

// ProviderThinking is one provider's operator reasoning override, mirroring
// upstream chatSettings.providerThinking (chatCore.js:117-131).
type ProviderThinking struct {
	Mode string `json:"mode"` // "on" | "off" | "auto" | a thinking level
}

// DefaultSettings returns fallback settings.
func DefaultSettings() *SettingsData {
	return &SettingsData{
		RTKEnabled:     true,
		RTKMode:        "simple",
		RTKIntensity:   "standard",
		RTKMaxLines:    250,
		RTKMaxChars:    10 * 1024 * 1024,
		RTKDeduplicate: true,
		RTKCategories: map[string]bool{
			"git":     true,
			"build":   true,
			"test":    true,
			"package": true,
			"docker":  true,
			"system":  true,
		},
		RTKRawRetention:         "never",
		CavemanEnabled:          false,
		CavemanMode:             "simple",
		CavemanLevel:            "full",
		CavemanAutoClarity:      true,
		CavemanLanguage:         "en",
		CavemanInputMode:        false,
		CavemanPreserveKeywords: "",
		PonytailEnabled:         false,
		PonytailLevel:           "full",
		ADHDEnabled:             false,
		ADHDLevel:               "full",
		SystemPromptEnabled:     false,
		SystemPromptPrefix:      "",
		SystemPromptSuffix:      "",
		HeadroomUrl:             "http://localhost:8787",
		HeadroomAutostart:       false,
		// The engine is written as the literal rather than imported from
		// internal/headroom: the db package is imported by everything, and
		// internal/headroom imports the proxy package, so importing it here
		// would make the settings layer depend on the network stack.
		// internal/headroom.NormalizeEngine is the single place that interprets
		// the value, and it treats the empty string as this same engine.
		HeadroomEngine:          "builtin",
		HeadroomKompress:        true,
		HeadroomTimeoutMs:       3000,
		SemanticCacheEnabled:    false,
		SemanticCacheTTL:        1440,
		SemanticCacheMaxEntries: 1000,
		// Stream recovery rides opt-in flags (issue #2713): the holdback
		// costs TTFT, so both default off.
		StreamRecoveryEnabled:           false,
		StreamLengthContinuationEnabled: false,
		// The reservation hold defaults on (issue #2720): it costs one map
		// entry per in-flight request and closes the window two concurrent
		// requests otherwise both slip through.
		BudgetReservationDisabled: false,
		CompactEnabled:            false,
		PromptCacheEnabled:        false,
		PromptTemplatesEnabled:    false,
		AutoUpdate:                false,
		AutoBackupEnabled:         true,
		AutoBackupKeep:            7,
		CapacityAdapter: map[string]CapacityAdapterEntry{
			"vision":     {Enabled: true, RoundRobin: false, Models: []string{}},
			"pdf":        {Enabled: false, RoundRobin: false, Models: []string{}},
			"audioInput": {Enabled: true, RoundRobin: false, Models: []string{}},
			"videoInput": {Enabled: false, RoundRobin: false, Models: []string{}},
		},
	}
}

// GetSettings reads settings row id = 1 from SQLite settings table.
//
// The row is always read, so the answer is never stale. The parsed value is
// reused when the row content is unchanged: the thinking pass reads the
// providerThinking override on every request, and parsing the blob plus
// rebuilding the maps is about half of the read (measured 94.5 µs and 53
// allocations for the whole read, of which the point query is 47 µs).
//
// A read that fails is an error, not a row of defaults: a transient database
// failure would otherwise silently turn the operator's settings off for the
// length of the failure — the prompt compression back on, the reasoning
// override gone — and nothing would say so. A row that does not exist yet is
// not a failure: that is a fresh install.
func (r *Repo) GetSettings() (*SettingsData, error) {
	var rawData string
	err := r.db.QueryRowContext(context.Background(), `SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DefaultSettings(), nil
		}
		return nil, fmt.Errorf("get settings: %w", err)
	}
	if c := r.settingsCache.Load(); c != nil && c.raw == rawData {
		return cloneSettings(c.value), nil
	}
	s, ok := parseSettings(rawData)
	if !ok {
		return nil, errors.New("parse settings: the stored settings row is not readable")
	}
	r.settingsCache.Store(&cachedSettings{raw: rawData, value: s})
	return cloneSettings(s), nil
}

// cloneSettings copies the settings struct so a caller that replaces a field
// cannot poison the cached value. The maps are copied too: the cache holds
// the one parsed row, and a caller that writes into a map it was handed would
// otherwise change the answer every other reader sees.
func cloneSettings(s *SettingsData) *SettingsData {
	if s == nil {
		return nil
	}
	out := *s
	out.RTKCategories = cloneBoolMap(s.RTKCategories)
	out.RTKFilters = cloneBoolMap(s.RTKFilters)
	out.TagBudgets = cloneTagBudgets(s.TagBudgets)
	out.ModelBudgets = cloneTagBudgets(s.ModelBudgets)
	out.ComboStrategies = cloneComboStrategies(s.ComboStrategies)
	out.ProviderStrategies = cloneProviderStrategies(s.ProviderStrategies)
	out.CapacityAdapter = cloneCapacityAdapters(s.CapacityAdapter)
	out.ProviderOverrides = cloneProviderOverrides(s.ProviderOverrides)
	out.ProviderThinking = cloneProviderThinking(s.ProviderThinking)
	out.PerModelRateLimit = clonePerModelRateLimit(s.PerModelRateLimit)
	out.CavemanScopes = maps.Clone(s.CavemanScopes)
	out.CodexPlanOrderTiers = slices.Clone(s.CodexPlanOrderTiers)
	out.PreCallHooks = slices.Clone(s.PreCallHooks)
	out.PostCallHooks = slices.Clone(s.PostCallHooks)
	return &out
}

// SystemPromptPresetConfig is the custom-prompt preset collection: the
// active preset's name plus every stored preset.
type SystemPromptPresetConfig struct {
	Active  string               `json:"active,omitempty"`
	Presets []SystemPromptPreset `json:"presets"`
}

// SystemPromptPreset is one named custom prompt. Pairs are example
// user/assistant turns prepended ahead of the original messages; an empty
// list injects the System text alone, like the legacy single prompt.
type SystemPromptPreset struct {
	Name   string             `json:"name"`
	System string             `json:"system,omitempty"`
	Pairs  []SystemPromptPair `json:"pairs,omitempty"`
}

// SystemPromptPair is one example user/assistant turn of a preset.
type SystemPromptPair struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// CavemanScope is one scoped Caveman override, keyed in CavemanScopes by
// "key:<api key id>" or by a model id. A nil Enabled or empty Level means
// "inherit the scope below", so a scope that names only a level keeps the
// global switch and one that names only a switch keeps the global level.
type CavemanScope struct {
	Enabled *bool  `json:"enabled,omitempty"`
	Level   string `json:"level,omitempty"`
}

// CavemanScoped resolves the effective Caveman switch and level for one key
// and model. Precedence is model scope, then key scope, then the global
// Caveman fields. A model scope key ending in "*" matches every model with
// that prefix; the exact id always wins over a wildcard.
func (s *SettingsData) CavemanScoped(keyID, model string) (enabled bool, level string) {
	if s == nil {
		return false, ""
	}
	enabled, level = s.CavemanEnabled, s.CavemanLevel
	for _, sc := range [...]CavemanScope{s.modelScope(model), s.keyScope(keyID)} {
		if sc.Enabled != nil {
			enabled = *sc.Enabled
		}
		if sc.Level != "" {
			level = sc.Level
		}
	}
	return enabled, level
}

func (s *SettingsData) modelScope(model string) CavemanScope {
	if len(s.CavemanScopes) == 0 || model == "" {
		return CavemanScope{}
	}
	if sc, ok := s.CavemanScopes[model]; ok {
		return sc
	}
	for pattern, sc := range s.CavemanScopes {
		if prefix, ok := strings.CutSuffix(pattern, "*"); ok && prefix != "" && strings.HasPrefix(model, prefix) {
			return sc
		}
	}
	return CavemanScope{}
}

func (s *SettingsData) keyScope(keyID string) CavemanScope {
	if len(s.CavemanScopes) == 0 || keyID == "" {
		return CavemanScope{}
	}
	return s.CavemanScopes["key:"+keyID]
}

// clonePerModelRateLimit deep-copies the per-model cap block. Every other map
// in SettingsData is copied here, and this one is no exception: the cached
// settings value is shared, and a caller that wrote into Overrides it was
// handed would change the answer every other reader sees.
func clonePerModelRateLimit(s *PerModelRateLimitSettings) *PerModelRateLimitSettings {
	if s == nil {
		return nil
	}
	out := *s
	if s.Overrides != nil {
		out.Overrides = make(map[string]*PerModelRateLimitOverride, len(s.Overrides))
		for k, v := range s.Overrides {
			if v == nil {
				out.Overrides[k] = nil
				continue
			}
			ov := *v
			out.Overrides[k] = &ov
		}
	}
	return &out
}

func cloneBoolMap(m map[string]bool) map[string]bool {
	if m == nil {
		return nil
	}
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// TagBudgetConfig is one tag's spend ceiling (#2716). LimitMicros is USD
// micros in the budgetPeriod window; Period uses the same daily|weekly|
// monthly|total vocabulary the key budget's budgetPeriod column does, and an
// empty or unknown period resolves to monthly the same way.
type TagBudgetConfig struct {
	LimitMicros int64  `json:"limitMicros,omitempty"`
	Period      string `json:"period,omitempty"`
}

// WebhookEventsConfig selects which events fire to the operator webhook.
// Every event defaults off. MaskCredentials defaults ON: the field is a
// pointer so a stored row that never named it reads as "mask", not "send
// everything" — a payload must not start disclosing credentials because a
// newer build added the field.
type WebhookEventsConfig struct {
	Usage           bool  `json:"usage,omitempty"`
	Quota           bool  `json:"quota,omitempty"`
	Error           bool  `json:"error,omitempty"`
	MaskCredentials *bool `json:"maskCredentials,omitempty"`
}

// MaskingEnabled reports whether credential masking is on; the zero value
// (no stored maskCredentials member) means ON.
func (e WebhookEventsConfig) MaskingEnabled() bool {
	return e.MaskCredentials == nil || *e.MaskCredentials
}

func cloneTagBudgets(m map[string]TagBudgetConfig) map[string]TagBudgetConfig {
	if m == nil {
		return nil
	}
	out := make(map[string]TagBudgetConfig, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneComboStrategies(m map[string]ComboStrategy) map[string]ComboStrategy {
	if m == nil {
		return nil
	}
	out := make(map[string]ComboStrategy, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneProviderStrategies(m map[string]ProviderStrategy) map[string]ProviderStrategy {
	if m == nil {
		return nil
	}
	out := make(map[string]ProviderStrategy, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneCapacityAdapters(m map[string]CapacityAdapterEntry) map[string]CapacityAdapterEntry {
	if m == nil {
		return nil
	}
	out := make(map[string]CapacityAdapterEntry, len(m))
	for k, v := range m {
		v.Models = append([]string(nil), v.Models...)
		out[k] = v
	}
	return out
}

func cloneProviderOverrides(m map[string]ProviderOverrides) map[string]ProviderOverrides {
	if m == nil {
		return nil
	}
	out := make(map[string]ProviderOverrides, len(m))
	for k, v := range m {
		v.Headers = cloneStringMap(v.Headers)
		out[k] = v
	}
	return out
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneProviderThinking(m map[string]ProviderThinking) map[string]ProviderThinking {
	if m == nil {
		return nil
	}
	out := make(map[string]ProviderThinking, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// settingsInt coerces a settings value to a non-negative int, treating a
// missing or wrongly-typed entry as unset. The blob is hand-editable through
// the backup import, so a string where a number belongs is a real input.
func settingsInt(v any) int {
	switch t := v.(type) {
	case float64:
		if t > 0 {
			return int(t)
		}
	case int:
		if t > 0 {
			return t
		}
	}
	return 0
}

// stringMap coerces a decoded JSON value into map[string]string, skipping
// anything that is not a string. The settings blob is hand-editable through
// the backup import, so a wrong type there is a real input, not a bug to
// panic on.
func stringMap(v any) map[string]string {
	raw, ok := v.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, val := range raw {
		s, ok := val.(string)
		if !ok {
			continue
		}
		out[k] = s
	}
	return out
}
