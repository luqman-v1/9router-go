package chat

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
)

// Per-request log omission (#2691): the Helicone-Omit-Request /
// Helicone-Omit-Response headers stop this request's prompt/response bodies
// from reaching the request-detail store while the request is served
// normally. The contract under test:
//   - the usageHistory row (tokens, cost, provider, latency) is written the
//     same way — budgets read it and must not under-count an omitted request;
//   - the request detail row still exists (status, tokens, latency) with the
//     omitted bodies replaced by the "[omitted by request]" marker, so the
//     dashboard payload view explains the gap instead of looking like a bug;
//   - each header omits only its own body;
//   - an unrecognised header value omits nothing (a header that may only
//     narrow logging must fail toward logging), and the operator's
//     ObservabilityMode still wins: "off" logs nothing even with both
//     headers set.

const (
	omitTestPrompt    = "top-secret-prompt-2691"
	omitTestResponse  = "upstream-says-hi-2691"
	omitTestErrorBody = "upstream-blew-up-secret-2691"
	omitWantedMarker  = "[omitted by request]"
)

// setupOmitUpstream stands in for the provider with the given response and
// registers it as the deepseek connection the request resolves to.
func setupOmitUpstream(t *testing.T, database *sql.DB, status int, body string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(upstream.Close)

	customData, err := json.Marshal(map[string]any{
		"apiKey":  "***" + "omit-test-2691",
		"baseUrl": upstream.URL,
	})
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-omit-2691', 'deepseek', 'apikey', 'Mock DeepSeek', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(customData)); err != nil {
		t.Fatalf("failed to insert mock connection: %v", err)
	}
}

