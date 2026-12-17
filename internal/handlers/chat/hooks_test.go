package chat

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/middleware"
)

// Operator HTTP hooks (issue #2715): settings-defined URLs that receive the
// request or response JSON around every dispatch — the LiteLLM custom-callback
// surface adapted to HTTP callouts. Every test here drives the real
// HandleChatCompletions path with hooks configured through the same settings
// store the dashboard writes, so the contract pinned is the one a client sees.

const hookUpstreamAnswer = `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"upstream-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

type recordingUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
}

func (u *recordingUpstream) lastBody() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) == 0 {
		return ""
	}
	return u.bodies[len(u.bodies)-1]
}

func (u *recordingUpstream) calls() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.bodies)
}

// hookUpstream answers a chat completion and records every request body.
func hookUpstream() *recordingUpstream {
	u := &recordingUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := readAll(r)
		u.mu.Lock()
		u.bodies = append(u.bodies, string(raw))
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(hookUpstreamAnswer))
	}))
	return u
}

// hookEndpoint is a stand-in pre/post-call hook. It records every payload it
// receives and answers with the case's scripted status and body.
type hookEndpoint struct {
	*httptest.Server
	mu       sync.Mutex
	payloads []string
}

func (e *hookEndpoint) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.payloads)
}

func (e *hookEndpoint) lastPayload() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.payloads) == 0 {
		return ""
	}
	return e.payloads[len(e.payloads)-1]
}

func newHookEndpoint(status int, body string, delay time.Duration) *hookEndpoint {
	e := &hookEndpoint{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := readAll(r)
		e.mu.Lock()
		e.payloads = append(e.payloads, string(raw))
		e.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	return e
}

// hookEnv boots the gateway against a fake deepseek upstream and writes the
// given hook settings through the same store the dashboard uses.
func hookEnv(t *testing.T, settings map[string]any) (*httptest.ResponseRecorder, *recordingUpstream) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id IN ('conn-1', 'conn-2')`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	upstream := hookUpstream()
	t.Cleanup(upstream.Close)
	data, _ := json.Marshal(map[string]any{"apiKey": "sk-hook-test-key", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-hooks', 'deepseek', 'apikey', 'Hook DeepSeek', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(data)); err != nil {
		t.Fatalf("insert hook connection: %v", err)
	}

	repo := db.NewRepo(database)
	if settings != nil {
		if err := repo.UpdateSettingsRaw(settings); err != nil {
			t.Fatalf("write hook settings: %v", err)
		}
	}

	handler := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	// The request-ID middleware is part of the real stack; wrapping here is
	// what puts the id on the context the hook payload carries.
	wrapped := middleware.RequestID(http.HandlerFunc(handler.HandleChatCompletions))
	wrapped.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hi"}],"stream":false}`)))
	return rec, upstream
}

func hookSettings(stage string, entries ...map[string]any) map[string]any {
	key := "preCallHooks"
	if stage == "post_call" {
		key = "postCallHooks"
	}
	list := make([]any, 0, len(entries))
	for _, e := range entries {
		list = append(list, e)
	}
	return map[string]any{key: list}
}

// A pre-call hook's 4xx is the hook's own verdict: the request never reaches
// the upstream, and the hook's status and body are what the client receives.
func TestPreCallHookRejectStopsRequest(t *testing.T) {
	hook := newHookEndpoint(http.StatusForbidden, `{"error":{"message":"denied by pre-call hook"}}`, 0)
	t.Cleanup(hook.Close)
	rec, upstream := hookEnv(t, hookSettings("pre_call", map[string]any{"url": hook.URL, "timeoutMs": 2000}))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 from the hook; body: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":{"message":"denied by pre-call hook"}}` {
		t.Errorf("body = %q, want the hook's own body", got)
	}
	if upstream.calls() != 0 {
		t.Errorf("upstream was dialed %d times; a pre-call rejection must stop before dispatch", upstream.calls())
	}
	if hook.calls() != 1 {
		t.Errorf("hook calls = %d, want 1", hook.calls())
	}
}

