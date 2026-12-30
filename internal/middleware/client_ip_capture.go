package middleware

import (
	"net/http"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/handlerutil"
)

// CaptureClientIP stamps the request's client attribution onto the context so
// the usage recorders can write one per-request spam row without re-deriving
// the address per handler (issue #2661, behaviour from 9router-pro
// v0.5.109-pro.29's "Spam IP capture fix").
//
// The IP comes from auth.LoginClientIP — the exact derivation EnforceBlockedIP
// blocks on — so the IP the ranking shows is the IP a block from the same view
// will reject. A tunnel or reverse-proxy hop resolves through the trusted
// -proxy settings instead of collapsing every client into the proxy's socket
// address, and a client-supplied XFF is honored only when the hop is trusted:
// a spoofed forwarding header never mints a bucket under someone else's IP.
//
// Always on, no settings gate: the ranking is the data that tells the operator
// who to block, and a capture that only starts after the first block could
// never show them that. The stamp itself is two small strings in the request
// context; the row write rides the off-path usage writer, so the hot path
// gains no I/O.
func CaptureClientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta := handlerutil.ClientMeta{IP: auth.LoginClientIP(r), Country: auth.ClientCountry(r)}
		next.ServeHTTP(w, r.WithContext(handlerutil.WithClientMeta(r.Context(), meta)))
	})
}
