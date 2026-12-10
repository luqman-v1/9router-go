package opencode

import "strings"

// Model ids the OpenCode CLI serves on its free tier, without a signed-in
// account. The gateway publishes the same ids under its own provider, so a
// client asks for `opencode-acp/<model>` and the CLI is asked for
// `opencode/<model>`.
//
// The roster is the one the CLI advertised in session/new on opencode 2.5.1,
// measured in an isolated home like the gateway's own. A signed-in account
// serves more; the turn checks the CLI's own catalogue, so a model outside
// this list is still accepted and fails loudly only when the account cannot
// run it.
//
// The windows behind these ids live in internal/providers (the models.dev
// per-gateway `opencode` entry and the zen feed agree).
var freeTierModels = []string{
	"big-pickle",
	"deepseek-v4.1-flash-free",
	"flint-v1.1-free",
	"hy4-flash-free",
	"iceman-free",
	"mimo-v2.6-flash-free",
	"muse-ember-1.1-free",
	"nemotron-3.5-lightning-free",
	"nemotron-3.5-super-vl-free",
	"seaglass-alpha-free",
	"subq-savant-1.4-free",
	"tidepool-alpha-free",
}

// ResolveModel maps a caller-supplied model id to the model the OpenCode CLI
// should run, reduced to its bare id. The bool reports whether the id was
// accepted; callers must return a clear error when false rather than falling
// back to a default model.
//
// A client may ask for the model under the provider's published prefix
// ("ocacp/big-pickle"), and the body is forwarded with that id intact. The
// prefix is this lane's own, so it is stripped; a prefix naming another
// provider is not a model of this lane.
//
// The bare id is resolved against the CLI's own catalogue in the turn, which
// is what decides the wire id: the CLI namespaces a model by the provider that
// serves it, and that provider is the CLI's business, not the gateway's.
func ResolveModel(model string) (string, bool) {
	m := strings.TrimSpace(model)
	if m == "" {
		return "", false
	}
	for _, prefix := range []string{"opencode-acp/", "ocacp/", "opencode/"} {
		if rest, ok := strings.CutPrefix(m, prefix); ok {
			m = strings.TrimSpace(rest)
			break
		}
	}
	if m == "" {
		return "", false
	}
	// The CLI parses a model reference as "<provider>/<id>"; an id carrying a
	// slash or a hash would name a different provider or a variant, so it
	// cannot be used as one id.
	if strings.ContainsAny(m, "/#") {
		return "", false
	}
	return m, true
}

// resolveWireModel picks the id the CLI knows the model by, from the
// catalogue it published.
//
// The catalogue lists the models namespaced by their provider
// ("opencode/big-pickle"). A bare model id may be offered by more than one
// provider, so this lane's own provider wins; otherwise the id must be
// unambiguous, because guessing would serve a model the caller did not ask
// for.
//
// An empty catalogue means the CLI published none, and the lane's own
// provider namespace is used.
func resolveWireModel(bare string, catalogue []string) (string, bool) {
	if len(catalogue) == 0 {
		return "opencode/" + bare, true
	}
	var matches []string
	for _, entry := range catalogue {
		if modelBaseID(entry) == bare {
			matches = append(matches, entry)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	for _, entry := range matches {
		if strings.HasPrefix(entry, "opencode/") {
			return entry, true
		}
	}
	return "", false
}

// modelBaseID is the model id without its provider namespace.
func modelBaseID(entry string) string {
	if _, rest, ok := strings.Cut(entry, "/"); ok {
		return rest
	}
	return entry
}

// AvailableModels is the free roster the OpenCode CLI serves without a
// signed-in account.
func AvailableModels() []string {
	return append([]string(nil), freeTierModels...)
}
