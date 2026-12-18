package executor

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// zenProbe is a fake upstream that records where the gateway sent a request.
type zenProbe struct {
	server *httptest.Server
	path   string
	auth   string
	body   map[string]any
	raw    string
}

func newZenProbe(t *testing.T, reply func(w http.ResponseWriter)) *zenProbe {
	t.Helper()
	p := &zenProbe{}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.path = r.URL.Path
		p.auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		p.raw = string(raw)
		_ = json.Unmarshal(raw, &p.body)
		if r.Header.Get("x-api-key") != "" {
			p.auth = "x-api-key:" + r.Header.Get("x-api-key")
		}
		reply(w)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func zenConfig(probe *zenProbe) *providers.ProviderConfig {
	return &providers.ProviderConfig{
		BaseURL:    probe.server.URL + "/zen/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		UsageURL:   providers.KnownProviders["opencode-zen"].UsageURL,
		StaticHeaders: map[string]string{
			"x-opencode-client": "desktop",
			"User-Agent":        "opencode/1.19.4",
		},
	}
}

func zenChatReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"zen-ok\"}}]}\n\ndata: [DONE]\n\n"))
}

func zenResponsesReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\"}}\n\n"))
}

func zenMessagesReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"content\":[]}}\n\n"))
}

// A Chat Completions client asking for a chat-lane model must reach
// /chat/completions and see the upstream text.
func TestForwardOpencodeZen_ChatLane(t *testing.T) {
	probe := newZenProbe(t, zenChatReply)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   zenConfig(probe),
		APIKey:   "sk-zen",
		Body:     []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if probe.path != "/zen/v1/chat/completions" {
		t.Errorf("expected chat lane, got %q", probe.path)
	}
	if probe.body["model"] != "deepseek-v4-pro" {
		t.Errorf("expected bare model id, got %v", probe.body["model"])
	}
	if probe.body["stream"] != true {
		t.Errorf("expected stream:true forced, got %v", probe.body["stream"])
	}
	if !strings.Contains(rec.Body.String(), "zen-ok") {
		t.Errorf("served body must carry upstream text, got %q", rec.Body.String())
	}
}

