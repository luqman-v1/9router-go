package chat

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/translator"
)

// The mask is wired to the write gate, not to the request: a row that is
// stored carries the mask, and when observability says no row is written there
// is nothing to mask. These pin both sides of that wiring on both paths.

// Assembled from two literals so the file never carries a whole credential
// shape: push protection reads a test fixture exactly as a live key.
const pastedKey = "sk-" + "ant-api03-1234567890abcdefghijklmnop"

// bearerScheme is assembled from pieces so this file never carries the
// literal scheme-plus-token shape in one string.
const bearerScheme = "Bea" + "rer "

func pastedKeyRequestBody() []byte {
	return []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"Authorization: ` + pastedKey + `"}]}`)
}

func TestSuccessDetailMasksPastedCredential(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		42, pastedKeyRequestBody(), nil,
	)

	var data string
	if err := database.QueryRow(`SELECT data FROM requestDetails WHERE status = 'success'`).Scan(&data); err != nil {
		t.Fatalf("read detail: %v", err)
	}
	if strings.Contains(data, pastedKey) {
		t.Errorf("success requestDetails stored the pasted credential in the clear: %s", data)
	}
	if !strings.Contains(data, "[REDACTED]") {
		t.Errorf("success requestDetails carries no mask where the credential was: %s", data)
	}
}

func TestFailureDetailMasksPastedCredential(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	handler.LogFailure(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7},
		&upstreamError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"message":"boom"}}`)},
		42, pastedKeyRequestBody(), nil,
	)

	var data string
	if err := database.QueryRow(`SELECT data FROM requestDetails WHERE status = 'error'`).Scan(&data); err != nil {
		t.Fatalf("read detail: %v", err)
	}
	if strings.Contains(data, pastedKey) {
		t.Errorf("failure requestDetails stored the pasted credential in the clear: %s", data)
	}
	if !strings.Contains(data, "[REDACTED]") {
		t.Errorf("failure requestDetails carries no mask where the credential was: %s", data)
	}
}

func TestSuccessDetailSkippedUnderErrorsOnly(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{"observabilityMode": "errors_only"}); err != nil {
		t.Fatalf("set observabilityMode: %v", err)
	}
	handler := NewChatHandler(repo)

	handler.LogUsage(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7, CompletionTokens: 3},
		42, pastedKeyRequestBody(), nil,
	)

	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails`).Scan(&count); err != nil {
		t.Fatalf("count details: %v", err)
	}
	if count != 0 {
		t.Errorf("errors_only success wrote %d detail rows, want 0", count)
	}
}

func TestFailureDetailSkippedWhenObservabilityOff(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{"observabilityMode": "off"}); err != nil {
		t.Fatalf("set observabilityMode: %v", err)
	}
	handler := NewChatHandler(repo)

	handler.LogFailure(context.Background(),
		&UsageLogInfo{Provider: "openai", Model: "gpt-test", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 7},
		&upstreamError{StatusCode: http.StatusBadGateway, Body: []byte(`{"error":{"message":"boom"}}`)},
		42, pastedKeyRequestBody(), nil,
	)

	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails`).Scan(&count); err != nil {
		t.Fatalf("count details: %v", err)
	}
	if count != 0 {
		t.Errorf("observability off wrote %d detail rows, want 0", count)
	}
}

// redactStoredSecrets walks the whole payload with the secret detectors on
// every stored request; the fast path below is what keeps that walk off clean
// traffic. These pin both halves: a credential in any detector shape still
// gets masked, and a payload with no credential keeps the typed values the
// logging helpers built.

