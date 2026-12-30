//go:build integration

package integration

import (
	"net/http"
	"testing"

	"9router/proxy/internal/auth"
)

// The real server mounts its dashboard routes in SetupDashboardRoutes, a table
// separate from the one the package tests mount, so a route registered in only
// one of them 404s in production. The always-protected gate refuses an engine
// client API key on this operator control — the CLI token is the operator
// credential that gate admits.
func TestDashboardSecurityLockoutsRouteIsMounted(t *testing.T) {
	env := newEnv(t)

	res := env.Get(t, "/api/security/lockouts",
		WithoutAPIKey(),
		WithHeader(auth.CLITokenHeader, auth.CLIToken()),
	)
	if res.Status == http.StatusNotFound {
		t.Fatal("GET /api/security/lockouts = 404: the route is missing from SetupDashboardRoutes")
	}
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d, want %d", res.Status, http.StatusOK)
	}

	// A request without the unlock body is refused by the handler itself,
	// proving the POST is reachable too.
	res = env.Post(t, "/api/security/lockouts", map[string]any{"action": "nonsense"},
		WithoutAPIKey(),
		WithHeader(auth.CLITokenHeader, auth.CLIToken()),
	)
	if res.Status == http.StatusNotFound {
		t.Fatal("POST /api/security/lockouts = 404: the route is missing from SetupDashboardRoutes")
	}
	if res.Status != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d — an unknown action must be refused", res.Status, http.StatusBadRequest)
	}
}

// Clearing a login lockout re-opens the login route for that IP: a client API
// key handed to a tenant must never be able to weaken the dashboard's
// brute-force protection, and an install with login disabled must not expose
// the unlock to anyone who can reach the port. The same rule /api/blocked-ips
// already follows.
func TestDashboardSecurityLockoutsRejectEngineAPIKey(t *testing.T) {
	env := newEnv(t)

	res := env.Get(t, "/api/security/lockouts")
	if res.Status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d — an engine client API key must not reach the lockout surface", res.Status, http.StatusUnauthorized)
	}
}