// Muse Spark lives on /responses; a Chat Completions client is translated in.
func TestForwardOpencodeZen_ResponsesLane(t *testing.T) {
	probe := newZenProbe(t, zenResponsesReply)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   zenConfig(probe),
		APIKey:   "sk-zen",
		Body:     []byte(`{"model":"muse-spark-1.3","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if probe.path != "/zen/v1/responses" {
		t.Errorf("expected responses lane, got %q", probe.path)
	}
	if _, ok := probe.body["input"]; !ok {
		t.Errorf("chat client body must be converted to Responses input[], got %v", probe.body)
	}
	if probe.body["store"] != false {
		t.Errorf("expected store:false, got %v", probe.body["store"])
	}
}

// A Claude model is served from /messages with the Claude key header, whatever
// the client's wire format.
func TestForwardOpencodeZen_MessagesLaneFromChatClient(t *testing.T) {
	probe := newZenProbe(t, zenMessagesReply)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   zenConfig(probe),
		APIKey:   "sk-zen",
		Body:     []byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if probe.path != "/zen/v1/messages" {
		t.Errorf("expected messages lane, got %q", probe.path)
	}
	if probe.auth != "x-api-key:sk-zen" {
		t.Errorf("expected raw x-api-key auth, got %q", probe.auth)
	}
	if probe.body["max_tokens"] == nil {
		t.Errorf("OpenAI body must be given max_tokens, got %v", probe.body)
	}
}

// A /v1/messages client keeps its own Claude format on the messages lane.
func TestForwardOpencodeZen_MessagesLaneFromClaudeClient(t *testing.T) {
	probe := newZenProbe(t, zenMessagesReply)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:           context.Background(),
		Client:        probe.server.Client(),
		Config:        zenConfig(probe),
		APIKey:        "sk-zen",
		Body:          []byte(`{"model":"claude-sonnet-4-6","max_tokens":256,"system":"be brief","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream:      true,
		TranslateResp: true,
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if probe.path != "/zen/v1/messages" {
		t.Errorf("expected messages lane, got %q", probe.path)
	}
	if probe.body["system"] != "be brief" {
		t.Errorf("a Claude client body must not be rewritten, got %v", probe.body)
	}
	if _, ok := probe.body["max_tokens"]; !ok {
		t.Errorf("max_tokens must survive on a native Claude body, got %v", probe.body)
	}
}

// A paid zen request must travel with the connection's own key. zenHeaders
// seeds its map from proxy.BuildOpenCodeHeaders, which hardcodes
// "Authorization: Bearer public"; that map becomes cfg.StaticHeaders, and
// proxy.Forward applies StaticHeaders *after* it sets the caller key — so
// leaving the placeholder in overwrote the real credential with the public
// one on every paid request. The free lane keeps the placeholder on purpose:
// the inference gate answers only the public credential.
func TestZenHeaders_AuthorizationPerLane(t *testing.T) {
	tests := []struct {
		name string
		free bool
		want string
	}{
		{name: "paid lane carries the caller key", free: false, want: ""},
		{name: "free lane carries the public credential", free: true, want: "Bearer public"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &providers.ProviderConfig{StaticHeaders: map[string]string{}}
			headers := zenHeaders(cfg, "ses_000000000000ffffffffffffff", true, tt.free)
			if got := headers["Authorization"]; got != tt.want {
				t.Errorf("Authorization = %q, want %q", got, tt.want)
			}
		})
	}
}

// The same contract end to end: a paid chat request reaches the upstream with
// the connection's key, not the public placeholder.
func TestForwardOpencodeZen_PaidChatLaneSendsCallerKey(t *testing.T) {
	probe := newZenProbe(t, zenChatReply)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   zenConfig(probe),
		APIKey:   "sk-zen",
		Body:     []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if probe.auth != "Bearer sk-zen" {
		t.Errorf("upstream Authorization = %q, want the connection key %q", probe.auth, "Bearer sk-zen")
	}
}

// A Responses client on a chat-lane model must not be relayed as if the
// upstream spoke Responses.
func TestForwardOpencodeZen_ChatLaneFromResponsesClient(t *testing.T) {
	probe := newZenProbe(t, zenChatReply)
	rec := httptest.NewRecorder()
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	req := &Request{
		Ctx:      ctx,
		Client:   probe.server.Client(),
		Config:   zenConfig(probe),
		APIKey:   "sk-zen",
		Body:     []byte(`{"model":"deepseek-v4-pro","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"stream":true}`),
		IsStream: true,
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if probe.path != "/zen/v1/chat/completions" {
		t.Errorf("expected chat lane, got %q", probe.path)
	}
	if _, ok := probe.body["input"]; ok {
		t.Errorf("chat lane must receive messages[], not Responses input[]: %v", probe.body)
	}
}

func TestServesMessagesEndpoint_MultiLane(t *testing.T) {
	if !ServesMessagesEndpoint("commandcode-goat", "deepseek/deepseek-v4.1-flash") {
		t.Fatal("commandcode-goat deepseek/deepseek-v4.1-flash should serve /messages")
	}
	if ServesMessagesEndpoint("commandcode-goat", "openai/gpt-6.2-sol") {
		t.Fatal("commandcode-goat openai/gpt-6.2-sol should not serve /messages")
	}
	if ServesMessagesEndpoint("opencode-zen", "deepseek-v4-pro") {
		t.Fatal("curated opencode-zen deepseek-v4-pro should stay chat-only")
	}
}

func TestZenTargetFormat_MultiLaneClaudeClient(t *testing.T) {
	claudeCtx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	if got := zenTargetFormat(claudeCtx, "deepseek-v4-flash-xlarge"); got != providers.FormatClaude {
		t.Fatalf("zenTargetFormat(claude, deepseek-v4-flash-xlarge) = %q, want %q", got, providers.FormatClaude)
	}
	if got := zenTargetFormat(claudeCtx, "deepseek-v4-pro"); got != providers.FormatOpenAI {
		t.Fatalf("zenTargetFormat(claude, deepseek-v4-pro) = %q, want %q", got, providers.FormatOpenAI)
	}
	if got := goTargetFormat(claudeCtx, "deepseek-v4.1-flash"); got != providers.FormatClaude {
		t.Fatalf("goTargetFormat(claude, deepseek-v4.1-flash) = %q, want %q", got, providers.FormatClaude)
	}
}

// Prior-turn reasoning items cannot be validated across rotated accounts.
func TestNormalizeZenResponsesBody_StripsReasoningContinuity(t *testing.T) {
	in := `{"model":"muse-spark-1.3","input":[
		{"type":"reasoning","id":"rs_1","encrypted_content":"blob"},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}],"encrypted_content":"blob"}],
		"reasoning_effort":"max","max_tokens":100,"store":true,"tool_choice":{"type":"function","name":"bash"}}`
	out, err := normalizeZenResponsesBody([]byte(in), "muse-spark-1.3")
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	list, _ := m["input"].([]any)
	if len(list) != 1 {
		t.Fatalf("reasoning item must be dropped, got %d items: %s", len(list), out)
	}
	if _, ok := list[0].(map[string]any)["encrypted_content"]; ok {
		t.Errorf("encrypted_content must be stripped: %s", out)
	}
	if m["max_output_tokens"] == nil || m["max_tokens"] != nil {
		t.Errorf("output cap must move to max_output_tokens: %s", out)
	}
	if m["store"] != false {
		t.Errorf("store must be forced false: %s", out)
	}
	reasoning, _ := m["reasoning"].(map[string]any)
	if reasoning["effort"] != "max" || reasoning["summary"] != "auto" {
		t.Errorf("reasoning_effort must fold into a reasoning object: %s", out)
	}
	if tc, ok := m["tool_choice"]; !ok || tc != "auto" {
		t.Errorf("muse-spark-1.3 must send an explicit auto tool_choice: %s", out)
	}
}

// The strict Responses APIs upstream of this lane reject a top-level
// reasoning_effort, so every effort has to be nested — and "none" has no nested
// form, so it must remove the field rather than send an effort the model would
// happily charge for.
func TestNormalizeZenResponsesBody_ReasoningShapes(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantEff string
		wantSum any
		wantNo  bool
	}{
		{
			name:    "chat effort nests with an auto summary",
			input:   `{"model":"muse-spark-1.3","reasoning_effort":"high"}`,
			wantEff: "high",
			wantSum: "auto",
		},
		{
			name:    "none removes the reasoning field entirely",
			input:   `{"model":"muse-spark-1.3","reasoning_effort":"none"}`,
			wantNo:  true,
			wantSum: nil,
		},
		{
			name:    "none is case and space insensitive",
			input:   `{"model":"muse-spark-1.3","reasoning_effort":" None "}`,
			wantNo:  true,
			wantSum: nil,
		},
		{
			name:    "an existing summary is preserved",
			input:   `{"model":"muse-spark-1.3","reasoning_effort":"low","reasoning":{"summary":"detailed"}}`,
			wantEff: "low",
			wantSum: "detailed",
		},
		{
			name:    "none drops a reasoning object the client had set too",
			input:   `{"model":"muse-spark-1.3","reasoning_effort":"none","reasoning":{"effort":"max","summary":"auto"}}`,
			wantNo:  true,
			wantSum: nil,
		},
		{
			name:    "a request with no effort is left alone",
			input:   `{"model":"muse-spark-1.3"}`,
			wantSum: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := normalizeZenResponsesBody([]byte(tt.input), "muse-spark-1.3")
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if _, ok := m["reasoning_effort"]; ok {
				t.Fatalf("a top-level reasoning_effort must never reach a strict Responses lane: %s", out)
			}
			reasoning, present := m["reasoning"]
			if tt.wantNo {
				if present {
					t.Fatalf("reasoning must be removed for effort none, got %v: %s", reasoning, out)
				}
				return
			}
			if tt.wantEff == "" {
				return
			}
			rm, ok := reasoning.(map[string]any)
			if !ok {
				t.Fatalf("reasoning = %v, want a nested object: %s", reasoning, out)
			}
			if rm["effort"] != tt.wantEff {
				t.Errorf("reasoning.effort = %v, want %q", rm["effort"], tt.wantEff)
			}
			if rm["summary"] != tt.wantSum {
				t.Errorf("reasoning.summary = %v, want %v", rm["summary"], tt.wantSum)
			}
		})
	}
}

