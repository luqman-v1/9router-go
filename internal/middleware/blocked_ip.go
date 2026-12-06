package middleware

import (
	"net/http"
	"net/netip"
	"strings"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// EnforceBlockedIP checks whether the incoming client IP is on the blacklist.
// Fails open on lookup error; exempts loopback, dashboard routes, and an
// authenticated operator (valid session cookie or local CLI token) so an
// operator who self-banned a remote IP can still reach /api/blocked-ips to
// recover. The operator exemption is credential-gated, never path-gated, so it
// does not weaken enforcement for ordinary client traffic.
func EnforceBlockedIP(repo *db.Repo) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			// Dashboard routes and auth login are exempt to prevent operator lockout.
			if strings.HasPrefix(path, "/dashboard") || strings.HasPrefix(path, "/api/auth/login") || strings.HasPrefix(path, "/api/auth/reset-password") {
				next.ServeHTTP(w, r)
				return
			}
			// Authenticated operator recovery: a valid dashboard session or the
			// local CLI token proves an operator, who must be able to unblock an
			// IP even when the request itself comes from a blocked address. This
			// is checked before the blacklist so a self-ban is recoverable in-band.
			if auth.SessionValid(r) || auth.ValidCLIToken(r.Header.Get(auth.CLITokenHeader)) {
				next.ServeHTTP(w, r)
				return
			}

			ip := auth.LoginClientIP(r)
			if ip == "" || ip == "unknown" {
				next.ServeHTTP(w, r)
				return
			}
			if addr, err := netip.ParseAddr(ip); err == nil && addr.Unmap().IsLoopback() {
				next.ServeHTTP(w, r)
				return
			}

			if repo != nil {
				blocked, err := repo.IsIPBlocked(ip)
				if err != nil {
					log.Warn("blocked_ip", "blacklist lookup failed; failing open", "ip", ip, "error", err)
				} else if blocked {
					handlerutil.WriteJSONError(w, http.StatusForbidden, "Access denied")
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}
