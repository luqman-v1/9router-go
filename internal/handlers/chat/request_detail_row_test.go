package chat

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"9router/proxy/internal/guardrails"
)

// detailRowFixture builds the typed row the success path stores, with the same
// values the map-based row carried.
func detailRowFixture() requestDetailRow {
	row := requestDetailRow{
		ID:           "1-gpt-test",
		Provider:     "openai",
		Model:        "gpt-test",
		ConnectionID: "conn-1",
		ConnName:     "mock",
		APIKey:       maskAPIKey("sk-mock-key-1234"),
		Status:       "success",
		Timestamp:    "2026-12-03T00:00:00.000Z",
		StartedAt:    "2026-12-03T00:00:00.000Z",
		EndedAt:      "2026-12-03T00:00:01.000Z",
		Latency:      map[string]int64{"ttft": 5, "total": 42},
		Tokens:       map[string]int{"prompt_tokens": 7, "completion_tokens": 3},
		Response:     requestDetailResponse{Content: "Hello world"},
	}
	row.Request.Messages = []map[string]string{{"role": "user", "content": "hi"}}
	return row
}

// TestRequestDetailRowKeepsTheStoredKeySet pins the shape: every key the
// map-based row carried is present with the same value type, so a dashboard
// reader sees the row it always saw. The gate relies on apiKey being a plain
// string field, so its presence is pinned too.
func TestRequestDetailRowKeepsTheStoredKeySet(t *testing.T) {
	raw, err := json.Marshal(detailRowFixture())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{
		"id", "provider", "model", "requestedModel", "connectionId", "connName",
		"connEmail", "account", "apiKey", "combo", "protocol", "cacheSource",
		"status", "timestamp", "startedAt", "endedAt", "latency", "tokens",
		"cost", "request", "response",
	} {
		if !strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("stored row lost the %q key: %s", key, raw)
		}
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatalf("stored row is not JSON: %v", err)
	}
	if _, ok := row["anomalies"]; ok {
		t.Errorf("anomalies must stay absent when empty, got %v", row["anomalies"])
	}
	if _, ok := row["attempts"]; ok {
		t.Errorf("attempts must stay absent when empty, got %v", row["attempts"])
	}
	req, _ := row["request"].(map[string]any)
	if msgs, _ := req["messages"].([]any); len(msgs) != 1 {
		t.Errorf("request.messages lost its shape: %v", req)
	}
}

// TestStripJSONMemberCoversItsEdgeCases pins the splice the gate depends on:
// the member is gone, the object stays valid, and every shape it cannot handle
// safely comes back untouched (which costs the walk, never a leak).
func TestStripJSONMemberCoversItsEdgeCases(t *testing.T) {
	in := []byte(`{"a":"1","apiKey":"sk-mock-***","b":"2"}`)
	got := stripJSONMember(in, "apiKey")
	if string(got) != `{"a":"1","b":"2"}` {
		t.Fatalf("middle member: got %s", got)
	}
	var row map[string]any
	if err := json.Unmarshal(got, &row); err != nil {
		t.Fatalf("spliced object is not valid JSON: %v (%s)", err, got)
	}
	if _, ok := row["apiKey"]; ok {
		t.Errorf("the apiKey member survived: %s", got)
	}

	last := []byte(`{"a":"1","apiKey":"sk-x"}`)
	got = stripJSONMember(last, "apiKey")
	if string(got) != `{"a":"1"}` {
		t.Fatalf("last member: got %s", got)
	}

	// A value with an escape is declined: the first quote we would find is the
	// wrong one, and a mangled object is worse than no splice.
	escaped := []byte(`{"apiKey":"a\"b","b":"2"}`)
	if got := stripJSONMember(escaped, "apiKey"); string(got) != string(escaped) {
		t.Fatalf("an escaped value was spliced anyway: %s", got)
	}
	// A non-string value is declined too.
	num := []byte(`{"apiKey":7,"b":"2"}`)
	if got := stripJSONMember(num, "apiKey"); string(got) != string(num) {
		t.Fatalf("a non-string value was spliced: %s", got)
	}
	// A missing member is a no-op.
	missing := []byte(`{"a":"1"}`)
	if got := stripJSONMember(missing, "apiKey"); string(got) != string(missing) {
		t.Fatalf("a missing member changed the bytes: %s", got)
	}
}

// TestRequestDetailRowSkipsTheWalkWhenOnlyItsMaskedKeyCarriesALiteral pins the
// fast path: the row's own masked apiKey must not send the row through the
// detector walk. The gate splices the field out of the bytes it reads, so a row
// that carries no real credential comes back byte-identical to its marshal.
func TestRequestDetailRowSkipsTheWalkWhenOnlyItsMaskedKeyCarriesALiteral(t *testing.T) {
	row := detailRowFixture()
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !hasSecretShapeForTest(raw) {
		t.Fatalf("the fixture does not even fire the gate, so the fast path is not exercised: %s", raw)
	}
	masked, changed := redactStoredDetailBytes(raw)
	if changed {
		t.Fatalf("the walk ran on a row with no credential: %s", masked)
	}
	if string(masked) != string(raw) {
		t.Fatalf("the fast path rewrote a clean row:\n got %s\nwant %s", masked, raw)
	}
}

// TestRequestDetailRowStillMasksAPastedCredential is the control: a credential
// in the stored content is still masked, so the byte-level gate cannot become a
// leak.
func TestRequestDetailRowStillMasksAPastedCredential(t *testing.T) {
	pasted := "sk-" + "live-" + "abcdefghijklmnopqrstuvwxyz012345"
	row := detailRowFixture()
	row.Response.Content = "use my key " + pasted
	row.Request.Messages = []map[string]string{{"role": "user", "content": "Authorization: " + pasted}}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	masked, changed := redactStoredDetailBytes(raw)
	if !changed {
		t.Fatalf("a pasted credential was not detected: %s", raw)
	}
	if strings.Contains(string(masked), pasted) {
		t.Fatalf("the pasted credential survived: %s", masked)
	}
	if !strings.Contains(string(masked), "[REDACTED]") {
		t.Errorf("the row carries no mask where the credential was: %s", masked)
	}
}

// TestRequestDetailRowCompactsOversizedResponseImage pins the one compaction the
// map walk used to do for the success row: an oversized inline image in the
// response content is replaced by its reference, and an ordinary response is
// untouched.
func TestRequestDetailRowCompactsOversizedResponseImage(t *testing.T) {
	small := "Hello world"
	if got := collapseOversizedDataURLForLog(small); got != small {
		t.Errorf("an ordinary response was rewritten: %q", got)
	}
	oversize := "data:image/png;base64," + strings.Repeat("A", 70000)
	compacted, _ := collapseOversizedDataURLForLog(oversize).(map[string]any)
	if compacted == nil {
		t.Fatalf("an oversized inline image survived in the response content")
	}
	if compacted["_omniroute_image_ref"] != true {
		t.Errorf("the response image was not compacted to a reference: %v", compacted)
	}
	if compacted["base64Bytes"] != len(oversize)-len("data:image/png;base64,") {
		t.Errorf("the reference lost the image length: %v", compacted)
	}
}

// hasSecretShapeForTest reports whether the row's own bytes fire the secret
// gate, which is the false positive the splice removes.
func hasSecretShapeForTest(raw []byte) bool {
	return guardrails.HasSecretShape(raw)
}
