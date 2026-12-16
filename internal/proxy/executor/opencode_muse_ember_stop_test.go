package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/providers"
)

// Upstream parity (decolua/9router@0ebbb1b9): the OpenCode Go upstream
// answers HTTP 400 ("Responses does not support stop sequences") when a
// muse-ember-1.1-free request carries stop, so the field is omitted for
// that model and its reasoning-suffix form — and only for it: the other
// responses-lane models keep stop exactly as the client sent it.
func TestForwardOpencodeGo_MuseEmberOmitsStop(t *testing.T) {
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(gotBody, &parsed)
		model, _ := parsed["model"].(string)
		if _, hasStop := parsed["stop"]; hasStop && model == "muse-ember-1.1-free" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"stop: Responses does not support stop sequences"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responsesEventStream("ok")))
	}))
	defer srv.Close()

	cfg := &providers.ProviderConfig{BaseURL: srv.URL + "/zen/go/v1/chat/completions"}
	input := `"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]`

	tests := []struct {
		model    string
		wantStop bool
	}{
		{"ocg/muse-ember-1.1-free", false},
		{"ocg/muse-ember-1.1-free(high)", false},
		{"ocg/muse-spark-1.3", true},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := &Request{
				Ctx:    t.Context(),
				Client: srv.Client(),
				Config: cfg,
				APIKey: "key",
				Body:   []byte(`{"model":"` + tt.model + `",` + input + `,"stop":["</s>","<|user|>"]}`),
			}
			if err := ForwardOpencodeGo(rec, req); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d, body: %s", rec.Code, rec.Body.String())
			}
			var parsed map[string]any
			if err := json.Unmarshal(gotBody, &parsed); err != nil {
				t.Fatalf("unmarshal upstream body %q: %v", gotBody, err)
			}
			if _, hasStop := parsed["stop"]; hasStop != tt.wantStop {
				t.Fatalf("upstream body stop presence = %v, want %v: %s", hasStop, tt.wantStop, gotBody)
			}
		})
	}
}
