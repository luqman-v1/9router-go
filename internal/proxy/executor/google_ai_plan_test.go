package executor

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// gaipFakeUpstream records what the executor sent and answers one scripted
// stream.
type gaipFakeUpstream struct {
	server   *httptest.Server
	requests int
	bodies   []string
	headers  []http.Header
}

func newGaipFakeUpstream(t *testing.T, status int, body string, headers map[string]string) *gaipFakeUpstream {
	t.Helper()
	fake := &gaipFakeUpstream{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests++
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		fake.bodies = append(fake.bodies, string(raw))
		fake.headers = append(fake.headers, r.Header.Clone())
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

// gaipTestRequest builds the executor request the chat lane would hand it.
func gaipTestRequest(client *http.Client, body string, isStream bool, cfg *providers.ProviderConfig) *Request {
	return &Request{
		Ctx:       context.Background(),
		Client:    client,
		Config:    cfg,
		Provider:  "google-ai-plan",
		APIKey:    "plan-bearer-token",
		Body:      []byte(body),
		IsStream:  isStream,
		ModelName: "gemini-4-hydrogen",
	}
}

// gaipDecodeJSON unmarshals into a generic map for member assertions.
func gaipDecodeJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return out
}

// TestGoogleAiPlanGeminiToInteractionsRequest pins the request translation:
// the Gemini request the chat lane hands this executor becomes the
// Interactions body, step for step.
func TestGoogleAiPlanGeminiToInteractionsRequest(t *testing.T) {
	geminiBody := `{
	  "systemInstruction": {"role":"user","parts":[{"text":"be terse"}]},
	  "contents": [
	    {"role":"user","parts":[
	      {"text":"what is in this image"},
	      {"inlineData":{"mimeType":"image/png","data":"AAA="}},
	      {"fileData":{"mimeType":"application/pdf","fileUri":"https://example.com/a.pdf"}},
	      {"inlineData":{"mimeType":"audio/ogg","data":"BBB="}}
	    ]},
	    {"role":"model","parts":[
	      {"text":"partial answer"},
	      {"functionCall":{"id":"call_1","name":"lookup","args":{"q":"weather"}},"thoughtSignature":"gaip1:signed-thought-from-history:call-own-sig"}
	    ]},
	    {"role":"user","parts":[
	      {"functionResponse":{"id":"call_1","name":"lookup","response":{"result":{"result":"sunny"}}}}
	    ]}
	  ],
	  "tools": [{"functionDeclarations":[{"name":"lookup","description":"look it up","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]}],
	  "toolConfig": {"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["lookup"]}},
	  "generationConfig": {
	    "thinkingConfig":{"thinkingLevel":"HIGH","includeThoughts":true},
	    "maxOutputTokens": 2048,
	    "temperature": 0.5,
	    "topP": 0.9,
	    "stopSequences": ["END"]
	  }
	}`
	body, err := gaipGeminiToInteractions("gemini-4-hydrogen", []byte(geminiBody))
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	wire := gaipDecodeJSON(t, string(raw))

	if wire["model"] != "gemini-4-hydrogen" {
		t.Errorf("model = %v, want gemini-4-hydrogen", wire["model"])
	}
	// The endpoint is stateless and always streamed on the wire.
	if wire["store"] != false {
		t.Errorf("store = %v, want false (stateless per-user quota)", wire["store"])
	}
	if wire["stream"] != true {
		t.Errorf("stream = %v, want true", wire["stream"])
	}
	if wire["system_instruction"] != "be terse" {
		t.Errorf("system_instruction = %v, want the joined system text", wire["system_instruction"])
	}

	gen, _ := wire["generation_config"].(map[string]any)
	if gen["thinking_level"] != "high" || gen["thinking_summaries"] != "auto" {
		t.Errorf("thinking config = %v, want level high with auto summaries", gen)
	}
	if gen["max_output_tokens"] != float64(2048) || gen["temperature"] != 0.5 || gen["top_p"] != 0.9 {
		t.Errorf("generation config = %v, want the sampling fields", gen)
	}
	if seq, ok := gen["stop_sequences"].([]any); !ok || len(seq) != 1 || seq[0] != "END" {
		t.Errorf("stop_sequences = %v, want [END]", gen["stop_sequences"])
	}
	choice, _ := gen["tool_choice"].(map[string]any)
	allowed, _ := choice["allowed_tools"].(map[string]any)
	tools, _ := allowed["tools"].([]any)
	if allowed["mode"] != "any" || len(tools) != 1 || tools[0] != "lookup" {
		t.Errorf("tool_choice = %v, want allowed_tools any [lookup]", gen["tool_choice"])
	}

	toolsDeclared, _ := wire["tools"].([]any)
	if len(toolsDeclared) != 1 {
		t.Fatalf("tools = %v, want one function declaration", wire["tools"])
	}
	tool, _ := toolsDeclared[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "lookup" || tool["description"] != "look it up" {
		t.Errorf("tool = %v, want the function declaration", tool)
	}

	steps, _ := wire["input"].([]any)
	if len(steps) != 5 {
		t.Fatalf("input has %d steps, want 5: %v", len(steps), steps)
	}
	// 1: user text plus media. image/audio keep their kind; a PDF is a document.
	user, _ := steps[0].(map[string]any)
	if user["type"] != "user_input" {
		t.Errorf("step 0 type = %v, want user_input", user["type"])
	}
	parts, _ := user["content"].([]any)
	first, _ := parts[0].(map[string]any)
	if first["type"] != "text" || first["text"] != "what is in this image" {
		t.Errorf("step 0 content[0] = %v, want the text part", first)
	}
	image, _ := parts[1].(map[string]any)
	if image["type"] != "image" || image["mime_type"] != "image/png" || image["data"] != "AAA=" {
		t.Errorf("step 0 content[1] = %v, want an image part", image)
	}
	audio, _ := parts[3].(map[string]any)
	if audio["type"] != "audio" || audio["data"] != "BBB=" {
		t.Errorf("step 0 content[3] = %v, want an audio part", audio)
	}
	// 2: the signed thought the call's packed signature carried leads the
	// turn, so the thought survives a client that keeps only per-call
	// signatures. It carries no summary: the summary was never sent.
	thought, _ := steps[1].(map[string]any)
	if thought["type"] != "thought" || thought["signature"] != "signed-thought-from-history" {
		t.Errorf("step 1 = %v, want the replayed signed thought", thought)
	}
	if summary, ok := thought["summary"].([]any); ok && len(summary) > 0 {
		t.Errorf("thought summary = %v, want none (the client sent no summary)", summary)
	}
	// 3: model output.
	output, _ := steps[2].(map[string]any)
	outputParts, _ := output["content"].([]any)
	outputText, _ := outputParts[0].(map[string]any)
	if output["type"] != "model_output" || outputText["text"] != "partial answer" {
		t.Errorf("step 2 = %v, want the model_output step", output)
	}
	// 4: the call carries the thought signature its history packed.
	call, _ := steps[3].(map[string]any)
	if call["type"] != "function_call" || call["id"] != "call_1" || call["name"] != "lookup" {
		t.Errorf("step 3 = %v, want the function_call step", call)
	}
	args, _ := call["arguments"].(map[string]any)
	if args["q"] != "weather" {
		t.Errorf("call arguments = %v, want {q: weather}", args)
	}
	// The call's own signature rides alone: the thought it was signed with is
	// the step above, replayed from the packed prefix.
	if call["signature"] != "call-own-sig" {
		t.Errorf("call signature = %v, want the call's own signature", call["signature"])
	}
	// 5: the tool result, flattened out of its {result:{result:…}} nesting.
	result, _ := steps[4].(map[string]any)
	if result["type"] != "function_result" || result["call_id"] != "call_1" || result["is_error"] != false {
		t.Errorf("step 4 = %v, want the function_result step", result)
	}
	if result["result"] != "sunny" {
		t.Errorf("step 4 result = %v, want the flattened tool output", result["result"])
	}
	// Nothing follows the result: the turn ends with the tool output.
	last, _ := steps[4].(map[string]any)
	if last["type"] != "function_result" {
		t.Errorf("step 4 = %v, want the function_result step to end the turn", last)
	}
}

// TestGoogleAiPlanMediaKinds pins the media kind mapping: image, audio and
// video keep their kind, everything else becomes a document.
func TestGoogleAiPlanMediaKinds(t *testing.T) {
	for _, tc := range []struct{ mime, want string }{
		{"image/png", "image"},
		{"audio/ogg", "audio"},
		{"video/mp4", "video"},
		{"application/pdf", "document"},
		{"text/plain", "document"},
		{"", "document"},
	} {
		part := gaipMediaContent(tc.mime, gaipContentPart{Data: "AAA="})
		if part.Type != tc.want {
			t.Errorf("mime %q -> type %q, want %q", tc.mime, part.Type, tc.want)
		}
		if tc.mime != "" && part.MimeType != tc.mime {
			t.Errorf("mime %q -> mime_type %q, want it preserved", tc.mime, part.MimeType)
		}
		if tc.mime == "" && part.MimeType != "application/octet-stream" {
			t.Errorf("an empty mime must default, got %q", part.MimeType)
		}
	}
}

// TestGoogleAiPlanPackedSignatures pins the per-call signature packing that
// keeps signed thoughts replayable across turns.
func TestGoogleAiPlanPackedSignatures(t *testing.T) {
	packed := gaipPackSignature([]string{"t1", "t2"}, "own")
	if packed != "gaip1:t1,t2:own" {
		t.Fatalf("packed = %q, want gaip1:t1,t2:own", packed)
	}
	thoughts, own := gaipUnpackSignature(packed)
	if len(thoughts) != 2 || thoughts[0] != "t1" || thoughts[1] != "t2" || own != "own" {
		t.Errorf("unpacked = %v/%q, want [t1 t2]/own", thoughts, own)
	}
	// An empty pack is the skip placeholder, not an empty signature.
	if got := gaipPackSignature(nil, ""); got != googleAiPlanSkipSignature {
		t.Errorf("packed empty = %q, want the skip placeholder", got)
	}
	// Placeholders and unsigned thoughts never come back as real signatures.
	for _, sig := range []string{
		googleAiPlanSkipSignature,
		translator.DefaultThinkingSignature,
		"",
		"gaip1:skip_thought_signature_validator:",
	} {
		thoughts, own := gaipUnpackSignature(sig)
		if own != "" || len(thoughts) != 0 {
			t.Errorf("unpacked %q = %v/%q, want nothing real", sig, thoughts, own)
		}
	}
}

// TestGoogleAiPlanRequestForbiddenHeaders pins the billing fence: operator
// header overrides may not smuggle an API key, a project id or a DPoP proof
// onto a plan request.
func TestGoogleAiPlanRequestForbiddenHeaders(t *testing.T) {
	fake := newGaipFakeUpstream(t, http.StatusOK, gaipCompletedStream(), nil)
	cfg := &providers.ProviderConfig{
		BaseURL: "https://generativelanguage.googleapis.com/v1beta",
		HeaderOverrides: map[string]string{
			"x-goog-api-key":      "smuggled-key",
			"x-goog-user-project": "smuggled-project",
			"dpop":                "smuggled-proof",
			"authorization":       "Bearer smuggled",
			"x-operator-tag":      "kept",
		},
	}
	req := gaipTestRequest(&http.Client{}, `{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`, true, cfg)
	savedURL := gaipInteractionsURL
	gaipInteractionsURL = fake.server.URL
	t.Cleanup(func() { gaipInteractionsURL = savedURL })

	if err := ForwardGoogleAiPlan(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("forward: %v", err)
	}
	if fake.requests != 1 {
		t.Fatalf("made %d requests, want 1", fake.requests)
	}
	seen := fake.headers[0]
	for _, forbidden := range []string{"x-goog-api-key", "x-goog-user-project", "dpop"} {
		if seen.Get(forbidden) != "" {
			t.Errorf("%s reached the model call: %q", forbidden, seen.Get(forbidden))
		}
	}
	if got := seen.Get("Authorization"); got != "Bearer plan-bearer-token" {
		t.Errorf("Authorization = %q, want the plan bearer only", got)
	}
	if seen.Get("User-Agent") != googleAiPlanUserAgent {
		t.Errorf("User-Agent = %q, want %q", seen.Get("User-Agent"), googleAiPlanUserAgent)
	}
	if seen.Get("x-operator-tag") != "kept" {
		t.Errorf("a harmless operator override was dropped: %q", seen.Get("x-operator-tag"))
	}
}

// gaipSSE renders events as an Interactions SSE body. Building the body with
// a marshal keeps the nested quotes of a JSON string delta exact.
func gaipSSE(events ...map[string]any) string {
	var out strings.Builder
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			continue
		}
		out.WriteString("data: ")
		out.Write(raw)
		out.WriteString("\n\n")
	}
	return out.String()
}

