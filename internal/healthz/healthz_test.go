package healthz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNextProbeDelay(t *testing.T) {
	// The schedule is indexed by the worst node in the cache, clamped at the
	// 300s ceiling and floored at the 30s default.
	cases := []struct {
		failures int
		want     time.Duration
	}{
		{-1, 30 * time.Second},
		{0, 30 * time.Second},
		{1, 60 * time.Second},
		{2, 120 * time.Second},
		{3, 300 * time.Second},
		{9, 300 * time.Second},
	}
	for _, tc := range cases {
		if got := nextProbeDelay(tc.failures); got != tc.want {
			t.Errorf("nextProbeDelay(%d) = %s, want %s", tc.failures, got, tc.want)
		}
	}
}

func TestIsLocalNodeURL(t *testing.T) {
	local := []string{
		"http://127.0.0.1:8080/v1",
		"http://localhost:1234/v1",
		"http://[::1]:8080/v1",
		"http://192.168.1.5:11434/v1",
		"http://10.0.0.2:5000",
		"http://172.16.0.1",
	}
	// Operator-listed Docker service names (host.docker.internal and
	// friends) resolve to loopback only through DNS; as a bare hostname the
	// string is neither an IP nor "localhost", so they stay unprobed —
	// the same conservative default the conservative Node check takes.
	remote := []string{
		"",
		"not a url",
		"https://api.example.com/v1",
		"https://8.8.8.8/v1",
		"https://openrouter.ai/api/v1",
		"http://host.docker.internal:8080",
	}
	for _, u := range local {
		if !isLocalNodeURL(u) {
			t.Errorf("isLocalNodeURL(%q) = false, want true", u)
		}
	}
	for _, u := range remote {
		if isLocalNodeURL(u) {
			t.Errorf("isLocalNodeURL(%q) = true, want false", u)
		}
	}
}

func TestRoutableLocalNodes(t *testing.T) {
	nodes := []localNode{
		{ID: "uuid-1", Type: "openai-compatible", Prefix: "acme", BaseURL: "http://127.0.0.1:8080/v1"},
		{ID: "uuid-2", Type: "openai-compatible", Prefix: "other", BaseURL: "http://127.0.0.1:9090/v1"},
		{ID: "uuid-3", Type: "ollama", Prefix: "lol", BaseURL: "https://api.public.example/v1"},
		{ID: "uuid-4", Type: "lmstudio", Prefix: "lms", BaseURL: "http://localhost:1234/v1"},
		{ID: "uuid-5", Type: "", Prefix: "solo", BaseURL: "http://127.0.0.1:5000/v1"},
		{ID: "uuid-6", Type: "", Prefix: "uniq", BaseURL: "http://127.0.0.1:5001/v1"},
		{ID: "uuid-7", Type: "openai-compatible", Prefix: "acme2", BaseURL: "http://127.0.0.1:5002/v1"},
		{ID: "uuid-8", Type: "", Prefix: "", BaseURL: "http://127.0.0.1:5003/v1"},
		{ID: "uuid-9", Prefix: "ghost", BaseURL: "http://127.0.0.1:5004/v1"},
	}
	// uuid-8 is addressed by an active connection; the shared
	// openai-compatible type is ambiguous, so a connection under that type
	// names none of the three nodes.
	active := map[string]bool{"uuid-8": true, "openai-compatible": true}
	// uuid-5 has a custom model under its id; uniq's prefix has a model row;
	// lmstudio is a registry type with always-visible models.
	models := map[string]bool{"uuid-5": true, "uniq": true, "lmstudio": true}

	got := routableLocalNodes(nodes, active, models)
	wantIDs := []string{"uuid-4", "uuid-5", "uuid-6", "uuid-8"}
	if len(got) != len(wantIDs) {
		t.Fatalf("routableLocalNodes returned %d nodes (%v), want %v", len(got), ids(got), wantIDs)
	}
	byID := map[string]bool{}
	for _, n := range got {
		byID[n.ID] = true
	}
	for _, id := range wantIDs {
		if !byID[id] {
			t.Errorf("node %s should be routable, got %v", id, ids(got))
		}
	}
	// The remote node and the unbacked ones stay out: probing a node the
	// gateway would never route to is pure cost.
	for _, id := range []string{"uuid-1", "uuid-2", "uuid-3", "uuid-7", "uuid-9"} {
		if byID[id] {
			t.Errorf("node %s must not be probed, got %v", id, ids(got))
		}
	}
}

