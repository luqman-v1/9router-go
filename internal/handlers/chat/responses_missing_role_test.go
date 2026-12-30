package chat

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
)

// rolelessUpstream is a fake provider that counts its hits, so a test can prove
// the gateway refused a malformed request before any provider contact.
type rolelessUpstream struct {
	mu   sync.Mutex
	hits int
	body string
	url  string
}

func newRolelessUpstream(t *testing.T, contentType, payload string) *rolelessUpstream {
	t.Helper()
	capture := &rolelessUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capture.mu.Lock()
		capture.hits++
		capture.body = string(raw)
		capture.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(payload))
	}))
	capture.url = srv.URL
	t.Cleanup(srv.Close)
	return capture
}

func (u *rolelessUpstream) stats() (int, string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits, u.body
}

// TestHandleResponses_RolelessMessageIsRejectedLocally is the bridged-lane
// contract: a message item with no role is malformed for every upstream, so the
// gateway answers 400 itself and never spends a provider call on it.
func TestHandleResponses_RolelessMessageIsRejectedLocally(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantPara string
	}{
		{
			name:     "typed message with no role",
			input:    `[{"type":"message","content":[{"type":"input_text","text":"hi"}]}]`,
			wantPara: "input[0].role",
		},
		{
			name:     "typed message with null role",
			input:    `[{"type":"message","role":null,"content":"hi"}]`,
			wantPara: "input[0].role",
		},
		{
			name:     "typed message with empty role",
			input:    `[{"type":"message","role":"","content":"hi"}]`,
			wantPara: "input[0].role",
		},
		{
			name:     "typeless item with content and no role",
			input:    `[{"content":"hi"}]`,
			wantPara: "input[0].role",
		},
		{
			name:     "roleless item at a later index",
			input:    `[{"type":"message","role":"user","content":"ok"},{"content":"hi"}]`,
			wantPara: "input[1].role",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := newRolelessUpstream(t, "text/event-stream", "data: [DONE]\n\n")

			database, cleanup := setupChatTestDB(t)
			t.Cleanup(cleanup)
			seedConnDB(t, database, "bn", "conn-responses-roleless", "sk-roleless", upstream.url)
			handler := NewChatHandler(db.NewRepo(database))

			body := fmt.Sprintf(`{"model":"bn/claude-sonnet-4.5","input":%s,"stream":true}`, tt.input)
			req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(body)))
			rec := httptest.NewRecorder()
			handler.HandleResponses(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected HTTP 400, got %d: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "Missing required parameter: '"+tt.wantPara+"'") {
				t.Errorf("error body should name %s: %s", tt.wantPara, rec.Body.String())
			}
			if hits, _ := upstream.stats(); hits != 0 {
				t.Errorf("upstream was called %d times despite the local refusal", hits)
			}
		})
	}
}

// TestHandleResponses_ValidRolesStillBridge is the control for the refusal
// above: the same endpoint still bridges a well-formed input to the chat lane,
// so the gate rejects malformed items only.
func TestHandleResponses_ValidRolesStillBridge(t *testing.T) {
	upstream := newRolelessUpstream(t, "text/event-stream", "data: [DONE]\n\n")

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	seedConnDB(t, database, "bn", "conn-responses-roleless-ok", "sk-roleless", upstream.url)
	handler := NewChatHandler(db.NewRepo(database))

	tests := []struct {
		name  string
		input string
	}{
		{name: "typed message", input: `[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]`},
		{name: "droid typeless item with role", input: `[{"role":"user","content":"hi"}]`},
		{name: "tool call and result", input: `[{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"x"}]`},
		{name: "bare string", input: `"hi"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":"bn/claude-sonnet-4.5","input":%s,"stream":true}`, tt.input)
			req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(body)))
			rec := httptest.NewRecorder()
			handler.HandleResponses(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if hits, sent := upstream.stats(); hits == 0 {
				t.Error("upstream was never contacted: the request was refused locally")
			} else if !strings.Contains(sent, `"messages"`) {
				t.Errorf("request reached the chat upstream unbridged: %s", sent)
			}
		})
	}
}

// TestHandleResponses_RolelessInputReachesNativeUpstream is the passthrough
// guard on the other side: a Responses-native upstream keeps the input the
// client sent, so a roleless item is the provider's business, not the
// gateway's — the local refusal applies to the bridged lane only.
func TestHandleResponses_RolelessInputReachesNativeUpstream(t *testing.T) {
	upstream := newRolelessUpstream(t, "text/event-stream",
		"event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n")

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	seedConnDB(t, database, "codex", "conn-responses-roleless-native", "sk-codex", upstream.url+"/responses")
	handler := NewChatHandler(db.NewRepo(database))

	body := `{"model":"codex/gpt-5.1","input":[{"type":"message","content":"hi"}],"stream":true}`
	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()
	handler.HandleResponses(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if hits, sent := upstream.stats(); hits != 1 {
		t.Errorf("upstream was called %d times, want exactly 1", hits)
	} else if !strings.Contains(sent, `"input"`) || strings.Contains(sent, `"messages"`) {
		t.Errorf("native upstream did not receive the request unconverted: %s", sent)
	}
}