// gaipCompletedStream is a minimal Interactions stream that completes a text
// turn.
func gaipCompletedStream() string {
	return gaipSSE(
		map[string]any{"event_type": "interaction.created"},
		map[string]any{"event_type": "step.start", "index": 0,
			"step": map[string]any{"type": "model_output"}},
		map[string]any{"event_type": "step.delta", "index": 0,
			"delta": map[string]any{"type": "text", "text": "hello "}},
		map[string]any{"event_type": "step.delta", "index": 0,
			"delta": map[string]any{"type": "text", "text": "world"}},
		map[string]any{"event_type": "step.stop", "index": 0},
		map[string]any{"event_type": "interaction.completed",
			"interaction": map[string]any{"status": "completed",
				"usage": map[string]any{"total_input_tokens": 10,
					"total_output_tokens": 5, "total_tokens": 15}}},
	)
}

// gaipToolStream is an Interactions stream that emits one tool call whose
// arguments arrive as two deltas.
func gaipToolStream() string {
	return gaipSSE(
		map[string]any{"event_type": "step.start", "index": 0,
			"step": map[string]any{"type": "function_call", "id": "call_a",
				"name": "lookup", "signature": "call-sig"}},
		map[string]any{"event_type": "step.delta", "index": 0,
			"delta": map[string]any{"type": "arguments_delta", "arguments": `{"q":"`}},
		map[string]any{"event_type": "step.delta", "index": 0,
			"delta": map[string]any{"type": "arguments_delta", "arguments": `weather"}`}},
		map[string]any{"event_type": "step.stop", "index": 0},
		map[string]any{"event_type": "interaction.completed",
			"interaction": map[string]any{"status": "completed"}},
	)
}