func ids(nodes []localNode) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

func TestCheckNodeVerdicts(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer up.Close()
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer auth.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()

	cases := []struct {
		name     string
		baseURL  string
		prev     NodeStatus
		healthy  bool
		lastErr  string
		failures int
	}{
		{"200 is healthy", up.URL, NodeStatus{}, true, "", 0},
		{"401 is healthy", auth.URL, NodeStatus{}, true, "", 0},
		{"500 is unhealthy", broken.URL, NodeStatus{}, false, "HTTP 500", 1},
		{"failures carry", broken.URL, NodeStatus{ConsecutiveFailures: 2}, false, "HTTP 500", 3},
		{"success resets", up.URL, NodeStatus{ConsecutiveFailures: 5}, true, "", 0},
		{"dead node", "http://127.0.0.1:1/v1", NodeStatus{}, false, "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkNode(context.Background(), localNode{ID: "n", BaseURL: tc.baseURL}, tc.prev)
			if got.Healthy != tc.healthy {
				t.Errorf("healthy = %v, want %v (lastError=%q)", got.Healthy, tc.healthy, got.LastError)
			}
			if got.ConsecutiveFailures != tc.failures {
				t.Errorf("consecutiveFailures = %d, want %d", got.ConsecutiveFailures, tc.failures)
			}
			if tc.lastErr != "" && got.LastError != tc.lastErr {
				t.Errorf("lastError = %q, want %q", got.LastError, tc.lastErr)
			}
			if !tc.healthy && got.LastError == "" {
				t.Error("an unhealthy verdict must name its error")
			}
		})
	}
}

func TestSweepProbesRoutableNodesOnly(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer up.Close()

	src := sweepSources{
		nodes: func() ([]localNode, error) {
			return []localNode{
				{ID: "up", Prefix: "up", BaseURL: up.URL},
				{ID: "dead", Prefix: "dead", BaseURL: "http://127.0.0.1:1/v1"},
				{ID: "unused", Prefix: "unused", BaseURL: up.URL},
			}, nil
		},
		activeProviders: func() (map[string]bool, error) {
			return map[string]bool{"up": true, "dead": true}, nil
		},
		modelProviders: func() (map[string]bool, error) { return map[string]bool{}, nil },
	}

	sweep(context.Background(), src)

	snap := NodeSnapshot()
	byID := map[string]NodeStatus{}
	for _, s := range snap {
		byID[s.ID] = s
	}
	if len(byID) != 2 {
		t.Fatalf("sweep stored %d statuses, want the 2 routable nodes: %+v", len(byID), snap)
	}
	if !byID["up"].Healthy {
		t.Error("the answering node must read healthy")
	}
	if byID["dead"].Healthy || byID["dead"].LastError == "" {
		t.Error("the dead node must read unhealthy with an error")
	}
	if _, ok := byID["unused"]; ok {
		t.Error("a node with no connection and no model must not be probed")
	}

	// The deleted node is pruned, so a removed row stops reporting a stale
	// verdict.
	src.nodes = func() ([]localNode, error) {
		return []localNode{{ID: "up", Prefix: "up", BaseURL: up.URL}}, nil
	}
	sweep(context.Background(), src)
	snap = NodeSnapshot()
	if len(snap) != 1 || snap[0].ID != "up" {
		t.Errorf("after the delete, snapshot = %+v, want only up", snap)
	}
}

func TestHealthBodyCarriesStallCounters(t *testing.T) {
	resetStallForTest()
	body := string(HealthBody())
	want := `{"status":"ok","stall":{"count":0,"maxMs":0}}`
	if body != want {
		t.Fatalf("HealthBody() = %s, want %s", body, want)
	}
	recordTick(6*time.Second, 5*time.Second)
	body = string(HealthBody())
	want = `{"status":"ok","stall":{"count":1,"maxMs":6000}}`
	if body != want {
		t.Errorf("HealthBody() after a stall = %s, want %s", body, want)
	}
}

func TestDisableNodeSweep(t *testing.T) {
	orig := getenv
	defer func() { getenv = orig }()
	getenv = func(key string) string {
		if key == EnvDisableNodeSweep {
			return "yes"
		}
		return ""
	}
	if !disableNodeSweep() {
		t.Error("9ROUTER_DISABLE_LOCAL_HEALTHCHECK=yes must disable the sweep")
	}
	getenv = func(string) string { return "" }
	if disableNodeSweep() {
		t.Error("an unset kill switch must leave the sweep enabled")
	}
}
