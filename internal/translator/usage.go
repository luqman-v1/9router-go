package translator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type pendingFragment struct {
	data      []byte
	createdAt time.Time
}

var (
	statesMu sync.Mutex
	states   = make(map[string]*StreamState)
	// pendingJSON holds the tail of a truncated SSE JSON payload, keyed by
	// sessionKey, until the continuation chunk arrives. Some upstreams (opencode
	// free-tier) split a single JSON object across multiple SSE events.
	pendingJSON = make(map[string]pendingFragment)
	// promptEstimates holds a body-size token estimate per sessionKey, seeded
	// before the stream starts. It stands in for the client-facing input
	// token count when the upstream never reports usage at all (a chat
	// upstream that ignores stream_options.include_usage), so the client's
	// context meter still moves and auto-compact can fire. Estimates are not
	// usage: they never enter state.Usage or the analytics path.
	promptEstimates = make(map[string]promptEstimate)
)

type promptEstimate struct {
	tokens    int
	createdAt time.Time
}

// SeedStreamPromptEstimate records the request-body token estimate for a
// session before its first chunk is translated. A non-positive estimate is
// "unknown" and is ignored.
func SeedStreamPromptEstimate(sessionKey string, tokens int) {
	if sessionKey == "" || tokens <= 0 {
		return
	}
	statesMu.Lock()
	defer statesMu.Unlock()
	promptEstimates[sessionKey] = promptEstimate{tokens: tokens, createdAt: time.Now()}
}

func promptEstimateFor(sessionKey string) int {
	if sessionKey == "" {
		return 0
	}
	statesMu.Lock()
	defer statesMu.Unlock()
	est, ok := promptEstimates[sessionKey]
	if !ok {
		return 0
	}
	delete(promptEstimates, sessionKey)
	return est.tokens
}

const maxPendingJSON = 1 << 20 // 1 MiB

var sessionCounter atomic.Uint64

var sessionNow = time.Now

// NewSessionKey returns a key that no other live call can produce. The
// counter makes it unique within the process; the timestamp keeps it sortable
// and lets the stale-state pruner work on age.
func NewSessionKey(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, sessionNow().UnixNano(), sessionCounter.Add(1))
}

// isTruncatedJSON reports whether the chunk failed to parse because the
// payload ended mid-object. The v2 decoder reports every truncation shape as
// a *jsontext.SyntacticError that unwraps to io.ErrUnexpectedEOF, so the
// classification survives wrapping instead of matching the message text.
func isTruncatedJSON(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF)
}

var pruneInterval = 30 * time.Second

var lastPruneAt time.Time

func pruneStaleStatesLocked() {
	if len(states) < 50 && len(pendingJSON) < 50 && len(promptEstimates) < 50 {
		return
	}
	now := time.Now()
	lastPruneAt = now
	for k, v := range states {
		if v == nil || v.CreatedAt.IsZero() || now.Sub(v.CreatedAt) > 10*time.Minute {
			delete(states, k)
			delete(pendingJSON, k)
		}
	}
	for k, f := range pendingJSON {
		if f.createdAt.IsZero() || now.Sub(f.createdAt) > 10*time.Minute {
			delete(pendingJSON, k)
		}
	}
	for k, e := range promptEstimates {
		if e.createdAt.IsZero() || now.Sub(e.createdAt) > 10*time.Minute {
			delete(promptEstimates, k)
		}
	}
}

func pruneStaleStatesLockedThrottled() {
	if len(states) < 50 && len(pendingJSON) < 50 && len(promptEstimates) < 50 {
		return
	}
	now := time.Now()
	if now.Sub(lastPruneAt) < pruneInterval {
		return
	}
	pruneStaleStatesLocked()
}

// GetStreamUsage returns the accumulated usage for a stream session and removes it.
func GetStreamUsage(sessionKey string) *OpenAIUsage {
	statesMu.Lock()
	defer statesMu.Unlock()
	pruneStaleStatesLocked()
	delete(pendingJSON, sessionKey)
	delete(promptEstimates, sessionKey)
	if state, ok := states[sessionKey]; ok {
		delete(states, sessionKey)
		if state.Usage != nil {
			usage := *state.Usage
			return &usage
		}
	}
	return nil
}

// ClearStreamState removes a stream session state and any buffered fragment.
func ClearStreamState(sessionKey string) {
	statesMu.Lock()
	defer statesMu.Unlock()
	pruneStaleStatesLocked()
	delete(states, sessionKey)
	delete(pendingJSON, sessionKey)
	delete(promptEstimates, sessionKey)
}

// Global last-usage capture for the non-streaming path.
// Deprecated: use SetUsage and GetAndClearUsage with context instead.
var lastUsage *OpenAIUsage
var lastUsageMu sync.Mutex

