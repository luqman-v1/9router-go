package opencode

import (
	"errors"

	"9router/proxy/internal/acp"
)

// DefaultManager is the process-wide bounded worker pool for the
// opencode-acp provider. The gateway runs on a small box, so the number of
// concurrent CLI workers is capped rather than unbounded.
var DefaultManager = acp.NewManager(acp.ManagerOptions{})

// Errors surfaced to the executor for HTTP status mapping.
var (
	ErrAuth  = errors.New("opencode-acp authentication failed; sign in with `opencode auth login`")
	ErrQuota = errors.New("opencode-acp quota exhausted")
	// ErrFreeLimit is the anonymous free-tier gate refusing this egress
	// (the upstream's FreeUsageLimitError). It also matches ErrQuota, but
	// the chat handler reads it separately: a free-tier refusal is a verdict
	// on the egress, so the proxy walk moves to the next one instead of
	// parking the connection.
	ErrFreeLimit = errors.New("opencode-acp free tier limit reached for this egress")
	ErrPolicy    = errors.New("opencode-acp account disabled or policy violation")
	ErrBinary    = errors.New("opencode binary not found; set OPENCODE_PATH")
	ErrNoModel   = errors.New("opencode-acp model is not in the opencode catalogue")
	ErrStall     = errors.New("opencode-acp agent returned only a status message and no answer")
)