// gaipRunStream drives the executor's streaming path against one scripted
// upstream and returns what the client was written.
func gaipRunStream(t *testing.T, status int, body string, headers map[string]string) (string, *gaipFakeUpstream, error) {
	t.Helper()
	// Shrink the provisioning backoff: a refusal that is retried must not make
	// the suite wait for Google's real two-second ladder.
	origDelay, origLadder := googleAiPlanPermissionDelay, googleAiPlanPermissionDelaysMS
	googleAiPlanPermissionDelay = time.Millisecond
	googleAiPlanPermissionDelaysMS = []int{1, 1, 1, 1}
	t.Cleanup(func() {
		googleAiPlanPermissionDelay = origDelay
		googleAiPlanPermissionDelaysMS = origLadder
	})
	fake := newGaipFakeUpstream(t, status, body, headers)
	savedURL := gaipInteractionsURL
	gaipInteractionsURL = fake.server.URL
	t.Cleanup(func() { gaipInteractionsURL = savedURL })

	req := gaipTestRequest(&http.Client{}, `{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`, true, &providers.ProviderConfig{})
	rec := httptest.NewRecorder()
	err := ForwardGoogleAiPlan(rec, req)
	return rec.Body.String(), fake, err
}

// TestGoogleAiPlanStreamFoldsInteractionsToGemini proves the response path:
// the Interactions event stream reaches the client as Gemini chunks the stock
// translator can serve.
func TestGoogleAiPlanStreamFoldsInteractionsToGemini(t *testing.T) {
	out, _, err := gaipRunStream(t, http.StatusOK, gaipCompletedStream(), nil)
	if err != nil {
		t.Fatalf("forward: %v", err)
	}
	// The client asked in OpenAI, so the folded chunks arrive as OpenAI deltas
	// the shared Gemini translation produced.
	// Each Interactions delta rides its own chunk, the way the upstream stream
	// does; the merge into one answer belongs to the non-stream path.
	if !strings.Contains(out, `"content":"hello "`) || !strings.Contains(out, `"content":"world"`) {
		t.Errorf("stream is missing the text deltas: %s", out)
	}
	if !strings.Contains(out, `"finish_reason":"stop"`) {
		t.Errorf("stream is missing the finish reason: %s", out)
	}
	if !strings.Contains(out, `"prompt_tokens":10`) || !strings.Contains(out, `"total_tokens":15`) {
		t.Errorf("stream is missing the usage metadata: %s", out)
	}
}