// postOmitChatRequest sends one non-streaming chat request through the real
// handler, with the given omit headers set.
func postOmitChatRequest(t *testing.T, handler *ChatHandler, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	reqBody := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"` + omitTestPrompt + `"}],"stream":false}`
	req := httptest.NewRequest("POST", "/chat/completions", strings.NewReader(reqBody))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)
	return rec
}

func omitSuccessBody() string {
	return `{"id":"resp-omit","choices":[{"message":{"content":"` + omitTestResponse + `"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
}

// storedOmitDetail reads the detail row this test's request wrote. The filter
// names the mock connection: a failing request can also write a row for the
// fixture's real deepseek connection (the fallback tries it next), and that
// row must never satisfy the assertion.
func storedOmitDetail(t *testing.T, database *sql.DB, status string) string {
	t.Helper()
	var data string
	if err := database.QueryRow(`SELECT data FROM requestDetails WHERE status = ? AND connectionId = 'conn-omit-2691'`, status).Scan(&data); err != nil {
		t.Fatalf("read %s detail row: %v", status, err)
	}
	return data
}

func assertOmitUsageRecorded(t *testing.T, database *sql.DB) {
	t.Helper()
	var prompt, completion int
	if err := database.QueryRow(`SELECT promptTokens, completionTokens FROM usageHistory WHERE provider = 'deepseek' AND connectionId = 'conn-omit-2691'`).Scan(&prompt, &completion); err != nil {
		t.Fatalf("usageHistory row missing for an omitted request: %v", err)
	}
	if prompt != 10 || completion != 5 {
		t.Errorf("usage accounting changed for an omitted request: prompt=%d completion=%d, want 10/5", prompt, completion)
	}
}

func TestOmitRequestHeaderKeepsUsageAndSkipsRequestBody(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	setupOmitUpstream(t, database, http.StatusOK, omitSuccessBody())
	handler := NewChatHandler(db.NewRepo(database))

	rec := postOmitChatRequest(t, handler, map[string]string{"Helicone-Omit-Request": "true"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}

	// The contract the budgets depend on: an omitted request still books its
	// usage row.
	assertOmitUsageRecorded(t, database)

	data := storedOmitDetail(t, database, "success")
	if strings.Contains(data, omitTestPrompt) {
		t.Errorf("Helicone-Omit-Request left the request body in the stored detail: %s", data)
	}
	if !strings.Contains(data, omitWantedMarker) {
		t.Errorf("omitted request body is not marked for the dashboard: %s", data)
	}
	if !strings.Contains(data, omitTestResponse) {
		t.Errorf("Omit-Request dropped the response body too; only the request must be omitted: %s", data)
	}
}

func TestOmitResponseHeaderKeepsUsageAndSkipsResponseBody(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	setupOmitUpstream(t, database, http.StatusOK, omitSuccessBody())
	handler := NewChatHandler(db.NewRepo(database))

	rec := postOmitChatRequest(t, handler, map[string]string{"Helicone-Omit-Response": "true"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}

	assertOmitUsageRecorded(t, database)

	data := storedOmitDetail(t, database, "success")
	if strings.Contains(data, omitTestResponse) {
		t.Errorf("Helicone-Omit-Response left the response body in the stored detail: %s", data)
	}
	if !strings.Contains(data, omitWantedMarker) {
		t.Errorf("omitted response body is not marked for the dashboard: %s", data)
	}
	if !strings.Contains(data, omitTestPrompt) {
		t.Errorf("Omit-Response dropped the request body too; only the response must be omitted: %s", data)
	}
}

func TestOmitResponseHeaderOnFailureBlanksUpstreamErrorBody(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	upstreamBody := `{"error":{"message":"` + omitTestErrorBody + `"}}`
	setupOmitUpstream(t, database, http.StatusInternalServerError, upstreamBody)
	handler := NewChatHandler(db.NewRepo(database))

	rec := postOmitChatRequest(t, handler, map[string]string{"Helicone-Omit-Response": "true"})
	if rec.Code == 0 {
		t.Fatal("handler produced no response")
	}

	// The failure row keeps status and the request, but the response-derived
	// error text is the response body's text and must not be stored.
	data := storedOmitDetail(t, database, "error")
	if strings.Contains(data, omitTestErrorBody) {
		t.Errorf("Helicone-Omit-Response left the upstream error body in the stored detail: %s", data)
	}
	if !strings.Contains(data, omitWantedMarker) {
		t.Errorf("omitted failure response is not marked for the dashboard: %s", data)
	}
	if !strings.Contains(data, omitTestPrompt) {
		t.Errorf("Omit-Response dropped the request body too; only the response must be omitted: %s", data)
	}
}

func TestNoOmitHeadersLogNormally(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	setupOmitUpstream(t, database, http.StatusOK, omitSuccessBody())
	handler := NewChatHandler(db.NewRepo(database))

	rec := postOmitChatRequest(t, handler, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}

	data := storedOmitDetail(t, database, "success")
	if !strings.Contains(data, omitTestPrompt) || !strings.Contains(data, omitTestResponse) {
		t.Errorf("a request without omit headers must log both bodies as before: %s", data)
	}
}

func TestGarbageOmitHeaderValueLogsNormally(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	setupOmitUpstream(t, database, http.StatusOK, omitSuccessBody())
	handler := NewChatHandler(db.NewRepo(database))

	rec := postOmitChatRequest(t, handler, map[string]string{
		"Helicone-Omit-Request":  "please",
		"Helicone-Omit-Response": "1.0",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}

	data := storedOmitDetail(t, database, "success")
	if !strings.Contains(data, omitTestPrompt) || !strings.Contains(data, omitTestResponse) {
		t.Errorf("an unparsed omit value must fail toward logging, not toward omission: %s", data)
	}
}

func TestObservabilityOffWinsOverOmitHeaders(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	setupOmitUpstream(t, database, http.StatusOK, omitSuccessBody())
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{"observabilityMode": "off"}); err != nil {
		t.Fatalf("set observabilityMode: %v", err)
	}
	handler := NewChatHandler(repo)

	rec := postOmitChatRequest(t, handler, map[string]string{
		"Helicone-Omit-Request":  "true",
		"Helicone-Omit-Response": "true",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}

	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails`).Scan(&count); err != nil {
		t.Fatalf("count details: %v", err)
	}
	if count != 0 {
		t.Errorf("observability off wrote %d detail rows despite the headers, want 0", count)
	}
	// And the usage row is still there — "off" never touches accounting.
	assertOmitUsageRecorded(t, database)
}
