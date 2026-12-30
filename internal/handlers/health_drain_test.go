package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
	"9router/proxy/internal/shutdown"
)

// A readiness probe must stop trusting this process the moment the drain
// begins. The drain's exit paths (the dashboard's RequestStop, the updater's
// restart hook, and main's SIGINT/SIGTERM path reaching the fx OnStop) all
// set shutdown.Cancel before in-flight work is asked to finish, so a 200
// served after that point keeps an external prober — or the headroom
// detector — routing work at a process whose listener is about to close.
//
// OmniRoute's gracefulShutdown.ts marks the server stopping before it drains
// and /healthz answers 503 for the whole drain; shutdown.Fired() is the same
// mark on the Go side.
func TestHealthAnswers503OnceTheDrainHasBegun(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	shutdown.TestReset()
	defer shutdown.TestReset()

	// Control: an idle gateway keeps its documented answer.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health before shutdown = %d, want 200", rec.Code)
	}
	// The payload grew the stall block with the local health check; the
	// contract pinned here is the leading status, not the whole body.
	if body := rec.Body.String(); !strings.HasPrefix(body, `{"status":"ok"`) {
		t.Errorf("GET /health body = %s, want the leading status ok", body)
	}

	// The drain begins: Cancel is what RequestStop and the fx OnStop hook
	// fire before in-flight requests are asked to finish.
	shutdown.Cancel()

	for _, path := range []string{"/health", "/api/health"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("GET %s while draining = %d, want 503", path, rec.Code)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
				t.Errorf("GET %s while draining CORS = %q, want * — a cross-origin probe must still read the refusal", path, got)
			}
		})
	}
}