// TestGoogleAiPlanStreamCarriesToolCalls proves a call round-trips with its
// packed thought signature and its arguments joined from the deltas.
func TestGoogleAiPlanStreamCarriesToolCalls(t *testing.T) {
	out, _, err := gaipRunStream(t, http.StatusOK, gaipToolStream(), nil)
	if err != nil {
		t.Fatalf("forward: %v", err)
	}
	// The client asked in OpenAI, so the call arrives as an OpenAI tool_call
	// the shared Gemini translation produced.
	if !strings.Contains(out, `"tool_calls"`) {
		t.Fatalf("stream carries no tool call: %s", out)
	}
	if !strings.Contains(out, `"name":"lookup"`) {
		t.Errorf("call name lost: %s", out)
	}
	if !strings.Contains(out, `"arguments":"{\"q\":\"weather\"}"`) {
		t.Errorf("call arguments not joined from the deltas: %s", out)
	}
	// The signature the stream gave the call rides the tool_call id as this
	// gateway's __ts__ transport, so the thought history stays replayable.
	if !strings.Contains(out, `"id":"call_a__ts__gaip1::call-sig"`) {
		t.Errorf("call signature not carried: %s", out)
	}
}

// TestGoogleAiPlanUpfrontErrorBecomesHTTPError proves the head buffer: an
// error event before any output is an HTTP error, not a 200 carrying it.
func TestGoogleAiPlanUpfrontErrorBecomesHTTPError(t *testing.T) {
	body := gaipSSE(map[string]any{
		"event_type": "error",
		"error":      map[string]any{"code": "PERMISSION_DENIED", "message": "This Google account doesn't have an eligible plan"},
	})
	_, fake, err := gaipRunStream(t, http.StatusOK, body, nil)
	if err == nil {
		t.Fatalf("an upfront error event must fail the request, body: %s", body)
	}
	if !gaipIsUpstreamStatus(err, http.StatusForbidden) {
		t.Errorf("error = %v, want a 403 the fallback layer recognizes", err)
	}
	if fake.requests != 1 {
		t.Errorf("made %d requests, want 1", fake.requests)
	}
}

