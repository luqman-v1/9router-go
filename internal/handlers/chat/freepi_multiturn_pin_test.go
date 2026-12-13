package chat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// freePiOwnerUpstream fakes free-pi's account binding: the account that opens
// a conversation owns it, and every other account is refused — as a streamed
// SSE notice with zero usage (the exact shape Kilo surfaced), and again after
// the executor's fresh-session replay, because the ACCOUNT is what differs.
type freePiOwnerUpstream struct {
	mu        sync.Mutex
	owner     string
	servedBy  map[string]int
	hitsBy    map[string]int
	resetHits int
}

func (u *freePiOwnerUpstream) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/session/reset") {
			u.mu.Lock()
			u.resetHits++
			u.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"released":true}`)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		u.mu.Lock()
		if u.hitsBy == nil {
			u.hitsBy = map[string]int{}
		}
		u.hitsBy[token]++
		if u.owner == "" {
			u.owner = token
		}
		owned := token == u.owner
		if owned {
			if u.servedBy == nil {
				u.servedBy = map[string]int{}
			}
			u.servedBy[token]++
		}
		u.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if !owned {
			_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-freepi-stream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"This conversation belongs to another Freepi account. Sharing or rotating accounts isn't allowed; use one account per person.\"},\"finish_reason\":null}]}\n\n"+
				"data: {\"id\":\"chatcmpl-freepi-stream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0,\"total_tokens\":0}}\n\n"+
				"data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"comparison done\"},\"finish_reason\":null}]}\n\n"+
			"data: {\"id\":\"chatcmpl-ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n"+
			"data: [DONE]\n\n")
	})
}

func (u *freePiOwnerUpstream) served(token string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.servedBy[token]
}

// hits reports every chat call an account received, refused ones included.
func (u *freePiOwnerUpstream) hits(token string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hitsBy[token]
}

// freePiParkOnceUpstream serves turn 1 on the owner account, parks it once
// with an hourly-ceiling 429 (the mid-run failure of a long deep-research
// session), then serves again. Any other account refuses the conversation.
type freePiParkOnceUpstream struct {
	mu        sync.Mutex
	owner     string
	parkArmed bool
	hitsBy    map[string]int
	servedBy  map[string]int
}

func (u *freePiParkOnceUpstream) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/session/reset") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"released":true}`)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		u.mu.Lock()
		if u.hitsBy == nil {
			u.hitsBy = map[string]int{}
		}
		u.hitsBy[token]++
		if u.owner == "" {
			u.owner = token
			u.parkArmed = true
		}
		owned := token == u.owner
		parkNow := owned && u.parkArmed && u.hitsBy[token] == 2
		if owned && !parkNow {
			if u.servedBy == nil {
				u.servedBy = map[string]int{}
			}
			u.servedBy[token]++
		}
		u.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case parkNow:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"code":"hourly_ceiling","message":"Our spare capacity is busy right now."}`)
		case !owned:
			_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-freepi-stream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"This conversation belongs to another Freepi account. Sharing or rotating accounts isn't allowed; use one account per person.\"},\"finish_reason\":null}]}\n\n"+
				"data: {\"id\":\"chatcmpl-freepi-stream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0,\"total_tokens\":0}}\n\n"+
				"data: [DONE]\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"comparison done\"},\"finish_reason\":null}]}\n\n"+
				"data: {\"id\":\"chatcmpl-ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n"+
				"data: [DONE]\n\n")
		}
	})
}

// TestFreePiLongConversationSurvivesOwnerPark is the late-run failure: a
// long conversation's opening account is parked mid-run (hourly ceiling).
// The park used to erase the conversation's affinity binding
// (EvictConnection), so the next turn after the park landed on another
// account and upstream refused it as an ownership 403 — the run died hours
// in, never on turn 2. The pinned ownership fact must survive the park:
// after it, the conversation goes straight back to its opener and the
// other account is not dialled again.
func TestFreePiLongConversationSurvivesOwnerPark(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}

	up := &freePiParkOnceUpstream{}
	srv := httptest.NewServer(up.handler())
	defer srv.Close()

	seedConnDB(t, database, "free-pi", "fp-a", "jwt-a", srv.URL)
	seedConnDB(t, database, "free-pi", "fp-b", "jwt-b", srv.URL)
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 0 WHERE id = 'fp-a'`); err != nil {
		t.Fatalf("set fp-a priority: %v", err)
	}
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 1 WHERE id = 'fp-b'`); err != nil {
		t.Fatalf("set fp-b priority: %v", err)
	}

	repo := db.NewRepo(database)
	if err := repo.SetProviderStrategy("free-pi", db.ProviderStrategy{
		RotateStrategy: "round-robin",
	}); err != nil {
		t.Fatalf("SetProviderStrategy: %v", err)
	}
	h := NewChatHandler(repo)

	doTurn := func(turn string) *httptest.ResponseRecorder {
		body := `{"model":"fp/deepseek/deepseek-v4-flash","stream":true,"max_tokens":100,` +
			`"messages":[{"role":"user","content":[{"type":"text","text":"compare postgres vs mysql"` + turn + `}]}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.HandleMessages(rec, req)
		return rec
	}

	// Turn 1 opens the conversation on the first account.
	if rec := doTurn(""); rec.Code != http.StatusOK {
		t.Fatalf("turn 1: status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	up.mu.Lock()
	owner := up.owner
	up.mu.Unlock()
	other := "jwt-a"
	if owner == "jwt-a" {
		other = "jwt-b"
	}

	// Turn 2 hits the owner's one-shot park. The turn itself may fail
	// (the owner is legitimately busy and no other account may serve this
	// conversation) — what must not happen is losing the ownership fact.
	_ = doTurn(`},{"type":"tool_result","tool_use_id":"t1","content":"r1"`)

	probeBody := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"compare postgres vs mysql"}]}]}`)
	if bound, ok := h.getSessionAffinity().Get("free-pi", "deepseek/deepseek-v4-flash", conversationFingerprint(probeBody)); !ok || bound != "fp-a" {
		t.Fatalf("after park: affinity = %q, %v; want fp-a, true — the park erased the pin", bound, ok)
	}

	// Turn 3 (owner serving again) must go straight back to the opener
	// without dialling the other account. If the park erased the binding,
	// rotation hands this turn to the other account and it is refused.
	// The park the gateway wrote for the ceiling is seconds-scale; wait it
	// out so the owner is eligible again — the assertion is about which
	// account the turn chooses, not about the park's duration.
	time.Sleep(3 * time.Second)
	hitsBefore := up.hitsBy[other]
	rec := doTurn(`},{"type":"tool_result","tool_use_id":"t2","content":"r2"`)
	if rec.Code != http.StatusOK {
		t.Fatalf("turn 3: status = %d, want 200 back on the opener (body: %s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "belongs to another") {
		t.Fatalf("turn 3: ownership refusal reached the client:\n%s", rec.Body.String())
	}
	up.mu.Lock()
	hitsAfter := up.hitsBy[other]
	up.mu.Unlock()
	if hitsAfter != hitsBefore {
		t.Errorf("other account dialled %d extra time(s) on turn 3, want 0: the park erased the conversation pin", hitsAfter-hitsBefore)
	}
}

// TestFreePiConversationStaysOnOpeningAccountNoSession is the Kilo report:
// a /v1/messages client that sends no session header and no metadata.user_id.
// Without a session identity the picker rotates accounts between turns, and
// upstream refuses every later turn on the wrong account with the SSE
// ownership notice — the executor's fresh-session replay cannot repair an
// account binding. Both lanes must keep the conversation on its opener.
func TestFreePiConversationStaysOnOpeningAccountNoSession(t *testing.T) {
	tests := []struct {
		name         string
		path         string
		turn1, turn2 string
	}{
		{
			name: "claude messages lane",
			path: "/v1/messages",
			turn1: `{"model":"fp/deepseek/deepseek-v4-flash","stream":true,"max_tokens":100,` +
				`"messages":[{"role":"user","content":[{"type":"text","text":"compare postgres vs mysql"}]}]}`,
			turn2: `{"model":"fp/deepseek/deepseek-v4-flash","stream":true,"max_tokens":100,` +
				`"messages":[{"role":"user","content":[{"type":"text","text":"compare postgres vs mysql"},{"type":"tool_result","tool_use_id":"t1","content":"fresh tool output"}]}]}`,
		},
		{
			name: "openai chat lane",
			path: "/v1/chat/completions",
			turn1: `{"model":"fp/deepseek/deepseek-v4-flash","stream":true,` +
				`"messages":[{"role":"user","content":"compare postgres vs mysql"}]}`,
			turn2: `{"model":"fp/deepseek/deepseek-v4-flash","stream":true,` +
				`"messages":[{"role":"user","content":"compare postgres vs mysql"},` +
				`{"role":"assistant","content":"tool time"},` +
				`{"role":"tool","tool_call_id":"t1","content":"fresh tool output"}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
				t.Fatalf("clear seeded connections: %v", err)
			}

			up := &freePiOwnerUpstream{}
			srv := httptest.NewServer(up.handler())
			defer srv.Close()

			seedConnDB(t, database, "free-pi", "fp-a", "jwt-a", srv.URL)
			seedConnDB(t, database, "free-pi", "fp-b", "jwt-b", srv.URL)
			if _, err := database.Exec(`UPDATE providerConnections SET priority = 0 WHERE id = 'fp-a'`); err != nil {
				t.Fatalf("set fp-a priority: %v", err)
			}
			if _, err := database.Exec(`UPDATE providerConnections SET priority = 1 WHERE id = 'fp-b'`); err != nil {
				t.Fatalf("set fp-b priority: %v", err)
			}

			repo := db.NewRepo(database)
			if err := repo.SetProviderStrategy("free-pi", db.ProviderStrategy{
				RotateStrategy: "round-robin",
			}); err != nil {
				t.Fatalf("SetProviderStrategy: %v", err)
			}
			h := NewChatHandler(repo)

			for i, turn := range []string{tt.turn1, tt.turn2} {
				req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(turn))
				rec := httptest.NewRecorder()
				if tt.path == "/v1/messages" {
					h.HandleMessages(rec, req)
				} else {
					h.HandleChatCompletions(rec, req)
				}
				if rec.Code != http.StatusOK {
					t.Fatalf("turn %d: status = %d, want 200 (body: %s)", i+1, rec.Code, rec.Body.String())
				}
				if strings.Contains(rec.Body.String(), "belongs to another") {
					t.Fatalf("turn %d: ownership refusal reached the client:\n%s", i+1, rec.Body.String())
				}
			}

			up.mu.Lock()
			owner := up.owner
			up.mu.Unlock()
			if owner != "jwt-a" && owner != "jwt-b" {
				t.Fatalf("conversation owner = %q, want one of the two accounts", owner)
			}
			other := "jwt-a"
			if owner == "jwt-a" {
				other = "jwt-b"
			}
			if got := up.served(owner); got != 2 {
				t.Errorf("opening account served %d turns, want 2", got)
			}
			if got := up.served(other); got != 0 {
				t.Errorf("second account served %d turns, want 0: the conversation moved accounts", got)
			}
			// The pin must engage on turn 1's own evidence: the other account
			// must not be dialled at all. Falling back to it costs a refusal, a
			// session reset and a replay — and when no later candidate owns
			// the conversation either, that is the terminal SSE 403 the
			// client surfaces.
			if got := up.hits(other); got != 0 {
				t.Errorf("second account was dialled %d times, want 0: turn 2 must go straight back to the opener", got)
			}
		})
	}
}