// Paid ids stay on the keyed /zen/v1 lane with the v1 identity — including
// big-pickle, which has no live 403 evidence and the lane table carries as
// paid chat, so it must not be swept into the inference gate. The -free suffix
// rule added for #327 must not reach a bare paid id like this one.
func TestForwardOpencodeZen_KeyedLaneStaysOnZenV1(t *testing.T) {
	tests := []struct {
		model string
		want  string
		reply func(w http.ResponseWriter)
	}{
		{"big-pickle", "/zen/v1/chat/completions", zenChatReply},
		{"deepseek-v4-pro", "/zen/v1/chat/completions", zenChatReply},
		{"grok-4.6", "/zen/v1/responses", zenResponsesReply},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			var path, ua, client string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				ua = r.Header.Get("User-Agent")
				client = r.Header.Get("x-opencode-client")
				tt.reply(w)
			}))
			defer srv.Close()
			rec := httptest.NewRecorder()
			req := &Request{
				Ctx:    context.Background(),
				Client: srv.Client(),
				Config: &providers.ProviderConfig{
					BaseURL:    srv.URL + "/zen/v1/chat/completions",
					AuthHeader: "Authorization",
					AuthScheme: "bearer",
					StaticHeaders: map[string]string{
						"x-opencode-client": "desktop",
						"User-Agent":        "opencode/1.19.4",
					},
				},
				APIKey:        "sk-zen",
				Body:          []byte(`{"model":"` + tt.model + `","messages":[{"role":"user","content":"hi"}],"stream":true}`),
				IsStream:      true,
				TranslateResp: false,
			}
			if err := ForwardOpencodeZen(rec, req); err != nil {
				t.Fatalf("ForwardOpencodeZen: %v", err)
			}
			if path != tt.want {
				t.Errorf("model %q reached %q, want the keyed lane %q", tt.model, path, tt.want)
			}
			if ua != proxy.DefaultOpenCodeV1UA {
				t.Errorf("model %q sent User-Agent %q, want the v1 identity %q", tt.model, ua, proxy.DefaultOpenCodeV1UA)
			}
			if client != "desktop" {
				t.Errorf("model %q sent x-opencode-client %q, want desktop", tt.model, client)
			}
		})
	}
}