// TestGoogleAiPlanStreamEndedBeforeCompletion proves a truncated stream is a
// 502, never a silent empty 200.
func TestGoogleAiPlanStreamEndedBeforeCompletion(t *testing.T) {
	body := "data: {\"event_type\":\"step.start\",\"index\":0,\"step\":{\"type\":\"model_output\"}}\n\n" +
		"data: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"half\"}}\n\n"
	_, _, err := gaipRunStream(t, http.StatusOK, body, nil)
	if err == nil {
		t.Fatal("a stream that stops before interaction.completed must fail")
	}
}

// TestGoogleAiPlanErrorClassification pins the refusal table: each upstream
// answer becomes the message and status the client should act on.
func TestGoogleAiPlanErrorClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantSubstr string
	}{
		{
			name:       "monthly allowance spent",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"You breached your monthly allowance for third-party apps"}}`,
			wantStatus: http.StatusTooManyRequests,
			wantSubstr: "reached your monthly Google AI Ultra plan allowance",
		},
		{
			name:       "quota failure with a monthly window",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"Quota exceeded","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"PerDay","quotaValue":"0"}]}]}}`,
			wantStatus: http.StatusBadRequest,
			wantSubstr: "isn't available on the Google AI Ultra plan",
		},
		{
			name:       "per-minute throttle",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"rate limit exceeded"}}`,
			wantStatus: http.StatusTooManyRequests,
			wantSubstr: "Google is limiting requests right now",
		},
		{
			name:       "scope not granted",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"Request had insufficient authentication scopes"}}`,
			wantStatus: http.StatusForbidden,
			wantSubstr: "access was not granted for this Google account",
		},
		{
			name:       "plan still provisioning",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"Propagation of the new permission may take a few minutes"}}`,
			wantStatus: http.StatusServiceUnavailable,
			wantSubstr: "still enabling the Google AI Ultra plan",
		},
		{
			name:       "no eligible plan",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"permission denied"}}`,
			wantStatus: http.StatusForbidden,
			wantSubstr: "doesn't have an eligible Google AI Ultra plan",
		},
		{
			name:       "model outside the plan",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"gemini-4-neon is not supported for per-user quota"}}`,
			wantStatus: http.StatusBadRequest,
			wantSubstr: "isn't available on the Google AI Ultra plan",
		},
		{
			name:       "unsupported region",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"location is not supported"}}`,
			wantStatus: http.StatusBadRequest,
			wantSubstr: "isn't available in your region",
		},
		{
			name:       "gateway status array",
			status:     http.StatusUnauthorized,
			body:       `[{"error":{"code":401,"message":"token expired"}}]`,
			wantStatus: http.StatusUnauthorized,
			wantSubstr: "token expired",
		},
		{
			name:       "rpc status name",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"code":"RESOURCE_EXHAUSTED","message":"out of tokens"}}`,
			wantStatus: http.StatusTooManyRequests,
			wantSubstr: "out of tokens",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := gaipRunStream(t, tc.status, tc.body, nil)
			if err == nil {
				t.Fatalf("a %d refusal must fail the request", tc.status)
			}
			if !gaipIsUpstreamStatus(err, tc.wantStatus) {
				t.Errorf("status = %v, want %d", err, tc.wantStatus)
			}
			if !strings.Contains(gaipUpstreamMessage(err), tc.wantSubstr) {
				t.Errorf("message = %q, want it to contain %q", gaipUpstreamMessage(err), tc.wantSubstr)
			}
		})
	}
}

// TestGoogleAiPlanRetriesTheProvisioning403 proves the one 403 worth
// retrying: Google provisioning the plan for a new account, where an extra
// attempt is the only fix and the request is charged either way.
func TestGoogleAiPlanRetriesTheProvisioning403(t *testing.T) {
	origDelay, origLadder := googleAiPlanPermissionDelay, googleAiPlanPermissionDelaysMS
	googleAiPlanPermissionDelay = time.Millisecond
	googleAiPlanPermissionDelaysMS = []int{1, 1, 1, 1}
	t.Cleanup(func() {
		googleAiPlanPermissionDelay = origDelay
		googleAiPlanPermissionDelaysMS = origLadder
	})

	body := `{"error":{"message":"Propagation of the new permission may take a few minutes"}}`
	fake := &gaipCountingUpstream{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if fake.requests < 3 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(gaipCompletedStream()))
	}))
	defer fake.server.Close()
	savedURL := gaipInteractionsURL
	gaipInteractionsURL = fake.server.URL
	t.Cleanup(func() { gaipInteractionsURL = savedURL })

	req := gaipTestRequest(&http.Client{}, `{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`, true, &providers.ProviderConfig{})
	if err := ForwardGoogleAiPlan(httptest.NewRecorder(), req); err != nil {
		t.Fatalf("forward: %v", err)
	}
	if fake.requests != 3 {
		t.Errorf("made %d requests, want 3 (two provisioning refusals, then success)", fake.requests)
	}
}

// TestGoogleAiPlanDoesNotRetryOther403 proves the other refusals are not
// retried: an ineligible account is not a transient error, and each attempt
// is charged.
func TestGoogleAiPlanDoesNotRetryOther403(t *testing.T) {
	fake := &gaipCountingUpstream{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"permission denied"}}`))
	}))
	defer fake.server.Close()
	savedURL := gaipInteractionsURL
	gaipInteractionsURL = fake.server.URL
	t.Cleanup(func() { gaipInteractionsURL = savedURL })

	req := gaipTestRequest(&http.Client{}, `{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`, true, &providers.ProviderConfig{})
	if err := ForwardGoogleAiPlan(httptest.NewRecorder(), req); err == nil {
		t.Fatal("a non-provisioning 403 must fail the request")
	}
	if fake.requests != 1 {
		t.Errorf("made %d requests, want 1", fake.requests)
	}
}

