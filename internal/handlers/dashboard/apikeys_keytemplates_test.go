package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// Issue #2707: named API-key policy templates. An operator snapshots an
// existing key's policy into a named template (OmniRoute key-templates port),
// previews what the policy normalizes to, and creates templates from a policy
// body or from a live key. Contract under test:
//
//	GET  /api/key-templates          → { templates, unreadable }
//	POST /api/key-templates          → { template, warnings }
//	POST /api/key-templates/preview  → { policy, warnings, issues }
//
// Duplicate names conflict (409 TEMPLATE_NAME_CONFLICT), warnings that require
// acknowledgement gate the from-key create (409 ACKNOWLEDGEMENT_REQUIRED), and
// stale/invalid policy references come back as structured issues, not 500s.

func keytplRequest(t *testing.T, router http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// keytplPolicy is a valid template policy body: one field past zero on each
// axis so a snapshot/echo assertion can tell the value travelled.
func keytplPolicy() map[string]any {
	return map[string]any{
		"schemaVersion":  1,
		"rateLimit":      map[string]any{"rpm": 10, "tpm": 2000, "rph": 0, "rpd": 0, "concurrency": 2},
		"tokenQuota":     5000,
		"queueTimeoutMs": 250,
		"budget": map[string]any{
			"limitMicros": 1500000, "limitTokens": 100000,
			"period": "monthly", "alertPct": 90, "hardCutoff": true,
		},
		"contextLimit":  4096,
		"expiry":        map[string]any{"mode": "none"},
		"planId":        "",
		"allowedModels": []string{"gpt-4*"},
	}
}

func TestKeyTemplatesCreateFromPolicyAndDuplicateConflict(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	rec := keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name": "Reseller tier", "description": "standard caps", "policy": keytplPolicy(),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create from policy = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Template map[string]any `json:"template"`
		Warnings []any          `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	if created.Template == nil {
		t.Fatalf("create response carries no template: %s", rec.Body.String())
	}
	if got, _ := created.Template["name"].(string); got != "Reseller tier" {
		t.Fatalf("template name = %q, want %q", got, "Reseller tier")
	}
	if len(created.Warnings) != 0 {
		t.Fatalf("create from policy warnings = %v, want empty", created.Warnings)
	}

	// GET lists the template back, nothing unreadable.
	rec = keytplRequest(t, router, http.MethodGet, "/api/key-templates", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Templates  []map[string]any `json:"templates"`
		Unreadable []map[string]any `json:"unreadable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(list.Templates) != 1 || len(list.Unreadable) != 0 {
		t.Fatalf("list = %d templates, %d unreadable, want 1/0", len(list.Templates), len(list.Unreadable))
	}

	// A duplicate name conflicts even in a different case (OmniRoute
	// KeyTemplateNameConflictError → 409 TEMPLATE_NAME_CONFLICT).
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name": "reseller TIER", "policy": keytplPolicy(),
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "TEMPLATE_NAME_CONFLICT") {
		t.Fatalf("conflict body missing code: %s", body)
	}

	// Both sources (policy and fromKeyId) is a bad request, not a 500.
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name": "Ambiguous", "policy": keytplPolicy(), "fromKeyId": "whatever",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("policy+fromKeyId = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestKeyTemplatesCreateFromKeySnapshotsPolicy(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	id, _ := createTestKey(t, router, "Source key")
	// Give the key real policy values on every axis the template captures.
	rec := keytplRequest(t, router, http.MethodPut, "/api/keys/"+id, map[string]any{
		"rateLimitRpm": 10, "rateLimitTpm": 2000, "rateLimitRph": 100, "rateLimitRpd": 500,
		"rateLimitConcurrency": 2, "tokenQuota": 5000, "queueTimeoutMs": 250,
		"limitMicros": 1500000, "limitTokens": 100000, "budgetPeriod": "monthly",
		"alertPct": 90, "hardCutoff": true, "contextLimit": 4096,
		"expiresAt": time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed key policy = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rec = keytplRequest(t, router, http.MethodPut, "/api/keys/"+id+"/models", map[string]any{
		"models": []string{"gpt-4*"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed key models = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name": "From source key", "fromKeyId": id,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create from key = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Template struct {
			Policy map[string]any `json:"policy"`
		} `json:"template"`
		Warnings []map[string]any `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal create-from-key response: %v", err)
	}
	policy := created.Template.Policy
	if policy == nil {
		t.Fatalf("create-from-key response carries no policy: %s", rec.Body.String())
	}
	rate, _ := policy["rateLimit"].(map[string]any)
	if rate["rpm"].(float64) != 10 || rate["rpd"].(float64) != 500 || rate["concurrency"].(float64) != 2 {
		t.Fatalf("snapshot rate limits = %v, want rpm 10 rpd 500 concurrency 2", rate)
	}
	if policy["tokenQuota"].(float64) != 5000 || policy["queueTimeoutMs"].(float64) != 250 {
		t.Fatalf("snapshot quota/queue = %v/%v, want 5000/250", policy["tokenQuota"], policy["queueTimeoutMs"])
	}
	budget, _ := policy["budget"].(map[string]any)
	if budget["limitMicros"].(float64) != 1500000 || budget["period"] != "monthly" || budget["hardCutoff"] != true {
		t.Fatalf("snapshot budget = %v, want micros 1500000 monthly hardCutoff", budget)
	}
	if policy["contextLimit"].(float64) != 4096 {
		t.Fatalf("snapshot contextLimit = %v, want 4096", policy["contextLimit"])
	}
	models, _ := policy["allowedModels"].([]any)
	if len(models) != 1 || models[0] != "gpt-4*" {
		t.Fatalf("snapshot allowedModels = %v, want [gpt-4*]", models)
	}
	// A fixed expiry becomes a relative lifetime from creation, with a
	// non-blocking warning saying so (OmniRoute captureExpiry).
	expiry, _ := policy["expiry"].(map[string]any)
	if expiry["mode"] != "relative" {
		t.Fatalf("snapshot expiry mode = %v, want relative", expiry["mode"])
	}
	ttl, _ := expiry["ttlSeconds"].(float64)
	if ttl < 7100 || ttl > 7205 {
		t.Fatalf("snapshot ttlSeconds = %v, want ~7200", ttl)
	}
	var converted bool
	for _, w := range created.Warnings {
		if w["code"] == "EXPIRY_CONVERTED_TO_RELATIVE" {
			converted = true
			if w["requiresAcknowledgement"] == true {
				t.Fatalf("EXPIRY_CONVERTED_TO_RELATIVE must not require acknowledgement: %v", w)
			}
		}
	}
	if !converted {
		t.Fatalf("warnings missing EXPIRY_CONVERTED_TO_RELATIVE: %v", created.Warnings)
	}
}

func TestKeyTemplatesCreateFromKeyRequiresAcknowledgement(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	id, _ := createTestKey(t, router, "Expired key")
	rec := keytplRequest(t, router, http.MethodPut, "/api/keys/"+id, map[string]any{
		"expiresAt": time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed expired key = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// The snapshot flags the expired source; the create refuses until the
	// operator acknowledges (OmniRoute ACKNOWLEDGEMENT_REQUIRED).
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name": "From expired", "fromKeyId": id,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("create from expired key = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var conflict struct {
		Code     string           `json:"code"`
		Warnings []map[string]any `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("unmarshal conflict body: %v", err)
	}
	if conflict.Code != "ACKNOWLEDGEMENT_REQUIRED" {
		t.Fatalf("conflict code = %q, want ACKNOWLEDGEMENT_REQUIRED", conflict.Code)
	}
	codes := map[string]bool{}
	for _, w := range conflict.Warnings {
		if w["requiresAcknowledgement"] != true {
			t.Fatalf("pending warning %v must require acknowledgement", w)
		}
		codes[w["code"].(string)] = true
	}
	if !codes["KEY_EXPIRED"] || !codes["EXPIRY_NOT_DERIVABLE"] {
		t.Fatalf("pending warnings = %v, want KEY_EXPIRED and EXPIRY_NOT_DERIVABLE", codes)
	}

	// Acknowledging both codes lets the create through.
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name":        "From expired",
		"fromKeyId":   id,
		"acknowledge": []string{"KEY_EXPIRED", "EXPIRY_NOT_DERIVABLE"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("acknowledged create = %d, want 201: %s", rec.Code, rec.Body.String())
	}

	// An unknown source key is a 404, not a 500.
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates", map[string]any{
		"name": "Ghost", "fromKeyId": "no-such-key",
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown fromKeyId = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}

func TestKeyTemplatesPreviewFromPolicyValidatesAndReportsRefs(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	// A valid policy previews unchanged: normalized policy, no warnings.
	rec := keytplRequest(t, router, http.MethodPost, "/api/key-templates/preview", map[string]any{
		"policy": keytplPolicy(),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		Policy   map[string]any   `json:"policy"`
		Warnings []map[string]any `json:"warnings"`
		Issues   []map[string]any `json:"issues"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	if preview.Policy == nil || len(preview.Warnings) != 0 || len(preview.Issues) != 0 {
		t.Fatalf("preview = policy %v warnings %v issues %v", preview.Policy != nil, preview.Warnings, preview.Issues)
	}
	if rate := preview.Policy["rateLimit"].(map[string]any); rate["rpm"].(float64) != 10 {
		t.Fatalf("preview rpm = %v, want 10", rate["rpm"])
	}

	// An invalid field is a structured VALIDATION_FAILED issue body, not a 500.
	bad := keytplPolicy()
	bad["rateLimit"] = map[string]any{"rpm": -5, "tpm": 0, "rph": 0, "rpd": 0, "concurrency": 0}
	bad["budget"] = map[string]any{"limitMicros": 0, "limitTokens": 0, "period": "fortnightly", "alertPct": 90, "hardCutoff": false}
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates/preview", map[string]any{"policy": bad})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid preview = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	var invalid struct {
		Code   string           `json:"code"`
		Issues []map[string]any `json:"issues"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &invalid); err != nil {
		t.Fatalf("unmarshal invalid preview: %v", err)
	}
	if invalid.Code != "VALIDATION_FAILED" {
		t.Fatalf("invalid code = %q, want VALIDATION_FAILED", invalid.Code)
	}
	paths := map[string]bool{}
	for _, issue := range invalid.Issues {
		paths[issue["path"].(string)] = true
	}
	if !paths["policy.rateLimit.rpm"] || !paths["policy.budget.period"] {
		t.Fatalf("validation issues = %v, want policy.rateLimit.rpm and policy.budget.period", paths)
	}

	// A stale reference (planId pointing at no plan) is reported, not fatal.
	stale := keytplPolicy()
	stale["planId"] = "deleted-plan"
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates/preview", map[string]any{"policy": stale})
	if rec.Code != http.StatusOK {
		t.Fatalf("stale-ref preview = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	preview.Issues = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("unmarshal stale preview: %v", err)
	}
	if len(preview.Issues) != 1 {
		t.Fatalf("stale-ref issues = %v, want exactly one", preview.Issues)
	}
	issue := preview.Issues[0]
	if issue["path"] != "policy.planId" || issue["code"] != "UNKNOWN_PLAN" {
		t.Fatalf("stale-ref issue = %v, want policy.planId/UNKNOWN_PLAN", issue)
	}
}

func TestKeyTemplatesPreviewFromKeyAndUnreadableList(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}

	// Preview of a live key mirrors the snapshot the create would take.
	id, _ := createTestKey(t, router, "Preview source")
	rec := keytplRequest(t, router, http.MethodPut, "/api/keys/"+id, map[string]any{"rateLimitRpm": 7})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed key = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates/preview", map[string]any{"fromKeyId": id})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview from key = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		Policy map[string]any `json:"policy"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("unmarshal preview-from-key: %v", err)
	}
	if rate := preview.Policy["rateLimit"].(map[string]any); rate["rpm"].(float64) != 7 {
		t.Fatalf("preview rpm = %v, want 7", rate["rpm"])
	}

	// Unknown source key: 404.
	rec = keytplRequest(t, router, http.MethodPost, "/api/key-templates/preview", map[string]any{"fromKeyId": "ghost"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("preview unknown key = %d, want 404: %s", rec.Code, rec.Body.String())
	}

	// A corrupt stored policy does not hide the other templates: it lands in
	// `unreadable` with its code and the list still answers 200.
	if err := repo.CreateKeyTemplate(db.KeyTemplate{
		ID: "t-corrupt", Name: "corrupt", Policy: "{not json",
	}); err != nil {
		t.Fatalf("seed corrupt template: %v", err)
	}
	rec = keytplRequest(t, router, http.MethodGet, "/api/key-templates", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list with corrupt row = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Templates  []map[string]any `json:"templates"`
		Unreadable []map[string]any `json:"unreadable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal corrupt list: %v", err)
	}
	if len(list.Templates) != 0 || len(list.Unreadable) != 1 {
		t.Fatalf("corrupt list = %d templates, %d unreadable, want 0/1", len(list.Templates), len(list.Unreadable))
	}
	if got := fmt.Sprint(list.Unreadable[0]["name"]); got != "corrupt" {
		t.Fatalf("unreadable entry name = %q, want corrupt", got)
	}
}