// Free-tier ids 403 on the keyed lane ("free tier can only be used from within
// OpenCode", probed live), so they travel exactly like free-executor requests:
// inference endpoint, Bearer public, v2 cli identity and fingerprint.
// The shaper must follow the gate the request lands on, not the lane it arrived
// from. A free id is forwarded to the keyless inference gate from every lane,
// and that gate wants the genuine CLI 2.x read/shell definitions; the legacy
// quartet is the /zen/v1 fingerprint and is refused there.
//
// This pins the rule directly rather than through a lane, because no free id is
// served on the messages lane today — the bug this guards (the messages lane
// shaping every request as paid) was therefore invisible to every lane test.
func TestZenShapedBodyFollowsTheDestinationGate(t *testing.T) {
	client := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"Bash","parameters":{"type":"object"}}}]}`)

	t.Run("free id gets the CLI 2.x fingerprint", func(t *testing.T) {
		out, _ := zenShapedBody(client, "deepseek-v4-flash-free", true)
		var payload map[string]any
		if err := json.Unmarshal(out, &payload); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		raw, _ := payload["tools"].([]any)
		names := map[string]bool{}
		for _, tool := range raw {
			if m, ok := tool.(map[string]any); ok {
				if fn, ok := m["function"].(map[string]any); ok {
					if n, ok := fn["name"].(string); ok {
						names[n] = true
					}
				}
			}
		}
		if !names["read"] || !names["shell"] {
			t.Errorf(`a free request must carry the genuine "read" and "shell" fingerprint, got %v`, names)
		}
		if !names["Bash"] {
			t.Errorf("a caller tool must stay declared so the model emits its real name, got %v", names)
		}
		if len(raw) != 13 {
			t.Errorf("a free request must declare the caller tool plus the 12 built-in placeholders, got %d", len(raw))
		}
		system, _ := payload["messages"].([]any)[0].(map[string]any)["content"].(string)
		if !strings.Contains(system, "inert placeholders") {
			t.Errorf("the direct-call note must be in the system text: %s", out)
		}
		if strings.Contains(system, "# Code Mode") {
			t.Errorf("Code Mode section must be stripped: %s", out)
		}
	})

	t.Run("paid id keeps the legacy quartet collapse", func(t *testing.T) {
		out, nameMap := zenShapedBody(client, "deepseek-v4-pro", false)
		if nameMap["bash"] != "Bash" {
			t.Errorf("paid request must collapse Bash -> bash, got map %v", nameMap)
		}
		if !strings.Contains(string(out), `"name":"bash"`) {
			t.Errorf("paid request must declare bash, got %s", out)
		}
	})
}

func TestForwardOpencodeZen_FreeModelTakesInferenceGate(t *testing.T) {
	tests := []struct {
		model string
		want  string
		reply func(w http.ResponseWriter)
	}{
		{"deepseek-v4-flash-free", "/inference/openai/v1/chat/completions", zenChatReply},
		{"muse-spark-1.3-contributor-free", "/inference/openai/v1/responses", zenResponsesReply},
		{"subq-savant-1.4-free", "/inference/openai/v1/responses", zenResponsesReply},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			var path, auth, ua, client string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				auth = r.Header.Get("Authorization")
				ua = r.Header.Get("User-Agent")
				client = r.Header.Get("x-opencode-client")
				tt.reply(w)
			}))
			defer srv.Close()
			rec := httptest.NewRecorder()
			req := &Request{
				Ctx:    context.Background(),
				Client: srv.Client(),
				Config: &providers.ProviderConfig{
					BaseURL:    srv.URL + "/zen/v1/chat/completions",
					AuthHeader: "Authorization",
					AuthScheme: "bearer",
					StaticHeaders: map[string]string{
						"x-opencode-client": "desktop",
						"User-Agent":        "opencode/1.19.4",
					},
				},
				APIKey:        "sk-zen",
				Body:          []byte(`{"model":"` + tt.model + `","messages":[{"role":"user","content":"hi"}],"stream":true}`),
				IsStream:      true,
				TranslateResp: false,
			}
			if err := ForwardOpencodeZen(rec, req); err != nil {
				t.Fatalf("ForwardOpencodeZen: %v", err)
			}
			if path != tt.want {
				t.Errorf("model %q reached %q, want the inference gate %q", tt.model, path, tt.want)
			}
			if auth != "Bearer public" {
				t.Errorf("model %q sent %q, want the public credential the gate expects", tt.model, auth)
			}
			if ua != proxy.DefaultOpenCodeUA {
				t.Errorf("model %q sent User-Agent %q, want the v2 identity %q", tt.model, ua, proxy.DefaultOpenCodeUA)
			}
			if client != "cli" {
				t.Errorf("model %q sent x-opencode-client %q, want cli", tt.model, client)
			}
		})
	}
}

// A free-tier id on the messages lane travels through the same stealth-capable
// forwarder as the other free lanes: the legacy /inference/v1 prefix — the v2
// gate's /inference/openai/v1 surface has no /messages route (404), so only
// the legacy prefix serves this lane — the public credential, the v2 cli
// identity, and the read/shell fingerprint. It used to take the plain
// DoRequest path, which the gate refuses on a direct dial — the request only
// passed when an edge relay made the call.
func TestForwardZenMessages_FreeLaneTakesTheStealthForwarder(t *testing.T) {
	probe := newZenProbe(t, zenMessagesReply)
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      context.Background(),
		Client:   probe.server.Client(),
		Config:   zenConfig(probe),
		APIKey:   "sk-zen",
		Body:     []byte(`{"model":"claude-sonnet-4-6-free","max_tokens":256,"system":"be brief","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream: true,
	}
	if err := forwardZenMessages(rec, req, "claude-sonnet-4-6-free", true, providers.FormatClaude); err != nil {
		t.Fatalf("forwardZenMessages: %v", err)
	}
	if probe.path != "/inference/v1/messages" {
		t.Errorf("expected the legacy inference messages lane, got %q", probe.path)
	}
	if probe.auth != "Bearer public" {
		t.Errorf("expected the public credential, got %q", probe.auth)
	}
	system, _ := probe.body["system"].(string)
	if !strings.HasPrefix(system, "You are an AI agent running in OpenCode, a coding agent harness.") {
		t.Errorf("a native Claude system must gain the harness preamble, got %.80s", system)
	}
	if !strings.Contains(system, "be brief") || !strings.Contains(system, "inert placeholders") {
		t.Errorf("the caller system text and the direct-call note must both survive, got tail %.60s", system[len(system)-60:])
	}
	if strings.Contains(system, "# Code Mode") {
		t.Errorf("Code Mode section must be stripped, got %.80s", system)
	}
	tools, _ := probe.body["tools"].([]any)
	if len(tools) != 12 {
		t.Errorf("the messages lane must declare exactly the 12 built-in placeholders, got %d", len(tools))
	}
	for _, tool := range tools {
		tm, _ := tool.(map[string]any)
		if _, ok := tm["input_schema"]; !ok {
			t.Errorf("claude-shaped tool lost input_schema: %v", tool)
		}
	}
}

