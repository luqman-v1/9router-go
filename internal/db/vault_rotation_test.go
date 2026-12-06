package db

import (
	"context"
	json "encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/vault"
)

func TestVaultNestedSecretRotationKeepsNewValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, cleanup := setupTestDBAt(t, path)
	defer cleanup()

	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(database)
	repo.SetVault(v)
	ctx := context.Background()

	// 1. Nested-only connection rotating deepSeekCookie via UpdateConnectionData.
	const connID = "conn-nested-rotate"
	initial := `{"baseUrl":"https://example.invalid","providerSpecificData":{"deepSeekCookie":"cookie-v1","otherConfig":"keep"}}`
	if err := repo.CreateProviderConnectionFull(ctx, connID, "deepseek", "apikey", "DS", nil, initial); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	rotated := `{"baseUrl":"https://example.invalid","providerSpecificData":{"deepSeekCookie":"cookie-v2","otherConfig":"keep"}}`
	if err := repo.UpdateConnectionData(ctx, connID, rotated); err != nil {
		t.Fatalf("update connection: %v", err)
	}

	raw := rawConnectionData(t, repo, connID)
	if strings.Contains(raw, "cookie-v1") || strings.Contains(raw, "cookie-v2") {
		t.Fatalf("raw data at rest leaked nested cookie (len=%d)", len(raw))
	}
	if !strings.Contains(raw, "keep") {
		t.Fatalf("raw data at rest lost non-secret config (len=%d)", len(raw))
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	var parsed struct {
		PSD map[string]any `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(got.Data), &parsed); err != nil {
		t.Fatalf("unmarshal hydrated data: %v", err)
	}
	if cookie, _ := parsed.PSD["deepSeekCookie"].(string); cookie != "cookie-v2" {
		t.Fatalf("hydrated deepSeekCookie != new rotated value (matched_v1=%v, len=%d)", cookie == "cookie-v1", len(cookie))
	}

	// 2. Connection with both top-level apiKey and nested usageCookie:
	// rotating usageCookie alone must keep apiKey AND update usageCookie.
	const mixedID = "conn-mixed-rotate"
	mixedInit := `{"apiKey":"sk-top-keep","providerSpecificData":{"usageCookie":"usage-v1","other":"stay"}}`
	if err := repo.CreateProviderConnectionFull(ctx, mixedID, "qwen", "cookie", "Mixed", nil, mixedInit); err != nil {
		t.Fatalf("create mixed connection: %v", err)
	}
	mixedUpdate := `{"providerSpecificData":{"usageCookie":"usage-v2","other":"stay"}}`
	if err := repo.UpdateConnectionData(ctx, mixedID, mixedUpdate); err != nil {
		t.Fatalf("update mixed connection: %v", err)
	}

	mixedGot, err := repo.GetProviderConnectionByID(mixedID)
	if err != nil {
		t.Fatalf("get mixed connection: %v", err)
	}
	var mixedParsed struct {
		APIKey string         `json:"apiKey"`
		PSD    map[string]any `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(mixedGot.Data), &mixedParsed); err != nil {
		t.Fatalf("unmarshal mixed hydrated data: %v", err)
	}
	if mixedParsed.APIKey != "sk-top-keep" {
		t.Fatalf("preserved top-level apiKey missing or changed (len=%d)", len(mixedParsed.APIKey))
	}
	if uc, _ := mixedParsed.PSD["usageCookie"].(string); uc != "usage-v2" {
		t.Fatalf("hydrated usageCookie != new rotated value (matched_v1=%v, len=%d)", uc == "usage-v1", len(uc))
	}
}

func TestVaultSealsWindsurfFirebaseIdToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, cleanup := setupTestDBAt(t, path)
	defer cleanup()

	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(database)
	repo.SetVault(v)
	ctx := context.Background()

	const connID = "conn-windsurf-firebase"
	const fbSecret = "fb-jwt-secret-123"
	data := `{"apiKey":"ws-key-1","providerSpecificData":{"firebaseIdToken":"` + fbSecret + `","apiServerUrl":"https://server.invalid"}}`
	if err := repo.CreateProviderConnectionFull(ctx, connID, "windsurf", "oauth", "Windsurf", nil, data); err != nil {
		t.Fatalf("create windsurf connection: %v", err)
	}

	raw := rawConnectionData(t, repo, connID)
	if strings.Contains(raw, fbSecret) || strings.Contains(raw, "ws-key-1") {
		t.Fatalf("raw windsurf data at rest still contains plaintext secret (has_fb=%v, has_key=%v)",
			strings.Contains(raw, fbSecret), strings.Contains(raw, "ws-key-1"))
	}
	if !strings.Contains(raw, "https://server.invalid") {
		t.Fatalf("raw windsurf data lost non-secret apiServerUrl (len=%d)", len(raw))
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("get windsurf connection: %v", err)
	}
	var parsed struct {
		APIKey string         `json:"apiKey"`
		PSD    map[string]any `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(got.Data), &parsed); err != nil {
		t.Fatalf("unmarshal hydrated windsurf data: %v", err)
	}
	if parsed.APIKey != "ws-key-1" {
		t.Fatalf("hydrated windsurf apiKey missing (len=%d)", len(parsed.APIKey))
	}
	if tok, _ := parsed.PSD["firebaseIdToken"].(string); tok != fbSecret {
		t.Fatalf("hydrated firebaseIdToken mismatch (len=%d)", len(tok))
	}
}

func TestVaultSlotTakenRotationPreservesSiblingNestedSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, cleanup := setupTestDBAt(t, path)
	defer cleanup()

	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(database)
	repo.SetVault(v)
	ctx := context.Background()

	const connID = "conn-slot-taken-rotate"
	initial := `{"apiKey":"sk-slot-keep","providerSpecificData":{"usageCookie":"usage-v1","deepSeekCookie":"ds-v1","other":"keep"}}`
	if err := repo.CreateProviderConnectionFull(ctx, connID, "deepseek", "apikey", "DS", nil, initial); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	// Update carries top-level apiKey (SlotSecret taken) and rotates deepSeekCookie
	// while omitting previously sealed sibling usageCookie.
	updated := `{"apiKey":"sk-slot-keep","providerSpecificData":{"deepSeekCookie":"ds-v2","other":"keep"}}`
	if err := repo.UpdateConnectionData(ctx, connID, updated); err != nil {
		t.Fatalf("update connection: %v", err)
	}

	raw := rawConnectionData(t, repo, connID)
	if strings.Contains(raw, "sk-slot-keep") || strings.Contains(raw, "usage-v1") ||
		strings.Contains(raw, "ds-v1") || strings.Contains(raw, "ds-v2") {
		t.Fatalf("raw data at rest leaked sealed credential (len=%d)", len(raw))
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	var parsed struct {
		APIKey string         `json:"apiKey"`
		PSD    map[string]any `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(got.Data), &parsed); err != nil {
		t.Fatalf("unmarshal hydrated data: %v", err)
	}
	if parsed.APIKey != "sk-slot-keep" {
		t.Fatalf("hydrated apiKey mismatch (len=%d)", len(parsed.APIKey))
	}
	if ds, _ := parsed.PSD["deepSeekCookie"].(string); ds != "ds-v2" {
		t.Fatalf("hydrated deepSeekCookie != new value (matched_v1=%v, len=%d)", ds == "ds-v1", len(ds))
	}
	if uc, _ := parsed.PSD["usageCookie"].(string); uc != "usage-v1" {
		t.Fatalf("sibling nested usageCookie lost on slot-taken update (len=%d)", len(uc))
	}
}
