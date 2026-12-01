package netx

import (
	"net"
	"net/http"
)

// InstallTransport points http.DefaultTransport at the resolver from Servers.
//
// net.DefaultResolver is consulted by callers that resolve a hostname
// themselves — the SSRF guard, the media probes — but an *http.Transport that
// carries no DialContext resolves through the package-level lookup, which
// Install does not reach. Roughly seventy clients in this binary are built as
// &http.Client{} with no Transport of their own and therefore inherit
// http.DefaultTransport, so patching its dialer is what actually fixes their
// DNS. Call it after Install, and only when Install returned true.
func InstallTransport() {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok || tr.DialContext != nil {
		// Either someone replaced the default already, or it has a dialer
		// that was chosen deliberately. Neither is ours to overwrite.
		return
	}
	dialer := &net.Dialer{Resolver: net.DefaultResolver}
	tr.DialContext = dialer.DialContext
}