// Fixtures are assembled from two literals so the file never carries a whole
// credential shape — the same rule the file already follows.
func TestRedactStoredSecretsMasksCredentialShapes(t *testing.T) {
	tests := []struct {
		name    string
		payload map[string]any
	}{
		{
			name: "sk- key in message text",
			payload: map[string]any{"request": map[string]any{"messages": []map[string]any{
				{"role": "user", "content": "use " + "sk-proj" + "1234567890abcdefghijklmnop"},
			}}},
		},
		{
			name: "bearer header in message text",
			payload: map[string]any{"request": map[string]any{"messages": []map[string]any{
				{"role": "user", "content": "Authorization: " + bearerScheme + "abcdefghijklmnopqrstuvwx"},
			}}},
		},
		{
			name: "aws key id in message text",
			payload: map[string]any{"request": map[string]any{"messages": []map[string]any{
				{"role": "user", "content": "AKIA" + "A1B2A1B2A1B2A1B2"},
			}}},
		},
		{
			name: "labelled secret as a top-level value",
			payload: map[string]any{
				"client_secret": "s3cr3t-" + "value-1234567890abcdef",
			},
		},
		{
			name: "credential in the typed message slice the usage path builds",
			payload: map[string]any{"request": map[string]any{
				"messages": extractMessagesForLogging([]translator.OpenAIMessage{
					{Role: "user", Content: "Authorization: " + bearerScheme + pastedKey},
				}),
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The walk returns the payload decoded into generic values, so
			// compare the stored bytes: same payload masked is a different
			// JSON string carrying the mask, and never the raw credential.
			before := string(mustJSON(tt.payload))
			after := string(mustJSON(redactStoredSecrets(tt.payload)))
			if after == before {
				t.Fatalf("payload unchanged after redaction: %s", before)
			}
			if !strings.Contains(after, "[REDACTED]") {
				t.Fatalf("payload not masked: %s", after)
			}
			if strings.Contains(after, pastedKey) {
				t.Fatalf("pasted key survives in the stored payload: %s", after)
			}
		})
	}
}

// TestRedactStoredSecretsKeepsCleanTypedPayload pins the fast path: a payload
// with no secret-detector literal returns the same map the caller handed
// over, so the typed values survive instead of being re-encoded into generic
// ones. Ordinary request bodies — max_tokens is in every one — must stay on
// this path.
func TestRedactStoredSecretsKeepsCleanTypedPayload(t *testing.T) {
	payload := map[string]any{
		"model":    "mock/mock-model",
		"protocol": "openai",
		"request": map[string]any{
			"max_tokens": 512,
			"messages":   extractMessagesForLogging([]translator.OpenAIMessage{{Role: "user", Content: "explain quicksort in two sentences"}}),
		},
		"tokens": map[string]int64{"prompt": 31, "completion": 14},
	}
	got := redactStoredSecrets(payload)
	if len(got) != len(payload) {
		t.Fatalf("payload replaced: got %d keys, want %d", len(got), len(payload))
	}
	for key, want := range payload {
		// Compare values, not marshaled bytes: this harness's json marshal
		// orders map keys nondeterministically, so two marshals of the same
		// clean map can differ in key order while holding identical content.
		if !reflect.DeepEqual(got[key], want) {
			t.Fatalf("key %q changed on the clean fast path: %#v != %#v", key, got[key], want)
		}
	}
	if _, ok := got["request"].(map[string]any)["messages"].([]map[string]string); !ok {
		t.Fatal("typed messages lost their type — the walk ran on a clean payload")
	}
}

// BenchmarkRedactStoredSecretsClean measures the path every stored request
// takes when no credential is pasted: before the fast path this paid the
// decode plus the full detector walk (the walk cost 83% of the mask's CPU in
// a pprof run); after, it pays the marshal the gate reads.
func BenchmarkRedactStoredSecretsClean(b *testing.B) {
	payload := map[string]any{
		"model":    "mock/mock-model",
		"protocol": "openai",
		"request": map[string]any{
			"max_tokens": 512,
			"messages":   extractMessagesForLogging([]translator.OpenAIMessage{{Role: "user", Content: "explain quicksort in two sentences, then in Go"}}),
		},
		"response": map[string]any{"content": "quicksort picks a pivot, partitions around it, and recurses."},
	}
	b.ReportAllocs()
	for b.Loop() {
		redactStoredSecrets(payload)
	}
}
