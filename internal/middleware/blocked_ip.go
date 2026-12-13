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
// Fails open on lookup error; exempts loopback and dashboard routes. An
// authenticated operator (valid session cookie or local CLI token) is exempt
// only on the exact blocklist-management recovery route (DELETE
// /api/blocked-ips), so a self-banned operator can unblock an IP in-band.
// Every other path — all engine traffic included — stays enforced even when
// the request carries dashboard credentials.
func EnforceBlockedIP(repo *db.Repo) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			// Dashboard routes and auth login are exempt to prevent operator lockout.
			if strings.HasPrefix(path, "/dashboard") || strings.HasPrefix(path, "/api/auth/login") || strings.HasPrefix(path, "/api/auth/reset-password") {
				next.ServeHTTP(w, r)
				return
			}
			// Authenticated operator recovery is scoped to the one management
			// route that can lift a self-ban: DELETE /api/blocked-ips. A valid
			// session or the local CLI token proves an operator; the narrow path
			// and method keep engine enforcement unchanged for every other
			// request, even one carrying dashboard credentials.
			if r.Method == http.MethodDelete && path == "/api/blocked-ips" &&
				(auth.SessionValid(r) || auth.ValidCLIToken(r.Header.Get(auth.CLITokenHeader))) {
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
				blocked, err := repo.IsIPBlockedContext(r.Context(), ip)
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
