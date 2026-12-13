// Package opencode implements the Agent Client Protocol (ACP) transport for
// the official OpenCode CLI (`opencode acp`). It backs the opencode-acp
// provider, which stays strictly independent from the HTTP-based opencode,
// opencode-go and opencode-zen providers.
//
// The protocol is newline-delimited JSON-RPC 2.0 over the child process's
// stdin/stdout; the shared transport lives in internal/acp. What is specific
// to the OpenCode CLI and lives here:
//
//   - the model catalogue (the CLI's own provider/model ids),
//   - the model switch, which OpenCode exposes as a session config option
//     rather than a session/set_model method,
//   - the config file the gateway writes to give the agent the client's own
//     tools and to keep it away from the host filesystem.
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
