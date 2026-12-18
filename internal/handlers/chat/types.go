package chat

import (
	"context"
	"net/http"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
	"9router/proxy/internal/promptcache"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/resilience"
	"9router/proxy/internal/semanticcache"
)

type comboStickyState struct {
	Index               int
	ConsecutiveUseCount int
	// ServingIndex is the model index currently owning the turn. Mid-turn
	// requests reuse it so a tool-use sequence stays on the same provider,
	// even after Index has advanced for the next turn.
	ServingIndex int
	// Space is the combo's initial configured target list the rotation pointer
	// lives in; Models is the list handed to the last rotation. Advancing the
	// pointer across a list that a capability or affinity filter shortened
	// skips whatever sat past the cut and, when a later seat served as a
	// fallback, serves the same model again next turn.
	Space  []string
	Models []string

	// Weighted round-robin state
	Sig            string
	CurrentWeights map[string]int
	LastSeat       string
	ServingRotated []string

	// LastUsed stamps the last request this state served. A conversation-keyed
	// entry makes this map client-driven and therefore unbounded without it
	// (AGENTS.md §4.G).
	LastUsed time.Time
}

// smartStickyEntry is one session's pinned model in the smart strategy.
type smartStickyEntry struct {
	Model    string
	LastUsed time.Time
}

// ChatHandler handles /v1/chat/completions (OpenAI) and /v1/messages (Claude) endpoints.
type ChatHandler struct {
	Repo       *db.Repo
	Client     *http.Client
	TokenSaver *shared.TokenSaverConfig
	// WebSearch/WebFetch execute model-issued web tool calls for the
	// hosted-web loop (`shapeOpenCodeFreeBody` replaces a hosted web_search /
	// web_fetch declaration with these functions, and the executor feeds the
	// results back to the model). Nil means the loop reports "unavailable" to
	// the model instead of failing the turn.
	WebSearch func(context.Context, string) (string, error)
	WebFetch  func(context.Context, string) (string, error)
	// RateLimiter is the process-wide limiter the request path charges against.
	// The handler holds it so the metering path can reconcile a TPM
	// reservation once the real usage is known: the estimate is taken
	// pre-dispatch, but only the response knows what the turn actually cost.
	RateLimiter   *middleware.RateLimiter
	SemanticCache *semanticcache.Cache
	// PromptCache is the byte-bounded exact-prompt cache. Distinct from
	// SemanticCache: this one keys on an identical request body and stores the
	// response verbatim, which is what makes its footprint predictable enough
	// to bound in bytes.
	PromptCache *promptcache.Cache
	// Resilience is the provider-level admission control: one breaker per
	// provider plus one semaphore per provider:account:proxy. In-memory and
	// process-local — the persisted per-connection model locks stay the
	// per-account layer, this one is per-provider and fast.
	Resilience  *resilience.Controller
	stickyMu    sync.Mutex
	stickyState map[string]*comboStickyState

	// strategyMu guards strategyState, the per-combo order state behind the
	// lkgp, least-used and strict-random orderings (combo_order_strategies.go).
	strategyMu    sync.Mutex
	strategyState map[string]*comboOrderState

	// sortMetrics/sortMu is the provider.sort snapshot cache: one TTL'd
	// fold of the requestDetails ring per handler, shared by every
	// steered request, so latency/throughput sorting costs nothing extra
	// on the hot path (provider_sort.go). Zero value serves an empty
	// snapshot, which degrades to no reordering until the first load.
	sortMu     sync.Mutex
	sortSnap   sortMetrics
	sortSnapAt time.Time
	// deprecationCache throttles kv writes when a provider retires a model:
	// every request at a dead combo entry arrives as a fresh 410, and each
	// one would otherwise upsert the same row.
	deprecationMu    sync.Mutex
	deprecationCache map[string]time.Time
	// cooldownCache throttles kv writes when a model is cooled down after a
	// live failure, so repeated failures within a single request window do not
	// hammer the kv table with identical cooldown upserts.
	cooldownCache map[string]time.Time
	// smartSticky pins the model a session's smart-routed combo settles on,
	// so later turns reuse the provider holding the warm prompt cache.
	smartStickyMu sync.Mutex
	smartSticky   map[string]smartStickyEntry
	// timeoutBench holds, per combo member, when its response-timeout grace
	// period ends. See benchTimedOutModel.
	timeoutBenchMu sync.Mutex
	timeoutBench   map[string]time.Time
	// comboBudgetMu guards comboBudget, the per-combo call counter behind the
	// BudgetCalls admission gate. See comboBudgetExhausted.
	comboBudgetMu sync.Mutex
	comboBudget   map[string]*comboBudgetCounter
	// SessionAffinity pins client sessions to upstream connection accounts.
	sessionAffinityMu sync.Mutex
	SessionAffinity   *SessionAffinityStore
}

// Type aliases for shared types
type ModelInfo = shared.ModelInfo

// ProviderConnection is the stored connection row.
type ProviderConnection = models.ProviderConnection
type ConnectionData = shared.ConnectionData
type UsageLogInfo = shared.UsageLogInfo
type streamMetrics = shared.StreamMetrics
type upstreamError = proxy.UpstreamError

// StartCacheJanitor starts the semantic cache's periodic sweep for this
// handler's store. Only the long-lived boot wires this; transient
// constructions (dashboard sub-handlers) must not — one janitor per
// construction leaked until the integration suite spent its budget parked on
// their tickers.
func (h *ChatHandler) StartCacheJanitor() {
	h.SemanticCache.StartJanitor()
}
