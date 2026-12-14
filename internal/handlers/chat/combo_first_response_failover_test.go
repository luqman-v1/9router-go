package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// shrinkComboFirstResponseWindow shrinks the default first-response window
// for one test, restoring it afterwards (the antigravityProbeDelay pattern).
func shrinkComboFirstResponseWindow(t *testing.T, d time.Duration) {
	t.Helper()
	old := comboFirstResponseWindow
	comboFirstResponseWindow = d
	t.Cleanup(func() { comboFirstResponseWindow = old })
}

// comboFirstResponseCombo wires a two-member streaming combo over two fake
// upstreams and leaves the per-combo firstTokenTimeoutMs unset, so the
// request runs on the default first-response window.
func comboFirstResponseCombo(t *testing.T, h1, h2 http.HandlerFunc) *db.Repo {
	t.Helper()
	sqlDB, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	database := db.NewRepo(sqlDB)

	srv1 := httptest.NewServer(h1)
	t.Cleanup(srv1.Close)
	srv2 := httptest.NewServer(h2)
	t.Cleanup(srv2.Close)

	p1 := 1
	p2 := 2
	if err := database.CreateProviderConnectionFull(context.Background(), "c1", "provider1", "apikey", "c1", &p1, `{"apiKey":"sk-p1","baseUrl":"`+srv1.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateProviderConnectionFull(context.Background(), "c2", "provider2", "apikey", "c2", &p2, `{"apiKey":"sk-p2","baseUrl":"`+srv2.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo("test-first-response-combo", "test-first-response-combo", "chat", `["provider1/m1","provider2/m2"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	return database
}

func runComboFirstResponseRequest(t *testing.T, database *db.Repo, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := NewChatHandler(database)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)
	return rec
}

// A member that passes the first-response check — headers and the first
// frame arrive inside the window — is never abandoned, even when its stream
// runs long afterwards. Fail-open on a healthy stream.
func TestComboChat_FirstResponseWindowHeaderFirstPassCompletes(t *testing.T) {
	shrinkComboFirstResponseWindow(t, 100*time.Millisecond)
	database := comboFirstResponseCombo(t,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"start\"}}]}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(300 * time.Millisecond)
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"finish\"}}]}\n\ndata: [DONE]\n\n"))
		}),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Error("member 2 must not be tried after member 1 passed the window")
			w.WriteHeader(http.StatusOK)
		}),
	)

	rec := runComboFirstResponseRequest(t, database, `{"model":"test-first-response-combo","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	for _, want := range []string{"start", "finish", "[DONE]"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in the completed stream, got: %s", want, out)
		}
	}
}

// A member that sends no response within the window is abandoned for the
// next member: its late answer never reaches the client (nothing was
// committed, so the turn is not double-billed) and the pass moves on.
func TestComboChat_FirstResponseWindowStallSwitchesToNextMember(t *testing.T) {
	shrinkComboFirstResponseWindow(t, 100*time.Millisecond)
	database := comboFirstResponseCombo(t,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(400 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"slow answer\"}}]}\n\ndata: [DONE]\n\n"))
		}),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"fast answer\"}}]}\n\ndata: [DONE]\n\n"))
		}),
	)

	rec := runComboFirstResponseRequest(t, database, `{"model":"test-first-response-combo","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if !strings.Contains(out, "fast answer") {
		t.Errorf("expected the next member to answer, got: %s", out)
	}
	if strings.Contains(out, "slow answer") {
		t.Errorf("expected the abandoned member's late answer to be discarded, got: %s", out)
	}
}

// When every member stalls, the pass still advances: the stalled member is
// abandoned inside the window and the last one — which keeps the global
// deadline — answers instead of the turn deadlocking on the first silent
// candidate.
func TestComboChat_FirstResponseWindowAllMembersStalledNoDeadlock(t *testing.T) {
	shrinkComboFirstResponseWindow(t, 100*time.Millisecond)
	database := comboFirstResponseCombo(t,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(400 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"stalled answer\"}}]}\n\ndata: [DONE]\n\n"))
		}),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"last member answer\"}}]}\n\ndata: [DONE]\n\n"))
		}),
	)

	rec := runComboFirstResponseRequest(t, database, `{"model":"test-first-response-combo","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	out := rec.Body.String()
	if !strings.Contains(out, "last member answer") {
		t.Errorf("expected the last member to answer after the stall was abandoned, got: %s", out)
	}
	if strings.Contains(out, "stalled answer") {
		t.Errorf("expected the abandoned member's late answer to be discarded, got: %s", out)
	}
}

// A single-member combo keeps the global deadline: its only member is the
// last sendable one, so the default window never abandons it.
func TestComboChat_FirstResponseWindowLastMemberNotAbandoned(t *testing.T) {
	shrinkComboFirstResponseWindow(t, 100*time.Millisecond)
	sqlDB, cleanup := setupChatTestDB(t)
	defer cleanup()
	database := db.NewRepo(sqlDB)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"single member answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	p1 := 1
	if err := database.CreateProviderConnectionFull(context.Background(), "c1", "provider1", "apikey", "c1", &p1, `{"apiKey":"sk-p1","baseUrl":"`+srv.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo("test-single-response-combo", "test-single-response-combo", "chat", `["provider1/m1"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}

	rec := runComboFirstResponseRequest(t, database, `{"model":"test-single-response-combo","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if out := rec.Body.String(); !strings.Contains(out, "single member answer") {
		t.Errorf("expected the only member's answer, got: %s", out)
	}
}

// A non-streaming request is unchanged by the default window: its headers
// and body arrive together, so the member keeps the unbounded path.
func TestComboChat_FirstResponseWindowNonStreamUnchanged(t *testing.T) {
	shrinkComboFirstResponseWindow(t, 100*time.Millisecond)
	database := comboFirstResponseCombo(t,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"nonstream answer"}}]}`))
		}),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Error("member 2 must not be tried for a non-streaming request inside the window")
			w.WriteHeader(http.StatusOK)
		}),
	)

	rec := runComboFirstResponseRequest(t, database, `{"model":"test-first-response-combo","messages":[{"role":"user","content":"hi"}]}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if out := rec.Body.String(); !strings.Contains(out, "nonstream answer") {
		t.Errorf("expected the member's answer, got: %s", out)
	}
}