// A free-tier id on the Zen chat lane takes the same buffered web loop as the
// free executor: the v2 fingerprint injects builtin websearch, and a call to
// it executes at the gateway instead of leaking to the client.
func TestForwardOpencodeZen_FreeChatBuiltinWebSearchIsExecuted(t *testing.T) {
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, append([]byte(nil), body...))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if len(bodies) == 1 {
			_, _ = w.Write([]byte(chatWebSearchStream()))
			return
		}
		_, _ = w.Write([]byte(chatTextStream("Koko Seto adalah penari")))
	}))
	defer srv.Close()

	searched := ""
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:           context.Background(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/zen/v1/chat/completions", AuthHeader: "Authorization", AuthScheme: "bearer"},
		APIKey:        "sk-zen",
		Body:          []byte(`{"model":"deepseek-v4-flash-free","messages":[{"role":"user","content":"cari di internet siapa koko seto jozjiz"}],"stream":false}`),
		IsStream:      false,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = query
			return "Koko Seto hasil pencarian", nil
		},
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if searched != "koko seto jozjiz" {
		t.Fatalf("executed queries = %q", searched)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(bodies))
	}
	if !strings.Contains(string(bodies[1]), "Koko Seto hasil pencarian") {
		t.Fatalf("round-2 body lacks executed results: %s", bodies[1])
	}
	if !strings.Contains(rec.Body.String(), "Koko Seto adalah penari") {
		t.Fatalf("final answer missing: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("builtin web call leaked to client: %s", rec.Body.String())
	}
}