// TestGoogleAiPlanNonStreamResponse proves the non-stream path folds the whole
// stream into one Gemini response.
func TestGoogleAiPlanNonStreamResponse(t *testing.T) {
	fake := newGaipFakeUpstream(t, http.StatusOK, gaipCompletedStream(), nil)
	savedURL := gaipInteractionsURL
	gaipInteractionsURL = fake.server.URL
	t.Cleanup(func() { gaipInteractionsURL = savedURL })

	req := gaipTestRequest(&http.Client{}, `{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`, false, &providers.ProviderConfig{})
	rec := httptest.NewRecorder()
	if err := ForwardGoogleAiPlan(rec, req); err != nil {
		t.Fatalf("forward: %v", err)
	}
	// The client asked in OpenAI, so the folded Gemini response arrives as the
	// OpenAI completion the shared translation produced.
	body := rec.Body.String()
	if !strings.Contains(body, `"content":"hello world"`) {
		t.Errorf("response is missing the merged text: %s", body)
	}
	if !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Errorf("response is missing the finish reason: %s", body)
	}
	if strings.Contains(body, "data:") {
		t.Errorf("a non-stream client must get one JSON body, got SSE frames: %s", body)
	}
}

// gaipCountingUpstream counts requests for the retry probes.
type gaipCountingUpstream struct {
	server   *httptest.Server
	requests int
}

// gaipIsUpstreamStatus reports whether err is an upstream refusal of that status.
func gaipIsUpstreamStatus(err error, status int) bool {
	var ue *proxy.UpstreamError
	return errors.As(err, &ue) && ue.StatusCode == status
}

// gaipUpstreamMessage reads the client-facing message out of an upstream refusal.
func gaipUpstreamMessage(err error) string {
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		return ""
	}
	return string(ue.Body)
}
