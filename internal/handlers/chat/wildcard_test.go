package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// seedWildcardRepo seeds a repo whose only connections are the given
// providers, each pinning its advertised ids in enabledModels — the same
// source /v1/models publishes first, so no live fetch or registry row can
// influence the advertisement check. The fixture's fallback connections
// (deepseek, groq) are removed: the bare-id provider fallback would resolve
// every id before the wildcard is ever consulted. comboMembers are the
// wildcard-carrying combo's member entries.
func seedWildcardRepo(t *testing.T, comboMembers []string, conns map[string][]string) (*sql.DB, *db.Repo) {
	t.Helper()
	sqlDB, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if _, err := sqlDB.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatal(err)
	}
	repo := db.NewRepo(sqlDB)
	for provider, advertised := range conns {
		quoted := make([]string, len(advertised))
		for i, id := range advertised {
			quoted[i] = `"` + id + `"`
		}
		data := `{"apiKey":"sk-wildcard","providerSpecificData":{"enabledModels":[` + strings.Join(quoted, ",") + `]}}`
		if err := repo.CreateProviderConnectionFull(context.Background(), "conn-"+provider, provider, "apikey", provider, nil, data); err != nil {
			t.Fatal(err)
		}
	}
	members := make([]string, len(comboMembers))
	for i, m := range comboMembers {
		members[i] = `"` + m + `"`
	}
	if err := repo.CreateCombo("wildcard-combo", "wildcard-combo", "chat", `[`+strings.Join(members, ",")+`]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	return sqlDB, repo
}

// TestWildcardMemberRoutesUnregisteredBareModel proves the #2722 contract: a
// combo member spelled "provider/*" catches a bare id no registered route
// resolves, and forwards the literal id to a connection that advertises it.
func TestWildcardMemberRoutesUnregisteredBareModel(t *testing.T) {
	_, repo := seedWildcardRepo(t, []string{"zai/*"}, map[string][]string{"zai": {"glm-9"}})
	h := NewChatHandler(repo)
	ctx := withRequestMemos(context.Background())

	info, err := h.resolveModelForRequest(ctx, providerPreferences{}, "glm-9")
	if err != nil || info == nil {
		t.Fatalf("wildcard member should catch the unregistered id: %v %v", info, err)
	}
	if info.Provider != "zai" || info.Model != "glm-9" {
		t.Fatalf("resolved %+v, want provider zai model glm-9", info)
	}
	if info.ConnectionID != "conn-zai" {
		t.Fatalf("wildcard resolution should pin the advertising connection, got %q", info.ConnectionID)
	}
}

// TestWildcardMemberRequiresAdvertisedModel pins the not-blind-pass-through
// half of the contract: an id the connection does not advertise keeps failing
// with the existing resolution error.
func TestWildcardMemberRequiresAdvertisedModel(t *testing.T) {
	_, repo := seedWildcardRepo(t, []string{"zai/*"}, map[string][]string{"zai": {"other-model"}})
	h := NewChatHandler(repo)
	ctx := withRequestMemos(context.Background())

	if _, err := h.resolveModelForRequest(ctx, providerPreferences{}, "glm-9"); err == nil {
		t.Fatalf("wildcard must not forward an id the connection does not advertise")
	}
}

// TestWildcardAnyMemberScansConnectedProviders proves the bare "*" member
// consults every provider that has an active connection.
func TestWildcardAnyMemberScansConnectedProviders(t *testing.T) {
	_, repo := seedWildcardRepo(t, []string{"*"}, map[string][]string{
		"zai":  {"glm-9"},
		"groq": {"llama-9"},
	})
	h := NewChatHandler(repo)
	ctx := withRequestMemos(context.Background())

	for model, wantProvider := range map[string]string{"glm-9": "zai", "llama-9": "groq"} {
		info, err := h.resolveModelForRequest(ctx, providerPreferences{}, model)
		if err != nil || info == nil || info.Provider != wantProvider || info.Model != model {
			t.Fatalf("bare * member: %q -> %+v %v, want provider %s", model, info, err, wantProvider)
		}
	}
}

// TestRegisteredMemberBeatsWildcardMember pins the precedence contract: a
// registered resolution (here a model alias) answers before the wildcard is
// consulted, exactly like LiteLLM's exact entry over "*".
func TestRegisteredMemberBeatsWildcardMember(t *testing.T) {
	sqlDB, repo := seedWildcardRepo(t, []string{"zai/*"}, map[string][]string{"zai": {"glm-9", "registered-model"}})
	if _, err := sqlDB.Exec(`INSERT INTO kv (scope, key, value) VALUES ('modelAliases', 'glm-9', '"zai/registered-model"')`); err != nil {
		t.Fatal(err)
	}
	h := NewChatHandler(repo)
	ctx := withRequestMemos(context.Background())

	info, err := h.resolveModelForRequest(ctx, providerPreferences{}, "glm-9")
	if err != nil || info == nil || info.Model != "registered-model" {
		t.Fatalf("registered alias must beat the wildcard: %+v %v", info, err)
	}
}

// TestProviderFallbackBeatsWildcardMember pins the same precedence for the
// generic bare-provider fallback: an id the fallback resolves never reaches
// the wildcard.
func TestProviderFallbackBeatsWildcardMember(t *testing.T) {
	_, repo := seedWildcardRepo(t, []string{"zai/*"}, map[string][]string{
		"zai":    {"glm-9"},
		"openai": {"gpt-known"},
	})
	h := NewChatHandler(repo)
	ctx := withRequestMemos(context.Background())

	info, err := h.resolveModelForRequest(ctx, providerPreferences{}, "gpt-unknown-to-zai")
	if err != nil || info == nil || info.Provider != "openai" {
		t.Fatalf("openai fallback must beat the wildcard: %+v %v", info, err)
	}
}

// TestWildcardResolvedIdFacesTheAllowlist proves the per-key allowlist gates
// the wildcard-resolved id exactly as it gates registered ids: the resolved
// provider/model spelling joins the access candidates, so "zai/*" admits the
// id and an unrelated allowlist denies it.
func TestWildcardResolvedIdFacesTheAllowlist(t *testing.T) {
	_, repo := seedWildcardRepo(t, []string{"zai/*"}, map[string][]string{"zai": {"glm-9"}})
	h := NewChatHandler(repo)
	ctx := withRequestMemos(context.Background())

	if cands := h.accessCandidatesCtx(ctx, "glm-9"); !slices.Contains(cands, "zai/glm-9") {
		t.Fatalf("wildcard-resolved spelling missing from access candidates: %v", cands)
	}
	key := &models.APIKey{ID: "1"}
	if err := h.Repo.SetAllowedModels(key.ID, []string{"zai/*"}); err != nil {
		t.Fatal(err)
	}
	if err := h.checkModelAccessCtx(ctx, key, "glm-9"); err != nil {
		t.Fatalf("allowlist zai/* should admit the wildcard-resolved id: %v", err)
	}
	// The allowlist memo is per request by design, so the tightened policy is
	// read on a fresh request context.
	if err := h.Repo.SetAllowedModels(key.ID, []string{SentinelDenyAll}); err != nil {
		t.Fatal(err)
	}
	if err := h.checkModelAccessCtx(withRequestMemos(context.Background()), key, "glm-9"); err == nil {
		t.Fatalf("SentinelDenyAll must still deny a wildcard-resolved id")
	}
}

// TestWildcardMemberDispatchesLiteralId drives the full chat lane: the
// wildcard-resolved request reaches the advertising connection's upstream with
// the literal id, not the wildcard spelling.
func TestWildcardMemberDispatchesLiteralId(t *testing.T) {
	var mu sync.Mutex
	var seenModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &parsed)
		mu.Lock()
		seenModel = parsed.Model
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"x","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	_, repo := seedWildcardRepo(t, []string{"zai/*"}, map[string][]string{"zai": {"glm-9"}})
	data := `{"apiKey":"sk-wildcard","baseUrl":"` + upstream.URL + `","providerSpecificData":{"enabledModels":["glm-9"]}}`
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-zai2", "zai", "apikey", "zai2", nil, data); err != nil {
		t.Fatal(err)
	}

	h := NewChatHandler(repo)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"glm-9","messages":[{"role":"user","content":"hello"}],"stream":false}`))
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("wildcard dispatch should answer 200, got %d body %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if seenModel != "glm-9" {
		t.Fatalf("upstream received model %q, want the literal id glm-9", seenModel)
	}
}