// A Chat client on a free Responses-lane model gets the buffered loop too:
// the injected builtin executes at the gateway and the final answer is
// converted back to Chat chunks.
func TestForwardOpencodeZen_FreeResponsesBuiltinWebSearchIsExecuted(t *testing.T) {
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, append([]byte(nil), body...))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if len(bodies) == 1 {
			_, _ = w.Write([]byte(responsesWebSearchStream()))
			return
		}
		_, _ = w.Write([]byte(responsesEventStream("Koko Seto adalah penari")))
	}))
	defer srv.Close()

	searched := ""
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:           context.Background(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/zen/v1/chat/completions", AuthHeader: "Authorization", AuthScheme: "bearer"},
		APIKey:        "sk-zen",
		Body:          []byte(`{"model":"muse-spark-1.3-contributor-free","messages":[{"role":"user","content":"cari di internet siapa koko seto jozjiz"}],"stream":false}`),
		IsStream:      false,
		TranslateResp: false,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = query
			return "Koko Seto hasil pencarian", nil
		},
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if searched != "koko seto jozjiz" {
		t.Fatalf("executed queries = %q", searched)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(bodies))
	}
	if !strings.Contains(string(bodies[1]), "Koko Seto hasil pencarian") {
		t.Fatalf("round-2 body lacks executed results: %s", bodies[1])
	}
	if !strings.Contains(rec.Body.String(), "Koko Seto adalah penari") {
		t.Fatalf("final answer missing: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("builtin web call leaked to client: %s", rec.Body.String())
	}
}

