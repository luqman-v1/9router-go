package dashboard

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A connection that reports no quota windows must contribute "no data" to the
// dashboard aggregate, not an error and not a misleading empty state. The
// sibling connection that did report must keep rendering, and a depleted one
// must keep reading as depleted — the three states are what the row renderer
// branches on.
func TestOllamaQuotaAggregationToleratesUnreportedConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case key == "silent":
			// The new API answers with activity history only, and /api/balance
			// has nothing for this account either: no quota payload at all.
			w.Write([]byte(`{"activity":{}}`))
		case key == "depleted" && r.URL.Path == "/api/usage":
			w.Write([]byte(`{"limits":{"session":{"usage":1},"weekly":{"usage":1}}}`))
		case key == "depleted":
			w.Write([]byte(`{"Plan":"pro","CreatedAt":"2026-01-01T00:00:00Z"}`))
		case r.URL.Path == "/api/usage":
			w.Write([]byte(`{"limits":{"session":{"usage":0.25},"weekly":{"usage":0.5},"monthly":{"usage":0.1}}}`))
		default:
			w.Write([]byte(`{"Plan":"pro","CreatedAt":"2026-01-01T00:00:00Z"}`))
		}
	}))
	defer srv.Close()
	stubOllamaUsage(t, srv.URL+"/api/usage", srv.URL+"/api/me")
	stubOllamaBalance(t, srv.URL+"/api/balance")

	// The dashboard builds one entry per visible connection and hands the map
	// to the row renderer; a per-connection message there hides the quota
	// table, so the aggregate must stay usable.
	aggregate := map[string]map[string]any{}
	for _, conn := range []struct{ id, key string }{
		{"reported", "reported"},
		{"silent", "silent"},
		{"depleted", "depleted"},
	} {
		res := fetchOllamaUsage(context.Background(), conn.key)
		if strings.Contains(strings.ToLower(res.message), "error") ||
			strings.Contains(strings.ToLower(res.message), "invalid") {
			t.Fatalf("%s: aggregate entry is an error state: %q", conn.id, res.message)
		}
		aggregate[conn.id] = res.toResponse()
	}

	reported := aggregate["reported"]
	if got, ok := reported["quotas"].(map[string]any); !ok || len(got) == 0 {
		t.Fatalf("reported connection lost its quota rows: %v", reported)
	}
	if _, hasMessage := reported["message"]; hasMessage {
		t.Errorf("reported connection carries a message: %v", reported["message"])
	}
	session := reported["quotas"].(map[string]any)["Session (5h)"].(map[string]any)
	if pct := session["remainingPercentage"].(float64); math.Abs(pct-75) > 0.01 {
		t.Errorf("reported session remainingPercentage = %v, want 75", pct)
	}

	silent := aggregate["silent"]
	if got := silent["message"]; got != "Ollama Cloud did not report quota data for this connection." {
		t.Errorf("unreported connection message = %v", got)
	}
	if quotas, ok := silent["quotas"].(map[string]any); !ok || len(quotas) != 0 {
		t.Errorf("unreported connection quotas = %v, want an empty map", silent["quotas"])
	}
	if _, hasPlan := silent["plan"]; !hasPlan {
		t.Errorf("unreported connection dropped its plan: %v", silent)
	}

	depleted := aggregate["depleted"]
	depletedSession, ok := depleted["quotas"].(map[string]any)["Session (5h)"].(map[string]any)
	if !ok {
		t.Fatalf("depleted connection lost its quota rows: %v", depleted)
	}
	if pct := depletedSession["remainingPercentage"].(float64); pct != 0 {
		t.Errorf("depleted session remainingPercentage = %v, want 0", pct)
	}
	if _, hasMessage := depleted["message"]; hasMessage {
		t.Errorf("depleted connection carries a message: %v", depleted["message"])
	}
}