// A pre-call hook that answers 200 with a body rewrites the request the
// upstream receives.
func TestPreCallHookMutationReachesUpstream(t *testing.T) {
	var mu sync.Mutex
	var seen string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := readAll(r)
		var payload struct {
			Stage string         `json:"stage"`
			Body  jsontext.Value `json:"body"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Errorf("hook payload is not parseable: %v", err)
		}
		mutated := strings.Replace(string(payload.Body), `"hi"`, `"mutated by hook"`, 1)
		mu.Lock()
		seen = mutated
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(mutated))
	}))
	t.Cleanup(hook.Close)

	rec, upstream := hookEnv(t, hookSettings("pre_call", map[string]any{"url": hook.URL, "timeoutMs": 2000}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	mutated := seen
	mu.Unlock()
	if !strings.Contains(mutated, "mutated by hook") {
		t.Errorf("hook returned %q, want its own mutation of the request body", mutated)
	}
	if last := upstream.lastBody(); !strings.Contains(last, "mutated by hook") {
		t.Errorf("upstream received %q, want the hook-mutated body", last)
	}
}

// Two pre-call hooks run in list order and each sees the previous one's
// mutation, the way LiteLLM chains callbacks.
func TestPreCallHooksChainInOrder(t *testing.T) {
	first := chainHook("hi", "from-A")
	second := chainHook("from-A", "from-A-and-B")
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)

	rec, upstream := hookEnv(t, hookSettings("pre_call",
		map[string]any{"url": first.URL, "timeoutMs": 2000},
		map[string]any{"url": second.URL, "timeoutMs": 2000}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if last := upstream.lastBody(); !strings.Contains(last, "from-A-and-B") {
		t.Errorf("upstream received %q, want hook B's marker — proof B saw A's output", last)
	}
}

// chainHook renames the user message's content from one marker to another, so
// hook B only produces its own marker when it received hook A's output — the
// order of two hooks is observable at the upstream.
func chainHook(from, to string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := readAll(r)
		var payload struct {
			Body jsontext.Value `json:"body"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return
		}
		mutated := strings.Replace(string(payload.Body), `"content":"`+from+`"`, `"content":"`+to+`"`, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(mutated))
	}))
}

// A hook that cannot be reached must not break the request: fail-open is the
// default, and the request proceeds to the upstream untouched.
func TestPreCallHookFailureFailsOpen(t *testing.T) {
	rec, upstream := hookEnv(t, hookSettings("pre_call", map[string]any{"url": "http://127.0.0.1:1", "timeoutMs": 500}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (fail-open); body: %s", rec.Code, rec.Body.String())
	}
	if upstream.calls() != 1 {
		t.Errorf("upstream calls = %d, want 1", upstream.calls())
	}
}

// blocking: true turns a hook infrastructure failure into a refusal the
// client sees, before anything is dispatched.
func TestPreCallHookFailureBlockingStopsRequest(t *testing.T) {
	rec, upstream := hookEnv(t, hookSettings("pre_call", map[string]any{"url": "http://127.0.0.1:1", "timeoutMs": 500, "blocking": true}))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (blocking hook failure); body: %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("client cannot parse the hook failure body: %v\nbody: %s", err, rec.Body.String())
	}
	if envelope.Error.Type != "hook_error" {
		t.Errorf("error.type = %q, want hook_error", envelope.Error.Type)
	}
	if upstream.calls() != 0 {
		t.Errorf("upstream was dialed %d times; a blocking hook failure must stop before dispatch", upstream.calls())
	}
}

// Every hook call is timeout-bounded: a hung endpoint delays the request by
// the configured timeout, not by however long the endpoint stalls.
func TestPreCallHookTimeoutFailsOpen(t *testing.T) {
	hook := newHookEndpoint(http.StatusOK, "", 3*time.Second)
	t.Cleanup(hook.Close)

	start := time.Now()
	rec, upstream := hookEnv(t, hookSettings("pre_call", map[string]any{"url": hook.URL, "timeoutMs": 150}))
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (timed-out hook fails open); body: %s", rec.Code, rec.Body.String())
	}
	if upstream.calls() != 1 {
		t.Errorf("upstream calls = %d, want 1", upstream.calls())
	}
	if elapsed >= 2*time.Second {
		t.Errorf("request took %v; the hook call must be cut at its 150ms timeout", elapsed)
	}
}