func zenMessagesToolUseStream() string {
	return "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6-free","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"websearch","input":{}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"koko seto jozjiz\"}"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
}

func zenMessagesTextStream(text string) string {
	quoted := strings.ReplaceAll(text, `"`, `\"`)
	return "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-sonnet-4-6-free","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + quoted + `"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
}

// A free-tier id on the Zen Messages lane takes the buffered Claude loop: the
// injected builtin websearch executes at the gateway, results return as a
// user text turn, and the final answer is served in Messages format.
func TestForwardOpencodeZen_FreeMessagesBuiltinWebSearchIsExecuted(t *testing.T) {
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, append([]byte(nil), body...))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if len(bodies) == 1 {
			_, _ = w.Write([]byte(zenMessagesToolUseStream()))
			return
		}
		_, _ = w.Write([]byte(zenMessagesTextStream("Koko Seto adalah penari")))
	}))
	defer srv.Close()

	searched := ""
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:           context.Background(),
		Client:        srv.Client(),
		Config:        &providers.ProviderConfig{BaseURL: srv.URL + "/zen/v1/chat/completions", AuthHeader: "Authorization", AuthScheme: "bearer"},
		APIKey:        "sk-zen",
		Body:          []byte(`{"model":"claude-sonnet-4-6-free","max_tokens":256,"system":"be brief","messages":[{"role":"user","content":"cari di internet siapa koko seto jozjiz"}],"stream":true}`),
		IsStream:      true,
		ClaudeClient:  true,
		TranslateResp: true,
		WebSearch: func(_ context.Context, query string) (string, error) {
			searched = query
			return "Koko Seto hasil pencarian", nil
		},
	}
	if err := ForwardOpencodeZen(rec, req); err != nil {
		t.Fatalf("ForwardOpencodeZen: %v", err)
	}
	if searched != "koko seto jozjiz" {
		t.Fatalf("executed queries = %q", searched)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(bodies))
	}
	if !strings.Contains(string(bodies[1]), "Koko Seto hasil pencarian") {
		t.Fatalf("round-2 body lacks executed results: %s", bodies[1])
	}
	if !strings.Contains(rec.Body.String(), "Koko Seto adalah penari") {
		t.Fatalf("final answer missing: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"name":"websearch"`) {
		t.Fatalf("builtin web call leaked to client: %s", rec.Body.String())
	}
}
