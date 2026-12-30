package chat

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"strconv"
	"time"

	"9router/proxy/internal/modelbreaker"
)

var modelBreakerOptions = modelbreaker.Options{}

func modelBreakerAllowed(provider, model string) bool {
	if provider == "" || model == "" {
		// A caller that cannot name its target cannot be gated: charging or
		// refusing an unknown pair would put the request path at the mercy of
		// a caller that forgot to populate the fields.
		return true
	}
	return modelbreaker.BreakerFor(provider, model, modelBreakerOptions).Allow()
}

func modelBreakerRetryAfter(provider, model string) (time.Duration, bool) {
	if provider == "" || model == "" {
		return 0, false
	}
	b := modelbreaker.BreakerFor(provider, model, modelBreakerOptions)
	if b.State() != modelbreaker.StateCooling {
		return 0, false
	}
	return b.RetryAfter(), true
}

func modelBreakerSuccess(provider, model string) {
	if provider == "" || model == "" {
		return
	}
	modelbreaker.BreakerFor(provider, model, modelBreakerOptions).RecordSuccess()
}

func modelBreakerFailure(provider, model string, status int, body []byte) {
	if provider == "" || model == "" {
		return
	}
	if !modelbreaker.CountsTowardBreaker(modelbreaker.Classify(status, body)) {
		return
	}
	modelbreaker.BreakerFor(provider, model, modelBreakerOptions).RecordFailure()
}

var breakerBody = func() []byte {
	b, err := json.Marshal(struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}{
		Error: struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		}{Message: "model is cooling down after repeated failures", Type: "server_error", Code: "model_cooling_down"},
	})
	if err != nil {
		// A struct of three strings cannot fail to marshal; a panic here would
		// be a programming error, and the request path must not crash on it.
		return []byte(`{"error":{"message":"model is cooling down after repeated failures","type":"server_error","code":"model_cooling_down"}}`)
	}
	return b
}()

func modelBreakerUnavailable(retryAfter time.Duration) *upstreamError {
	ra := ""
	if retryAfter > 0 {
		ra = strconv.Itoa(int(retryAfter.Seconds()))
	}
	return &upstreamError{
		StatusCode: http.StatusServiceUnavailable,
		// One literal, not two concatenated halves: a split after `"message":…,`
		// and before `"type":…` produced `""type"` — valid-looking bytes that
		// json.Unmarshal rejects, so a client parsing the 503 envelope saw a
		// decode error instead of the reason. `json.Marshal` of a struct is
		// what keeps that class of bug out of the wire format.
		Body:   breakerBody,
		Header: http.Header{"Retry-After": []string{ra}},
		Local:  true,
	}
}

func isModelBreakerRefusal(ue *upstreamError) bool {
	return ue != nil && ue.Local && ue.StatusCode == http.StatusServiceUnavailable && bytes.Equal(ue.Body, breakerBody)
}