// SetLastUsage stores usage from a completed stream translation.
// Deprecated: use SetUsage instead.
func SetLastUsage(u *OpenAIUsage) {
	lastUsageMu.Lock()
	defer lastUsageMu.Unlock()
	lastUsage = u
}

// GetAndClearLastUsage returns and clears the stored last usage.
// Deprecated: use GetAndClearUsage instead.
func GetAndClearLastUsage() *OpenAIUsage {
	lastUsageMu.Lock()
	defer lastUsageMu.Unlock()
	u := lastUsage
	lastUsage = nil
	return u
}

type requestedModelCtxKey struct{}

func WithRequestedModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, requestedModelCtxKey{}, model)
}

func RequestedModelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(requestedModelCtxKey{}).(string); ok {
		return v
	}
	return ""
}

// SeedStreamState pre-seeds a stream session with the requested model so message_start
// echoes the client's model instead of the provider's chunk model (decolua/9router#3693).
func SeedStreamState(sessionKey, model string) {
	if sessionKey == "" || model == "" {
		return
	}
	statesMu.Lock()
	defer statesMu.Unlock()
	pruneStaleStatesLocked()
	if state, ok := states[sessionKey]; ok {
		if state.Model == "" {
			state.Model = model
		}
		return
	}
	states[sessionKey] = &StreamState{
		CreatedAt:      time.Now(),
		MessageId:      "",
		Model:          model,
		ToolCalls:      make(map[int]ToolCallState),
		ToolArgBuffers: make(map[int]*strings.Builder),
	}
}

type usageCtxKey struct{}

type usageHolder struct {
	mu    sync.Mutex
	usage *OpenAIUsage
}

// WithUsageCapture returns a new context that captures usage per-request.
func WithUsageCapture(ctx context.Context) context.Context {
	return context.WithValue(ctx, usageCtxKey{}, &usageHolder{})
}

// SetUsage stores usage in the request context. Falls back to global if context has no holder.
func SetUsage(ctx context.Context, u *OpenAIUsage) {
	if ctx != nil {
		if h, ok := ctx.Value(usageCtxKey{}).(*usageHolder); ok {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.usage = u
			return
		}
	}
	// Fallback to global for backward compatibility
	SetLastUsage(u)
}

// GetAndClearUsage retrieves and clears usage from the request context (or global fallback if no holder).
func GetAndClearUsage(ctx context.Context) *OpenAIUsage {
	if ctx != nil {
		if h, ok := ctx.Value(usageCtxKey{}).(*usageHolder); ok {
			h.mu.Lock()
			defer h.mu.Unlock()
			u := h.usage
			h.usage = nil
			return u
		}
	}
	return GetAndClearLastUsage()
}

type promptEstimateCtxKey struct{}

// WithPromptEstimate stores a pre-computed input-token estimate on the request
// context. Zero means "no estimate" and is the natural zero value.
func WithPromptEstimate(ctx context.Context, tokens int) context.Context {
	return context.WithValue(ctx, promptEstimateCtxKey{}, tokens)
}

// PromptEstimateFromContext returns the seeded estimate, or 0 when none.
func PromptEstimateFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if v, ok := ctx.Value(promptEstimateCtxKey{}).(int); ok {
		return v
	}
	return 0
}

// PricingSeed is the (provider, model) pair the gateway prices a request
// with — the pair the ledger's usageHistory row names.
type PricingSeed struct {
	Provider string
	Model    string
}

type pricingSeedCtxKey struct{}

// WithPricingSeed stores the pricing pair on the request context. Empty
// fields mean "no seed" and stamp nothing.
func WithPricingSeed(ctx context.Context, provider, model string) context.Context {
	return context.WithValue(ctx, pricingSeedCtxKey{}, PricingSeed{Provider: provider, Model: model})
}

// PricingSeedFromContext returns the seeded pair, or the zero value when none.
func PricingSeedFromContext(ctx context.Context) PricingSeed {
	if ctx == nil {
		return PricingSeed{}
	}
	if v, ok := ctx.Value(pricingSeedCtxKey{}).(PricingSeed); ok {
		return v
	}
	return PricingSeed{}
}

// SeedStreamPricing records the pair the ledger prices this stream with, so
// the terminal usage block stamps the same cost the usageHistory row records.
// Safe before the first chunk: it creates the session the same way
// SeedStreamState does.
func SeedStreamPricing(sessionKey, provider, model string) {
	if sessionKey == "" || provider == "" || model == "" {
		return
	}
	statesMu.Lock()
	defer statesMu.Unlock()
	pruneStaleStatesLocked()
	state, ok := states[sessionKey]
	if !ok {
		state = &StreamState{
			CreatedAt:      time.Now(),
			ToolCalls:      make(map[int]ToolCallState),
			ToolArgBuffers: make(map[int]*strings.Builder),
		}
		states[sessionKey] = state
	}
	state.PricingProvider = provider
	state.PricingModel = model
}