// A post-call hook that answers 200 with a body rewrites the response before
// it reaches the client.
func TestPostCallHookMutationReachesClient(t *testing.T) {
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := readAll(r)
		var payload struct {
			Stage string         `json:"stage"`
			Body  jsontext.Value `json:"body"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Errorf("hook payload is not parseable: %v", err)
		}
		mutated := strings.Replace(string(payload.Body), "upstream-ok", "post-hooked", 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(mutated))
	}))
	t.Cleanup(hook.Close)

	rec, _ := hookEnv(t, hookSettings("post_call", map[string]any{"url": hook.URL, "timeoutMs": 2000}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "post-hooked") {
		t.Errorf("client received %q, want the hook-mutated answer", rec.Body.String())
	}
}

// A failing post-call hook leaves the upstream's answer untouched.
func TestPostCallHookFailureFailsOpen(t *testing.T) {
	rec, _ := hookEnv(t, hookSettings("post_call", map[string]any{"url": "http://127.0.0.1:1", "timeoutMs": 500}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (fail-open); body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "upstream-ok") {
		t.Errorf("client received %q, want the upstream's own answer", rec.Body.String())
	}
}

// A blocking post-call hook that fails refuses the answer instead of serving
// one the hook never saw.
func TestPostCallHookBlockingFailureStopsResponse(t *testing.T) {
	rec, upstream := hookEnv(t, hookSettings("post_call", map[string]any{"url": "http://127.0.0.1:1", "timeoutMs": 500, "blocking": true}))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (blocking hook failure); body: %s", rec.Code, rec.Body.String())
	}
	if upstream.calls() != 1 {
		t.Errorf("upstream calls = %d, want 1 (the answer was produced, then withheld)", upstream.calls())
	}
	if strings.Contains(rec.Body.String(), "upstream-ok") {
		t.Errorf("client received %q; a blocking post-call failure must withhold the answer", rec.Body.String())
	}
}

// Hook payloads carry the correlation fields: stage, request id, api key id
// and the payload body itself.
func TestHookPayloadCarriesCorrelationIDs(t *testing.T) {
	hook := newHookEndpoint(http.StatusOK, "", 0)
	t.Cleanup(hook.Close)
	rec, _ := hookEnv(t, hookSettings("pre_call", map[string]any{"url": hook.URL, "timeoutMs": 2000}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(hook.lastPayload()), &payload); err != nil {
		t.Fatalf("hook payload is not parseable: %v\npayload: %s", err, hook.lastPayload())
	}
	if payload["stage"] != "pre_call" {
		t.Errorf("stage = %v, want pre_call", payload["stage"])
	}
	if id, _ := payload["request_id"].(string); id == "" {
		t.Errorf("request_id = %v, want the gateway's request id", payload["request_id"])
	}
	if _, ok := payload["api_key_id"]; !ok {
		t.Errorf("payload is missing api_key_id; hooks correlate by it")
	}
	body, ok := payload["body"].(map[string]any)
	if !ok {
		t.Fatalf("body = %T, want the request JSON object", payload["body"])
	}
	if body["model"] != "deepseek-chat" {
		t.Errorf("body.model = %v, want the resolved model this attempt dispatches", body["model"])
	}
}

// The stored hook configuration round-trips through the settings row, so what
// the dashboard saves is what the request path reads.
func TestHookSettingsRoundTrip(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	want := map[string]any{
		"preCallHooks":  []any{map[string]any{"url": "http://127.0.0.1:9001", "timeoutMs": 2500, "blocking": true}},
		"postCallHooks": []any{map[string]any{"url": "http://127.0.0.1:9002"}, map[string]any{"url": "http://127.0.0.1:9003", "timeoutMs": 800}},
	}
	if err := repo.UpdateSettingsRaw(want); err != nil {
		t.Fatalf("write hook settings: %v", err)
	}
	got, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if len(got.PreCallHooks) != 1 || got.PreCallHooks[0].URL != "http://127.0.0.1:9001" ||
		got.PreCallHooks[0].TimeoutMs != 2500 || !got.PreCallHooks[0].Blocking {
		t.Errorf("PreCallHooks = %+v, want one 2500ms blocking hook", got.PreCallHooks)
	}
	if len(got.PostCallHooks) != 2 || got.PostCallHooks[0].URL != "http://127.0.0.1:9002" ||
		got.PostCallHooks[1].TimeoutMs != 800 {
		t.Errorf("PostCallHooks = %+v, want two hooks with the stored fields", got.PostCallHooks)
	}
}

// The /v1/messages lane on a Claude upstream takes a different write path
// (handleClaudeUpstreamJSON → handleJSONResponse), so the post-call stage has
// to be pinned there too, not only on the executor lane.
func TestPostCallHookCoversMessagesLane(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id IN ('conn-1', 'conn-2')`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"upstream-ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)

	data, _ := json.Marshal(map[string]any{"apiKey": "sk-ant-test", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-claude', 'claude', 'apikey', 'Claude Hook', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(data)); err != nil {
		t.Fatalf("insert claude connection: %v", err)
	}

	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := readAll(r)
		var payload struct {
			Stage string         `json:"stage"`
			Body  jsontext.Value `json:"body"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Errorf("hook payload is not parseable: %v", err)
		}
		mutated := strings.Replace(string(payload.Body), "upstream-ok", "post-hooked", 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(mutated))
	}))
	t.Cleanup(hook.Close)

	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(hookSettings("post_call", map[string]any{"url": hook.URL, "timeoutMs": 2000})); err != nil {
		t.Fatalf("write hook settings: %v", err)
	}

	handler := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	wrapped := middleware.RequestID(http.HandlerFunc(handler.HandleMessages))
	wrapped.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/messages",
		strings.NewReader(`{"model":"claude/claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "post-hooked") {
		t.Errorf("client received %q, want the hook-mutated answer on the messages lane", rec.Body.String())
	}
}
