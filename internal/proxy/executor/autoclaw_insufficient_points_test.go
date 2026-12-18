package executor

import (
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/oauth"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// AutoClaw answers a spent points bucket inside its 200 SSE stream
// (business code 810000 / "Insufficient points"), not as an HTTP status.
// The non-stream lane folded that frame into a 200 {"error": ...} body
// and returned success, so the turn recorded as served, the account was
// never parked, and the dashboard showed no error while every retry hit
// the same wall.
func autoclawInsufficientPointsServer(t *testing.T, frame string) {
	t.Helper()
	oauth.ResetRefreshCache()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/userapi/v1/refresh" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"at-2","refresh_token":"rt-2"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + frame + "\n\n" + "data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	oldBase := autoclawExecutorBaseURL
	autoclawExecutorBaseURL = srv.URL
	t.Cleanup(func() { autoclawExecutorBaseURL = oldBase })
	oldRefresh := oauth.SetAutoclawBaseURLForTest(srv.URL)
	t.Cleanup(func() { oauth.SetAutoclawBaseURLForTest(oldRefresh) })
}

func TestAutoclawExecutorNonStreamInsufficientPointsIsNotASuccess(t *testing.T) {
	autoclawInsufficientPointsServer(t, `{"id":"x","object":"chat.completion.chunk","choices":[],"error":{"code":810000,"message":"Insufficient points"}}`)

	rec := httptest.NewRecorder()
	err := ForwardAutoclaw(rec, &Request{
		Ctx:       t.Context(),
		Client:    http.DefaultClient,
		Provider:  "autoclaw",
		APIKey:    autoclawTestCredential(),
		Body:      []byte(`{"model":"zai_auto","stream":false,"messages":[{"role":"user","content":"hi"}]}`),
		IsStream:  false,
		ModelName: "zai_auto",
	})
	if err == nil {
		t.Fatalf("ForwardAutoclaw error = nil, want the in-band points refusal surfaced as a failure (status=%d body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(err.Error(), "Insufficient points") {
		t.Errorf("error = %v, want it to name the upstream refusal", err)
	}
	if rec.Body.Len() != 0 && rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("a 200 error body was written to the client as a served turn: %s", rec.Body.String())
	}
}

// The string-code spelling ("insufficient_points") is a structured billing
// code: on the streaming lane the pre-output frame must be swallowed and
// reported as the reversible quota failure, so combo fallback rotates to
// the next account instead of serving the refusal as a truncated answer.
func TestAutoclawExecutorStreamInsufficientPointsStringCodeRotates(t *testing.T) {
	autoclawInsufficientPointsServer(t, `{"id":"x","object":"chat.completion.chunk","choices":[],"error":{"code":"insufficient_points","message":"Insufficient points"}}`)

	rec := httptest.NewRecorder()
	err := ForwardAutoclaw(rec, &Request{
		Ctx:       t.Context(),
		Client:    http.DefaultClient,
		Provider:  "autoclaw",
		APIKey:    autoclawTestCredential(),
		Body:      []byte(`{"model":"zai_auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		IsStream:  true,
		ModelName: "zai_auto",
	})
	if !errors.Is(err, proxy.ErrStreamingPreOutputQuota) {
		t.Fatalf("ForwardAutoclaw error = %v, want ErrStreamingPreOutputQuota (body=%q)", err, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Insufficient points") {
		t.Errorf("pre-output quota frame reached the client: %q", rec.Body.String())
	}
}
