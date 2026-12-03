package chat

import (
	json "encoding/json/v2"
	"testing"
)

// benchRowFixture builds the typed row the success path stores, with the values
// a real logged request carries.
func benchRowFixture() requestDetailRow {
	row := requestDetailRow{
		ID:             "1796000000000-gpt-test",
		Provider:       "openai",
		Model:          "gpt-test",
		RequestedModel: "gpt-test",
		ConnectionID:   "conn-1",
		ConnName:       "mock",
		ConnEmail:      "ops@example.com",
		Account:        "ops@example.com",
		APIKey:         maskAPIKey("sk-mock-key-1234"),
		Combo:          "",
		Protocol:       "openai",
		CacheSource:    "",
		Status:         "success",
		Timestamp:      "2026-12-04T00:00:00.000Z",
		StartedAt:      "2026-12-04T00:00:00.000Z",
		EndedAt:        "2026-12-04T00:00:01.000Z",
		Latency:        map[string]int64{"ttft": 5, "total": 42},
		Tokens: map[string]int{
			"prompt_tokens": 7, "completion_tokens": 3, "cached_tokens": 0,
			"cache_creation_input_tokens": 0, "reasoning_tokens": 0,
		},
		Cost:     0.0001,
		Response: requestDetailResponse{Content: "Hello world"},
	}
	row.Request.Messages = []map[string]string{
		{"role": "user", "content": "Hello"},
		{"role": "assistant", "content": "Hi there"},
	}
	return row
}

// benchMapRow builds the row the way the map-based path built it, so the two
// paths are measured against the same fixture.
func benchMapRow() map[string]any {
	row := benchRowFixture()
	return map[string]any{
		"id":             row.ID,
		"provider":       row.Provider,
		"model":          row.Model,
		"requestedModel": row.RequestedModel,
		"connectionId":   row.ConnectionID,
		"connName":       row.ConnName,
		"connEmail":      row.ConnEmail,
		"account":        row.Account,
		"apiKey":         row.APIKey,
		"combo":          row.Combo,
		"protocol":       row.Protocol,
		"cacheSource":    row.CacheSource,
		"status":         row.Status,
		"timestamp":      row.Timestamp,
		"startedAt":      row.StartedAt,
		"endedAt":        row.EndedAt,
		"latency":        row.Latency,
		"tokens":         row.Tokens,
		"cost":           row.Cost,
		"request":        map[string]any{"messages": row.Request.Messages},
		"response":       map[string]any{"content": row.Response.Content},
	}
}

// BenchmarkRequestDetailRowMapPath measures the row the way it was built before
// the typed row: build the map, clone it for the secret gate, marshal twice.
func BenchmarkRequestDetailRowMapPath(b *testing.B) {
	var sink []byte
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		payload := benchMapRow()
		compacted := compactOversizedImages(payload)
		gated, _ := compacted.(map[string]any)
		gate := marshalForSecretGate(gated)
		_ = gate
		out, err := json.Marshal(gated)
		if err != nil {
			b.Fatal(err)
		}
		sink = out
	}
	_ = sink
}

// BenchmarkRequestDetailRowTypedPath measures the typed row: build the struct,
// marshal once, and run the gate on the marshaled bytes with the masked key
// member spliced out.
func BenchmarkRequestDetailRowTypedPath(b *testing.B) {
	var sink []byte
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		row := benchRowFixture()
		out, err := json.Marshal(row)
		if err != nil {
			b.Fatal(err)
		}
		if _, changed := redactStoredDetailBytes(out); changed {
			b.Fatal("a clean row went through the walk")
		}
		sink = out
	}
	_ = sink
}
