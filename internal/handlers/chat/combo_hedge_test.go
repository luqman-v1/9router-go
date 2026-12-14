package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// hedgeCombo seeds a two-member combo over two fake upstreams and gives it a
// first-token budget, which is the only setting that arms the delayed hedge
// (Pro's useHedge: the hedge window must fit inside the member's budget).
func hedgeCombo(t *testing.T, combo, firstURL, secondURL string, firstTokenTimeoutMs int) *db.Repo {
	t.Helper()
	sqlDB, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	database := db.NewRepo(sqlDB)

	p1, p2 := 1, 2
	if err := database.CreateProviderConnectionFull(context.Background(), "c1", "provider1", "apikey", "c1", &p1,
		`{"apiKey":"***","baseUrl":"`+firstURL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateProviderConnectionFull(context.Background(), "c2", "provider2", "apikey", "c2", &p2,
		`{"apiKey":"***","baseUrl":"`+secondURL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo(combo, combo, "chat", `["provider1/m1", "provider2/m2"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.SetComboStrategy(combo, db.ComboStrategy{
		Strategy:            "fallback",
		FirstTokenTimeoutMs: firstTokenTimeoutMs,
	}); err != nil {
		t.Fatal(err)
	}
	return database
}

func hedgeStreamRequest(t *testing.T, combo string, stream bool) *http.Request {
	t.Helper()
	body := `{"model":"` + combo + `","messages":[{"role":"user","content":"hi"}],"stream":false}`
	if stream {
		body = `{"model":"` + combo + `","messages":[{"role":"user","content":"hi"}],"stream":true}`
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func setHedgeDelay(t *testing.T, d time.Duration) {
	t.Helper()
	prev := comboHedgeDelay
	comboHedgeDelay = d
	t.Cleanup(func() { comboHedgeDelay = prev })
}

// TestComboChat_HedgeWinsAfterDelayAndLoserCancelled proves the gap and the
// fix: the first member stalls, the hedged member answers inside the first
// member's own budget, and the stalled member's upstream request is cancelled
// so its connection is closed and nothing is left holding it.
func TestComboChat_HedgeWinsAfterDelayAndLoserCancelled(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	var mu sync.Mutex
	stallHits := 0
	stallCancelled := make(chan struct{})
	var stallOnce sync.Once
	stallServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stallHits++
		first := stallHits == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if !first {
			// Later turns answer at once, which is what proves the loser was
			// not benched or locked by its own cancellation.
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"second turn from member 1\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		select {
		case <-r.Context().Done():
			stallOnce.Do(func() { close(stallCancelled) })
		case <-time.After(10 * time.Second):
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"slow answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer stallServer.Close()

	hedgeHits := make(chan struct{}, 4)
	hedgeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hedgeHits <- struct{}{}:
		default:
		}
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"fast answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer hedgeServer.Close()

	repo := hedgeCombo(t, "hedge-combo", stallServer.URL, hedgeServer.URL, 400)
	handler := NewChatHandler(repo)

	rec := httptest.NewRecorder()
	start := time.Now()
	handler.HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-combo", true))
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if !strings.Contains(out, "fast answer") {
		t.Fatalf("expected the hedged member to answer, got:\n%s", out)
	}
	if strings.Contains(out, "slow answer") {
		t.Fatalf("the stalled member's bytes reached the client:\n%s", out)
	}
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("the answer waited out the first member's budget (elapsed %v): no hedge ran", elapsed)
	}
	select {
	case <-stallCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the stalled member's upstream request was never cancelled: its connection is still open")
	}
	select {
	case <-hedgeHits:
	default:
		t.Fatal("the hedged member never received a request")
	}

	// The loser never served a byte, so its account must still be selectable:
	// a benched or locked member would be skipped on the next turn.
	rec2 := httptest.NewRecorder()
	handler.HandleChatCompletions(rec2, hedgeStreamRequest(t, "hedge-combo", true))
	if !strings.Contains(rec2.Body.String(), "second turn from member 1") {
		t.Fatalf("the cancelled member was cooled by its own loss; second turn got:\n%s", rec2.Body.String())
	}
}

// TestComboChat_FirstMemberStreamsImmediatelyNoHedge is the common case: the
// first member answers inside the delay, so no second request is ever sent.
func TestComboChat_FirstMemberStreamsImmediatelyNoHedge(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	firstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"immediate answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer firstServer.Close()

	secondHits := make(chan struct{}, 4)
	secondServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case secondHits <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"second answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer secondServer.Close()

	handler := NewChatHandler(hedgeCombo(t, "hedge-no-race", firstServer.URL, secondServer.URL, 400))

	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-no-race", true))

	if !strings.Contains(rec.Body.String(), "immediate answer") {
		t.Fatalf("expected the first member's stream, got:\n%s", rec.Body.String())
	}
	select {
	case <-secondHits:
		t.Fatal("a member that answered inside the delay still started a hedge")
	case <-time.After(100 * time.Millisecond):
	}
}

// TestComboChat_NonStreamingComboDoesNotHedge: a non-streaming generation has
// no first byte to race on, so it stays sequential.
func TestComboChat_NonStreamingComboDoesNotHedge(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	firstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"nonstream answer"}}]}`))
	}))
	defer firstServer.Close()

	secondHits := make(chan struct{}, 4)
	secondServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case secondHits <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"second answer"}}]}`))
	}))
	defer secondServer.Close()

	handler := NewChatHandler(hedgeCombo(t, "hedge-nonstream", firstServer.URL, secondServer.URL, 400))

	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-nonstream", false))

	if !strings.Contains(rec.Body.String(), "nonstream answer") {
		t.Fatalf("expected the sequential answer, got:\n%s", rec.Body.String())
	}
	select {
	case <-secondHits:
		t.Fatal("a non-streaming combo started a hedge")
	case <-time.After(100 * time.Millisecond):
	}
}

// TestComboChat_SingleMemberComboDoesNotHedge: with no next member there is
// nothing to race, and the member runs under the global deadline.
func TestComboChat_SingleMemberComboDoesNotHedge(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"solo answer\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()

	sqlDB, cleanup := setupChatTestDB(t)
	defer cleanup()
	database := db.NewRepo(sqlDB)
	p1 := 1
	if err := database.CreateProviderConnectionFull(context.Background(), "c1", "provider1", "apikey", "c1", &p1,
		`{"apiKey":"***","baseUrl":"`+server.URL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateCombo("hedge-solo", "hedge-solo", "chat", `["provider1/m1"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.SetComboStrategy("hedge-solo", db.ComboStrategy{Strategy: "fallback", FirstTokenTimeoutMs: 400}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	NewChatHandler(database).HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-solo", true))

	if hits != 1 {
		t.Fatalf("expected exactly one upstream request, got %d", hits)
	}
	if !strings.Contains(rec.Body.String(), "solo answer") {
		t.Fatalf("expected the solo member's stream, got:\n%s", rec.Body.String())
	}
}

