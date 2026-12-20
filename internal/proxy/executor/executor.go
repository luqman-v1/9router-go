package executor

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// LeaseStore is the cross-process session coordination backend,
// implemented by *db.Repo over upstream_leases. A nil store means
// single-process mode: memory cache only, exactly like before.
type LeaseStore interface {
	ReadLease(scope, key string) (*db.Lease, error)
	AcquireLease(scope, key, value string, ttl time.Duration) (bool, error)
	ReleaseLease(scope, key, value string) error
}

// Request holds all inputs for an executor.
type Request struct {
	Ctx            context.Context
	Client         *http.Client
	Config         *providers.ProviderConfig
	Provider       string // canonical provider id; provider-scoped wire rules key off it
	APIKey         string
	Body           []byte
	IsStream       bool
	ClaudeClient   bool // /v1/messages client: body is Claude Messages, response must be translated back
	TranslateResp  bool
	ConnectionID   string            // for OAuth refresh by fallback
	AuthType       string            // connection authType column ("oauth", "mcode-lease", ...)
	APIKeyID       string            // authenticated key id for signature scoping
	SessionID      string            // client session / conversation id
	Leases         LeaseStore        // cross-process lease backend (nil = memory only)
	ConnData       map[string]any    // connection providerSpecificData (e.g. fingerprintId for client cloaking)
	ModelName      string            // extracted model name
	Endpoint       string            // custom URL override (azure)
	ToolNameMap    map[string]string // claude OAuth tool-cloak map (suffixed -> original)
	UpstreamClaude bool              // upstream responds in Claude format while client sent OpenAI format
	// LiftReasoningAliases marks a lane whose upstream streams thinking under
	// the vendor aliases (reasoning / reasoning_details[]) instead of
	// reasoning_content (OpenCode Free's MiMo route); the passthrough adds
	// reasoning_content so OpenAI-shaped clients see the thinking.
	LiftReasoningAliases bool
	ResponseBuf          io.Writer // writer to capture response text for token estimation & logging
	StartTime            time.Time // request start time for TTFT tracking
	TTFT                 *int64    // pointer to TTFT metric (ms to first chunk)
	// ACPCredentials resolves the OAuth credential pair for ACP-style
	// providers (agy-acp). Set by the chat handler so the executor can
	// refresh/reference an antigravity connection without owning the DB.
	ACPCredentials func(ctx context.Context, connData map[string]any, connectionID string) (accessToken, refreshToken string, expiresAt time.Time, err error)
	// PersistCredentials writes credentials rotated during a request back to
	// the connection row. Provider-scoped: AutoClaw rotates refresh_token on
	// every refresh, and reusing the old one breaks the next request once the
	// dedup cache expires.
	PersistCredentials func(ctx context.Context, connectionID string, accessToken, refreshToken string) error
	// OnUpstreamError is an optional provider-scoped retry hook. It receives
	// the upstream status and a bounded copy of the error body and returns a
	// rewritten request body when the refusal is caused by a fixable param
	// (Mistral Vibe's reasoning_effort snap). The executor replays at most
	// once; leaving it nil keeps the ordinary single-attempt path.
	OnUpstreamError func(status int, detail []byte) ([]byte, bool)
	// WebSearch/WebFetch execute a model-issued web tool call for the
	// hosted-web loop (opencode_hosted_web.go). The chat handler wires them to
	// the gateway's own /v1/search and /v1/web/fetch lanes; nil reports the
	// capability as unavailable to the model instead of failing the turn.
	WebSearch func(ctx context.Context, query string) (string, error)
	WebFetch  func(ctx context.Context, url string) (string, error)
	// ProxyURL is the connection's resolved dialable egress proxy for this
	// attempt, set by the chat handler from the same resolution that picks
	// the HTTP client's transport. Subprocess lanes (the ACP executors)
	// cannot dial through req.Client, so they receive the URL here and
	// point the child's environment at it. Empty means direct/ambient.
	// Edge-relay URLs are never carried here: a relay speaks a header
	// protocol, not CONNECT, and a subprocess cannot be pointed at it.
	ProxyURL string
}

// markTTFT stamps the time-to-first-token on the first emitted chunk, once.
// The usage recorder reads metrics.TTFT into latency.ttft for the dashboard
// detail row; a stream that never calls this records TTFT as unseen (0),
// which renders as "— (non-stream)" and is excluded from the TTFT averages.
// Every streaming executor must call it before flushing the first
// client-visible frame — the semantic first token, not the first byte or an
// empty role-only delta. startTime comes from req.StartTime so the value
// matches what the chat handler measures. Taking the ttft pointer directly
// lets per-chunk call sites skip building a throwaway Request.
func markTTFT(ttft *int64, startTime time.Time) {
	if ttft == nil || *ttft != 0 {
		return
	}
	if startTime.IsZero() {
		startTime = time.Now()
	}
	*ttft = time.Since(startTime).Milliseconds()
}

// Executor forwards a request upstream and writes the response.
type Executor func(w http.ResponseWriter, req *Request) error

type executorFactory func() Executor

var (
	registryMu sync.RWMutex
	registry   = map[string]executorFactory{}
)

// Register adds an executor factory for the given provider name.
func Register(provider string, fn executorFactory) {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[provider] = fn
}

// Get returns the executor for the given provider, or nil if not found.
func Get(provider string) Executor {
	registryMu.RLock()
	defer registryMu.RUnlock()
	fn, ok := registry[provider]
	if !ok {
		return nil
	}
	return fn()
}

// Default returns the default OpenAI-compat executor.
func Default() Executor { return ForwardOpenAI }

// Release clears internal byte buffers and maps so memory can be collected
// immediately following upstream dispatch.
func (r *Request) Release() {
	if r == nil {
		return
	}
	r.Body = nil
	r.ConnData = nil
	r.ToolNameMap = nil
}