// TestComboChat_AllMembersStallHedgeBoundedError: when every member stalls the
// race still ends inside a bounded budget with a 504, instead of hanging until
// the client gives up.
func TestComboChat_AllMembersStallHedgeBoundedError(t *testing.T) {
	setHedgeDelay(t, 20*time.Millisecond)

	stallServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer stallServer.Close()

	handler := NewChatHandler(hedgeCombo(t, "hedge-all-stall", stallServer.URL, stallServer.URL, 300))

	rec := httptest.NewRecorder()
	start := time.Now()
	handler.HandleChatCompletions(rec, hedgeStreamRequest(t, "hedge-all-stall", true))
	elapsed := time.Since(start)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected a bounded 504, got %d: %s", rec.Code, rec.Body.String())
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("the all-stall turn ran for %v: the hedge was not budget-capped", elapsed)
	}
}

// TestComboHedgeRace_FirstWriteWinsLoserCancelled pins the gate itself: the
// first bytes through either face win, the other member's context is
// cancelled, and its later bytes are dropped rather than relayed.
func TestComboHedgeRace_FirstWriteWinsLoserCancelled(t *testing.T) {
	setHedgeDelay(t, 5*time.Millisecond)

	rec := httptest.NewRecorder()
	race := newComboHedgeRace(rec, nil)
	loserStarted := make(chan struct{})
	loserDone := make(chan struct{})
	race.arm(context.Background(), time.Second, func(hedgeCtx context.Context) {
		close(loserStarted)
		defer close(loserDone)
		// The loser is mid-request when the primary answers first.
		<-hedgeCtx.Done()
		// A loser that ignores its cancellation still cannot reach the client.
		n, err := race.hedgeWriter().Write([]byte("loser bytes"))
		if n != len("loser bytes") || err != nil {
			t.Errorf("the loser's write reported (%d, %v), want (%d, nil)", n, err, len("loser bytes"))
		}
	})

	select {
	case <-loserStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("the hedge never started")
	}
	race.primaryWriter().Write([]byte("winner bytes"))

	select {
	case <-loserDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the loser's context was never cancelled: its upstream request is still open")
	}
	if got := rec.Body.String(); got != "winner bytes" {
		t.Fatalf("the gate relayed %q, want %q", got, "winner bytes")
	}
}

// TestComboHedgeRace_UnstartedHedgeIsNotSpent: a member that fails before the
// delay elapsed leaves the hedge unstarted, so the next member must still be
// tried rather than skipped as already spent.
func TestComboHedgeRace_UnstartedHedgeIsNotSpent(t *testing.T) {
	setHedgeDelay(t, 10*time.Second)

	race := newComboHedgeRace(httptest.NewRecorder(), nil)
	ran := make(chan struct{})
	race.arm(context.Background(), time.Second, func(context.Context) {
		close(ran)
	})

	if race.settle() {
		t.Fatal("settle reported the hedge as spent when it never sent a request")
	}
	if race.wonByHedge() {
		t.Fatal("an unstarted hedge was reported as the winner")
	}
	select {
	case <-ran:
		t.Fatal("the hedge ran after settle cancelled it")
	case <-time.After(100 * time.Millisecond):
	}
}

// TestComboHedgeGate_RelaysWhenNoRaceIsArmed keeps the gate transparent for a
// candidate that never races: single-member combos and non-streaming turns
// must be byte-for-byte what they were.
func TestComboHedgeGate_RelaysWhenNoRaceIsArmed(t *testing.T) {
	rec := httptest.NewRecorder()
	race := newComboHedgeRace(rec, nil)
	w := race.primaryWriter()

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("plain bytes")); err != nil {
		t.Fatalf("an unarmed gate rejected a write: %v", err)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	if rec.Code != http.StatusOK || rec.Body.String() != "plain bytes" {
		t.Fatalf("unarmed gate changed the response: code %d body %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("unarmed gate dropped the header: %q", ct)
	}
}

// TestComboHedgeArms_Conditions pins the arming rule, so a budget that cannot
// host the hedge window disables it instead of spending twice.
func TestComboHedgeArms_Conditions(t *testing.T) {
	cases := []struct {
		name   string
		stream bool
		i, n   int
		budget time.Duration
		delay  time.Duration
		want   bool
	}{
		{name: "streaming with a next member inside the budget", stream: true, i: 0, n: 2, budget: time.Second, delay: 100 * time.Millisecond, want: true},
		{name: "non-streaming", i: 0, n: 2, budget: time.Second, delay: 100 * time.Millisecond},
		{name: "last member", stream: true, i: 1, n: 2, budget: time.Second, delay: 100 * time.Millisecond},
		{name: "single member", stream: true, i: 0, n: 1, budget: time.Second, delay: 100 * time.Millisecond},
		{name: "no budget", stream: true, i: 0, n: 2},
		{name: "delay outside the budget", stream: true, i: 0, n: 2, budget: 50 * time.Millisecond, delay: 100 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comboHedgeDelay = tc.delay
			if got := comboHedgeArms(tc.stream, tc.i, tc.n, tc.budget); got != tc.want {
				t.Fatalf("comboHedgeArms(%v, %d, %d, %v) = %v, want %v", tc.stream, tc.i, tc.n, tc.budget, got, tc.want)
			}
		})
	}
}
