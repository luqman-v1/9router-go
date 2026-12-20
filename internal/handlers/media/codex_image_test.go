package media

import (
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// codexImageUpstream is a fake Responses endpoint that records the request it
// received and replies with a canned event stream.
type codexImageUpstream struct {
	server *httptest.Server
	path   string
	body   map[string]any
	calls  int
}

func newCodexImageUpstream(t *testing.T, events string, status int) *codexImageUpstream {
	t.Helper()
	up := &codexImageUpstream{}
	up.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.calls++
		up.path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &up.body)
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"no entitlement"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(events))
	}))
	t.Cleanup(up.server.Close)
	return up
}

// codexImageStream builds the event stream the Responses endpoint emits for a
// generated image, with the usage object supplied by the caller.
func codexImageStream(imageB64, usage string) string {
	return "event: response.created\n" +
		"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n" +
		"event: response.image_generation_call.partial_image\n" +
		"data: {\"partial_image_b64\":\"cG9ydGlhbA==\",\"partial_image_index\":0}\n\n" +
		"event: response.output_item.done\n" +
		fmt.Sprintf("data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"result\":\"%s\"}}\n\n", imageB64) +
		"event: response.completed\n" +
		fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":%s}}\n\n", usage)
}

func overrideCodexProvider(t *testing.T, cfg providers.ProviderConfig) {
	t.Helper()
	orig, existed := providers.KnownProviders["codex"]
	providers.KnownProviders["codex"] = cfg
	t.Cleanup(func() {
		if existed {
			providers.KnownProviders["codex"] = orig
		} else {
			delete(providers.KnownProviders, "codex")
		}
	})
}

// codexUsageHistorySchema is the subset of usageHistory the image lane writes
// to. The shared media test database creates the connection tables by hand and
// never bootstraps the usage schema, so the row this lane is judged on would
// otherwise have nowhere to land.
const codexUsageHistorySchema = `CREATE TABLE usageHistory (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	timestamp TEXT NOT NULL,
	provider TEXT,
	model TEXT,
	connectionId TEXT,
	apiKey TEXT,
	clientKey TEXT,
	endpoint TEXT,
	promptTokens INTEGER DEFAULT 0,
	completionTokens INTEGER DEFAULT 0,
	cost REAL DEFAULT 0,
	status TEXT,
	tokens TEXT,
	meta TEXT
)`

func newCodexImageHandler(t *testing.T) (*MediaHandler, *db.Repo) {
	t.Helper()
	database, cleanup := setupMultimodalTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(codexUsageHistorySchema); err != nil {
		t.Fatalf("create usageHistory: %v", err)
	}

	connData, err := json.Marshal(map[string]any{"apiKey": "sk-codex-TEST"})
	if err != nil {
		t.Fatalf("marshal conn data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-codex-img', 'codex', 'apikey', 'Codex Image Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	repo := db.NewRepo(database)
	return newTestMediaHandler(repo), repo
}

// A Codex image request must reach the Responses endpoint the provider names,
// come back as a base64 image, and land in usageHistory with the exact counters
// the upstream reported — that row is what the dashboard bills from, and before
// this lane every Codex image turn was recorded with zeros.
func TestHandleImages_Codex_RecordsExactUsage(t *testing.T) {
	const usage = `{"input_tokens":120,"output_tokens":45,"total_tokens":165,"input_tokens_details":{"cached_tokens":30},"output_tokens_details":{"reasoning_tokens":12}}`
	up := newCodexImageUpstream(t, codexImageStream("aW1hZ2U=", usage), http.StatusOK)
	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    up.server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, repo := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"codex/gpt-5.6-sol-image","prompt":"a red fox"}`))
	rec := httptest.NewRecorder()

	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if up.path != "/backend-api/codex/responses" {
		t.Errorf("expected the Responses endpoint, got %q", up.path)
	}
	if up.body["model"] != "gpt-5.6-sol" {
		t.Errorf("the -image suffix must be stripped for the wire, got %v", up.body["model"])
	}
	var served map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	data, _ := served["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected one image, got %v", served["data"])
	}
	if got := data[0].(map[string]any)["b64_json"]; got != "aW1hZ2U=" {
		t.Errorf("b64_json = %v, want the generated image", got)
	}

	row := codexUsageRow(t, repo, "gpt-5.6-sol")
	if row.PromptTokens != 120 || row.CompletionTokens != 45 {
		t.Errorf("usage row = %+v, want prompt=120 completion=45", row)
	}
	if !strings.Contains(row.Tokens, `"cached_tokens":30`) {
		t.Errorf("cached tokens must survive into the stored row, got %s", row.Tokens)
	}
	if !strings.Contains(row.Tokens, `"reasoning_tokens":12`) {
		t.Errorf("reasoning tokens must survive into the stored row, got %s", row.Tokens)
	}
}

// A turn the upstream never completed must not produce a zero row: a zero row
// is indistinguishable from a turn that was never billed.
func TestHandleImages_Codex_NoImageIsAnErrorAndRecordsNothing(t *testing.T) {
	stream := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":9,\"output_tokens\":1}}}\n\n"
	up := newCodexImageUpstream(t, stream, http.StatusOK)
	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    up.server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, repo := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"codex/gpt-5.6-sol-image","prompt":"a red fox"}`))
	rec := httptest.NewRecorder()

	handler.HandleImages(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := codexUsageRowOrNil(repo, "gpt-5.6-sol"); got != nil {
		t.Errorf("no usage row may be written when no image came back, got %+v", got)
	}
}

func codexUsageRow(t *testing.T, repo *db.Repo, model string) *db.UsageHistoryRow {
	t.Helper()
	row := codexUsageRowOrNil(repo, model)
	if row == nil {
		t.Fatalf("expected a usage row for %s, found none", model)
	}
	return row
}

func codexUsageRowOrNil(repo *db.Repo, model string) *db.UsageHistoryRow {
	rows, err := repo.GetRecentUsageHistory(50)
	if err != nil {
		return nil
	}
	for i := range rows {
		if rows[i].Model == model {
			return &rows[i]
		}
	}
	return nil
}

func TestCodexImageModels(t *testing.T) {
	tests := []struct {
		name          string
		model         string
		wantClean     string
		wantResponses string
		wantToolModel string
	}{
		{
			name:          "tool model answers with the main model",
			model:         "gpt-image-2.5",
			wantClean:     "gpt-image-2.5",
			wantResponses: codexImagesMainModel,
			wantToolModel: "gpt-image-2.5",
		},
		{
			name:          "suffixed model strips the suffix and carries no tool",
			model:         "gpt-5.6-sol-image",
			wantClean:     "gpt-5.6-sol",
			wantResponses: "gpt-5.6-sol",
		},
		{
			name:          "a bare id is used as-is",
			model:         "gpt-5.6-sol",
			wantClean:     "gpt-5.6-sol",
			wantResponses: "gpt-5.6-sol",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clean, responses, tool := codexImageModels(tt.model)
			if clean != tt.wantClean || responses != tt.wantResponses || tool != tt.wantToolModel {
				t.Errorf("got (%q, %q, %q), want (%q, %q, %q)", clean, responses, tool, tt.wantClean, tt.wantResponses, tt.wantToolModel)
			}
		})
	}
}

func TestCodexImageDataURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "blank is dropped", input: "  ", want: ""},
		{name: "data url passes through", input: "data:image/webp;base64,AAA", want: "data:image/webp;base64,AAA"},
		{name: "https url passes through", input: "https://cdn.example/a.png", want: "https://cdn.example/a.png"},
		{name: "http url passes through", input: "http://cdn.example/a.png", want: "http://cdn.example/a.png"},
		{name: "bare base64 is wrapped", input: "AAA", want: "data:image/png;base64,AAA"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codexImageDataURL(tt.input); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// The usage counters decide what the dashboard bills, so a malformed or
// negative figure must discard the whole object rather than record half of it.
func TestNormalizeCodexImageUsage(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantNil    bool
		wantPrompt int
		wantTotal  int
		wantCached *int
		wantReason *int
	}{
		{
			name:       "responses style counters",
			input:      `{"input_tokens":10,"output_tokens":5}`,
			wantPrompt: 10,
			wantTotal:  15,
		},
		{
			name:       "chat style counters",
			input:      `{"prompt_tokens":7,"completion_tokens":3}`,
			wantPrompt: 7,
			wantTotal:  10,
		},
		{
			name:       "explicit total is honoured",
			input:      `{"input_tokens":10,"output_tokens":5,"total_tokens":99}`,
			wantPrompt: 10,
			wantTotal:  99,
		},
		{
			name:       "cached and reasoning details are carried",
			input:      `{"input_tokens":10,"output_tokens":5,"input_tokens_details":{"cached_tokens":4},"output_tokens_details":{"reasoning_tokens":2}}`,
			wantPrompt: 10,
			wantTotal:  15,
			wantCached: new(4),
			wantReason: new(2),
		},
		{name: "missing input", input: `{"output_tokens":5}`, wantNil: true},
		{name: "missing output", input: `{"input_tokens":5}`, wantNil: true},
		{name: "negative input", input: `{"input_tokens":-1,"output_tokens":5}`, wantNil: true},
		{name: "fractional output", input: `{"input_tokens":1,"output_tokens":1.5}`, wantNil: true},
		{name: "not an object", input: `"nope"`, wantNil: true},
		{
			name:       "unusable cached detail is dropped, not invented",
			input:      `{"input_tokens":10,"output_tokens":5,"input_tokens_details":{"cached_tokens":-2}}`,
			wantPrompt: 10,
			wantTotal:  15,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw any
			if err := json.Unmarshal([]byte(tt.input), &raw); err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			got := normalizeCodexImageUsage(raw)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("expected the usage to be discarded, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("expected a usage object, got nil")
			}
			if got.PromptTokens != tt.wantPrompt || got.TotalTokens != tt.wantTotal {
				t.Errorf("usage = %+v, want prompt=%d total=%d", got, tt.wantPrompt, tt.wantTotal)
			}
			assertOptionalToken(t, "cached", got.CachedTokens, tt.wantCached)
			assertOptionalToken(t, "reasoning", got.ReasoningTokens, tt.wantReason)
		})
	}
}

func assertOptionalToken(t *testing.T, name string, got, want *int) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s tokens = %d, want them absent", name, *got)
	case want != nil && got == nil:
		t.Errorf("%s tokens absent, want %d", name, *want)
	case want != nil && *got != *want:
		t.Errorf("%s tokens = %d, want %d", name, *got, *want)
	}
}

func TestParseCodexImageStream(t *testing.T) {
	t.Run("usage nested under response", func(t *testing.T) {
		stream := codexImageStream("aW1hZ2U=", `{"input_tokens":8,"output_tokens":2}`)
		image, usage, _ := parseCodexImageStream(strings.NewReader(stream))
		if image != "aW1hZ2U=" {
			t.Errorf("image = %q, want aW1hZ2U=", image)
		}
		if usage == nil || usage.PromptTokens != 8 || usage.TotalTokens != 10 {
			t.Errorf("usage = %+v, want prompt=8 total=10", usage)
		}
	})

	t.Run("usage at the top level and response.done", func(t *testing.T) {
		stream := "event: response.output_item.done\n" +
			`data: {"item":{"type":"image_generation_call","result":"aW1n"}}` + "\n\n" +
			"event: response.done\n" +
			`data: {"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}` + "\n\n"
		image, usage, _ := parseCodexImageStream(strings.NewReader(stream))
		if image != "aW1n" {
			t.Errorf("image = %q, want aW1n", image)
		}
		if usage == nil || usage.PromptTokens != 3 || usage.TotalTokens != 7 {
			t.Errorf("usage = %+v, want prompt=3 total=7", usage)
		}
	})

	t.Run("no usage reported", func(t *testing.T) {
		stream := "event: response.output_item.done\n" +
			`data: {"item":{"type":"image_generation_call","result":"aW1n"}}` + "\n\n"
		_, usage, _ := parseCodexImageStream(strings.NewReader(stream))
		if usage != nil {
			t.Errorf("usage = %+v, want none", usage)
		}
	})

	t.Run("no image reported", func(t *testing.T) {
		stream := "event: response.completed\n" +
			`data: {"response":{"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
		image, _, _ := parseCodexImageStream(strings.NewReader(stream))
		if image != "" {
			t.Errorf("image = %q, want none so the caller errors", image)
		}
	})

	t.Run("a later image wins over an earlier one", func(t *testing.T) {
		stream := "event: response.output_item.done\n" +
			`data: {"item":{"type":"image_generation_call","result":"first"}}` + "\n\n" +
			"event: response.output_item.done\n" +
			`data: {"item":{"type":"image_generation_call","result":"second"}}` + "\n\n"
		image, _, _ := parseCodexImageStream(strings.NewReader(stream))
		if image != "second" {
			t.Errorf("image = %q, want the final one", image)
		}
	})
}

// A failed Responses turn carries the real upstream error in the SSE stream.
// The parser must surface it so the caller reports it instead of the generic
// "may not be entitled" message, no matter which envelope the error sits in.
// Shapes mirror extractStreamError in decolua/9router@a6d3cdbf7.
func TestParseCodexImageStream_SurfacesError(t *testing.T) {
	tests := []struct {
		name    string
		stream  string
		wantMsg string
	}{
		{
			name: "response.failed with response.error.message",
			stream: "event: response.failed\n" +
				`data: {"type":"response.failed","response":{"error":{"message":"Complexity 'medium' is not supported for this image model"}}}` + "\n\n",
			wantMsg: "Complexity 'medium' is not supported for this image model",
		},
		{
			name: "error event with top-level error object",
			stream: "event: error\n" +
				`data: {"error":{"message":"account is not entitled"}}` + "\n\n",
			wantMsg: "account is not entitled",
		},
		{
			name: "response.failed with item.error.message",
			stream: "event: response.failed\n" +
				`data: {"item":{"error":{"message":"quota exceeded"}}}` + "\n\n",
			wantMsg: "quota exceeded",
		},
		{
			name: "response.failed with response.status_details.error.message",
			stream: "event: response.failed\n" +
				`data: {"type":"response.failed","response":{"status_details":{"error":{"message":"rate limit hit for image generation"}}}}` + "\n\n",
			wantMsg: "rate limit hit for image generation",
		},
		{
			name: "error event with top-level message field",
			stream: "event: error\n" +
				`data: {"message":"the upstream rejected this request"}` + "\n\n",
			wantMsg: "the upstream rejected this request",
		},
		{
			name: "error event with bare string payload",
			stream: "event: error\n" +
				`data: "upstream exploded"` + "\n\n",
			wantMsg: "upstream exploded",
		},
		{
			name:    "response.failed without a message falls back",
			stream:  "event: response.failed\ndata: {\"type\":\"response.failed\"}\n\n",
			wantMsg: "image generation failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, streamErr := parseCodexImageStream(strings.NewReader(tt.stream))
			if streamErr != tt.wantMsg {
				t.Errorf("streamErr = %q, want %q", streamErr, tt.wantMsg)
			}
		})
	}
}

// The tool id has to ride the tool definition, and the caller has to be pinned
// to it, or the Responses call answers with text instead of an image.
func TestCodexImageBody_ToolModelPinsTheImageTool(t *testing.T) {
	req := &codexImageRequest{Prompt: "a red fox", Size: "1024x1024", Quality: "high"}
	_, responsesModel, toolModel := codexImageModels("gpt-image-2.5")
	body, err := codexImageBody(req, responsesModel, toolModel)
	if err != nil {
		t.Fatalf("build body: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("parse body: %v", err)
	}
	tools, _ := payload["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected one tool, got %v", payload["tools"])
	}
	tool := tools[0].(map[string]any)
	if tool["type"] != "image_generation" || tool["model"] != "gpt-image-2.5" || tool["action"] != "generate" {
		t.Errorf("tool = %v, want the image_generation tool pinned to the gpt-image model", tool)
	}
	if tool["size"] != "1024x1024" || tool["quality"] != "high" {
		t.Errorf("size/quality must ride the tool: %v", tool)
	}
	choice, _ := payload["tool_choice"].(map[string]any)
	if choice["type"] != "image_generation" {
		t.Errorf("tool_choice = %v, want the image_generation tool pinned", payload["tool_choice"])
	}
	if payload["stream"] != true || payload["store"] != false {
		t.Errorf("a Responses image call must stream and not store: %v", payload)
	}
	// Upstream Codex rejects reasoning.effort for image models with HTTP 400
	// "Complexity 'medium' is not supported for this image model", so the tool
	// path must never attach a reasoning object.
	if _, present := payload["reasoning"]; present {
		t.Errorf("the image tool path must not send a reasoning object: %v", payload["reasoning"])
	}
}

func TestCodexImageBody_GPTImage26Models(t *testing.T) {
	for _, model := range []string{"gpt-image-2.6-flare", "gpt-image-2.6-sunburst"} {
		t.Run(model, func(t *testing.T) {
			cleanModel, respModel, toolModel := codexImageModels(model)
			if cleanModel != model {
				t.Fatalf("cleanModel = %s, want %s", cleanModel, model)
			}
			if respModel != codexImagesMainModel {
				t.Errorf("respModel = %s, want %s", respModel, codexImagesMainModel)
			}
			if toolModel != model {
				t.Errorf("toolModel = %s, want %s", toolModel, model)
			}
			req := &codexImageRequest{Prompt: "sunset", Size: "1024x1024"}
			body, err := codexImageBody(req, respModel, toolModel)
			if err != nil {
				t.Fatalf("build body: %v", err)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			tools, _ := payload["tools"].([]any)
			tool := tools[0].(map[string]any)
			if tool["model"] != model {
				t.Errorf("tool[model] = %v, want %s", tool["model"], model)
			}
		})
	}
}

// A reference image turns a generate into an edit, and each reference is
// bracketed by a marker so the model can tell them apart.
func TestCodexImageBody_ReferencesBecomeEditWithMarkers(t *testing.T) {
	req := &codexImageRequest{
		Prompt: "make it blue",
		Images: []string{"AAA", "https://cdn.example/b.png"},
	}
	_, responsesModel, toolModel := codexImageModels("gpt-image-2.5")
	body, err := codexImageBody(req, responsesModel, toolModel)
	if err != nil {
		t.Fatalf("build body: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("parse body: %v", err)
	}
	tool := payload["tools"].([]any)[0].(map[string]any)
	if tool["action"] != "edit" {
		t.Errorf("action = %v, want edit when a reference is present", tool["action"])
	}
	input := payload["input"].([]any)[0].(map[string]any)
	content := input["content"].([]any)
	if len(content) != 7 {
		t.Fatalf("expected 2 bracketed references plus the prompt, got %d parts", len(content))
	}
	if text := content[0].(map[string]any)["text"]; text != "<image name=image1>" {
		t.Errorf("first marker = %v", text)
	}
	second := content[4].(map[string]any)
	if second["image_url"] != "https://cdn.example/b.png" {
		t.Errorf("a remote reference must pass through unchanged, got %v", second["image_url"])
	}
	if detail := second["detail"]; detail != codexImageRefDetail {
		t.Errorf("detail = %v, want %q", detail, codexImageRefDetail)
	}
}

// Without a tool model the request must not pin a tool, and must not send the
// reasoning object the tool path needs.
func TestCodexImageBody_SuffixedModelCarriesNoTool(t *testing.T) {
	req := &codexImageRequest{Prompt: "a red fox"}
	_, responsesModel, toolModel := codexImageModels("gpt-5.6-sol-image")
	body, err := codexImageBody(req, responsesModel, toolModel)
	if err != nil {
		t.Fatalf("build body: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("parse body: %v", err)
	}
	if payload["tool_choice"] != "auto" {
		t.Errorf("tool_choice = %v, want auto", payload["tool_choice"])
	}
	if _, present := payload["reasoning"]; present {
		t.Errorf("no tool model means no reasoning object: %v", payload)
	}
}

func TestIsCodexGpt6SolUnsupported(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{
			name: "exact ChatGPT rejection message",
			body: `400 The 'gpt-6-sol' model is not supported when using Codex with a ChatGPT account.`,
			want: true,
		},
		{
			name: "json wrapped rejection message",
			body: `{"error":{"message":"The 'gpt-6-sol' model is not supported when using Codex with a ChatGPT account.","type":"invalid_request_error","code":"model_not_supported"}}`,
			want: true,
		},
		{
			name: "short not supported message",
			body: `{"error":{"message":"The 'gpt-6-sol' model is not supported"}}`,
			want: true,
		},
		{
			name: "unsupported wording variant",
			body: `{"error":{"message":"Model 'gpt-6-sol' is unsupported for this account"}}`,
			want: true,
		},
		{
			name: "other model unsupported",
			body: `{"error":{"message":"The 'gpt-5.6-terra' model is not supported when using Codex with a ChatGPT account."}}`,
			want: false,
		},
		{
			name: "rate limit error for gpt-6-sol",
			body: `{"error":{"message":"Rate limit exceeded for model gpt-6-sol"}}`,
			want: false,
		},
		{
			name: "missing tools parameter error",
			body: `{"error":{"message":"Tool choice 'image_generation' must be specified with 'tools' parameter"}}`,
			want: false,
		},
		{
			name: "invalid size error",
			body: `{"error":{"message":"Invalid size parameter"}}`,
			want: false,
		},
		{
			name: "empty error body",
			body: ``,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isCodexGpt6SolUnsupported([]byte(tt.body))
			if got != tt.want {
				t.Errorf("isCodexGpt6SolUnsupported(%q) = %v, want %v", tt.body, got, tt.want)
			}
		})
	}
}

func TestHandleImages_Codex_Gpt6SolFallback(t *testing.T) {
	const usage = `{"input_tokens":100,"output_tokens":50,"total_tokens":150}`
	validStream := codexImageStream("ZmFsbGJhY2tfaW1hZ2U=", usage)

	tests := []struct {
		name              string
		requestModel      string
		firstStatus       int
		firstBody         string
		secondStatus      int
		secondBody        string
		wantStatusCode    int
		wantCalls         int
		wantModels        []string
		wantImageReturned bool
	}{
		{
			name:              "gpt-6-sol unsupported 400 retries with gpt-5.6-terra and succeeds",
			requestModel:      "codex/gpt-image-2.5",
			firstStatus:       http.StatusBadRequest,
			firstBody:         `{"error":{"message":"The 'gpt-6-sol' model is not supported when using Codex with a ChatGPT account."}}`,
			secondStatus:      http.StatusOK,
			secondBody:        validStream,
			wantStatusCode:    http.StatusOK,
			wantCalls:         2,
			wantModels:        []string{"gpt-6-sol", "gpt-5.6-terra"},
			wantImageReturned: true,
		},
		{
			name:              "explicit gpt-6-sol-image unsupported 400 retries with gpt-5.6-terra and succeeds",
			requestModel:      "codex/gpt-6-sol-image",
			firstStatus:       http.StatusBadRequest,
			firstBody:         `The 'gpt-6-sol' model is not supported when using Codex with a ChatGPT account.`,
			secondStatus:      http.StatusOK,
			secondBody:        validStream,
			wantStatusCode:    http.StatusOK,
			wantCalls:         2,
			wantModels:        []string{"gpt-6-sol", "gpt-5.6-terra"},
			wantImageReturned: true,
		},
		{
			name:              "other 400 error does not trigger fallback",
			requestModel:      "codex/gpt-image-2.5",
			firstStatus:       http.StatusBadRequest,
			firstBody:         `{"error":{"message":"Invalid parameter: size must be square"}}`,
			wantStatusCode:    http.StatusBadGateway,
			wantCalls:         1,
			wantModels:        []string{"gpt-6-sol"},
			wantImageReturned: false,
		},
		{
			name:              "400 tools error does not trigger fallback",
			requestModel:      "codex/gpt-image-2.5",
			firstStatus:       http.StatusBadRequest,
			firstBody:         `{"error":{"message":"Tool choice 'image_generation' must be specified with 'tools' parameter"}}`,
			wantStatusCode:    http.StatusBadGateway,
			wantCalls:         1,
			wantModels:        []string{"gpt-6-sol"},
			wantImageReturned: false,
		},
		{
			name:              "500 error does not trigger fallback",
			requestModel:      "codex/gpt-image-2.5",
			firstStatus:       http.StatusInternalServerError,
			firstBody:         `{"error":{"message":"The 'gpt-6-sol' model is not supported"}}`,
			wantStatusCode:    http.StatusBadGateway,
			wantCalls:         1,
			wantModels:        []string{"gpt-6-sol"},
			wantImageReturned: false,
		},
		{
			name:              "gpt-6-sol unsupported 400 retries with gpt-5.6-terra but second attempt also fails",
			requestModel:      "codex/gpt-image-2.5",
			firstStatus:       http.StatusBadRequest,
			firstBody:         `{"error":{"message":"The 'gpt-6-sol' model is not supported when using Codex with a ChatGPT account."}}`,
			secondStatus:      http.StatusBadRequest,
			secondBody:        `{"error":{"message":"The 'gpt-5.6-terra' model is not supported"}}`,
			wantStatusCode:    http.StatusBadGateway,
			wantCalls:         2,
			wantModels:        []string{"gpt-6-sol", "gpt-5.6-terra"},
			wantImageReturned: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var recordedModels []string
			var calls int

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				raw, _ := io.ReadAll(r.Body)
				var reqMap map[string]any
				_ = json.Unmarshal(raw, &reqMap)
				if m, ok := reqMap["model"].(string); ok {
					recordedModels = append(recordedModels, m)
				}

				if calls == 1 {
					w.WriteHeader(tt.firstStatus)
					if tt.firstStatus == http.StatusOK {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					_, _ = w.Write([]byte(tt.firstBody))
					return
				}

				w.WriteHeader(tt.secondStatus)
				if tt.secondStatus == http.StatusOK {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = w.Write([]byte(tt.secondBody))
			}))
			defer server.Close()

			overrideCodexProvider(t, providers.ProviderConfig{
				BaseURL:    server.URL + "/backend-api/codex/responses",
				AuthHeader: "Authorization",
				AuthScheme: "bearer",
			})

			handler, _ := newCodexImageHandler(t)
			reqBody := fmt.Sprintf(`{"model":%q,"prompt":"a sunset over mountains"}`, tt.requestModel)
			req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(reqBody))
			rec := httptest.NewRecorder()

			handler.HandleImages(rec, req)

			if rec.Code != tt.wantStatusCode {
				t.Errorf("status code = %d, want %d; body: %s", rec.Code, tt.wantStatusCode, rec.Body.String())
			}
			if calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tt.wantCalls)
			}
			if len(recordedModels) != len(tt.wantModels) {
				t.Fatalf("recorded models = %v, want %v", recordedModels, tt.wantModels)
			}
			for i, wantM := range tt.wantModels {
				if recordedModels[i] != wantM {
					t.Errorf("call %d model = %q, want %q", i+1, recordedModels[i], wantM)
				}
			}
			if tt.wantImageReturned {
				var resp map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("parse response: %v", err)
				}
				data, _ := resp["data"].([]any)
				if len(data) == 0 {
					t.Fatal("expected image data in response, got none")
				}
				b64, _ := data[0].(map[string]any)["b64_json"].(string)
				if b64 != "ZmFsbGJhY2tfaW1hZ2U=" {
					t.Errorf("image b64 = %q, want ZmFsbGJhY2tfaW1hZ2U=", b64)
				}
			}
		})
	}
}

// A reference-image request for a GPT Image model must reach the native Images
// edits endpoint with Codex CLI's ImageEditRequest body, not the Responses
// image_generation tool, which rejects every GPT Image edit with "Complexity
// 'medium' is not supported for this image model".
func TestHandleImages_Codex_NativeEditRoutesToImagesEdits(t *testing.T) {
	const image = `{"created":123,"data":[{"b64_json":"ZWRpdGVk"}]}`
	var gotPath, gotAccept string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAccept = r.Header.Get("Accept")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(image))
	}))
	defer server.Close()

	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, _ := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(
		`{"model":"codex/gpt-image-2.5","prompt":"make it blue","image":"data:image/png;base64,cmVm"}`))
	rec := httptest.NewRecorder()

	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/backend-api/codex/images/edits" {
		t.Errorf("path = %q, want /backend-api/codex/images/edits", gotPath)
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q, want application/json", gotAccept)
	}
	if gotBody["model"] != "gpt-image-2.5" {
		t.Errorf("model = %v, want the image-model id", gotBody["model"])
	}
	if gotBody["size"] != "auto" || gotBody["n"] != float64(1) ||
		gotBody["quality"] != "auto" || gotBody["background"] != "auto" {
		t.Errorf("body = %v, want native edit defaults (n=1 size=auto quality=auto background=auto)", gotBody)
	}
	images, _ := gotBody["images"].([]any)
	if len(images) != 1 {
		t.Fatalf("images = %v, want one entry", gotBody["images"])
	}
	if entry, _ := images[0].(map[string]any); entry["image_url"] != "data:image/png;base64,cmVm" {
		t.Errorf("images[0] = %v, want image_url data:image/png;base64,cmVm", images[0])
	}
	if _, present := gotBody["tools"]; present {
		t.Errorf("a native edit must not carry Responses tools: %v", gotBody)
	}
	var served map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if data, _ := served["data"].([]any); len(data) != 1 || data[0].(map[string]any)["b64_json"] != "ZWRpdGVk" {
		t.Errorf("data = %v, want the native image", served["data"])
	}
}

// Several reference images all travel to images/edits, in order, each wrapped
// as {image_url}.
func TestHandleImages_Codex_NativeEditMultipleImages(t *testing.T) {
	const image = `{"created":123,"data":[{"b64_json":"ZWRpdGVk"}]}`
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(image))
	}))
	defer server.Close()

	overrideCodexProvider(t, providers.ProviderConfig{
		BaseURL:    server.URL + "/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	})
	handler, _ := newCodexImageHandler(t)

	req := httptest.NewRequest("POST", "/v1/images/edits", strings.NewReader(
		`{"model":"codex/gpt-image-2.5","prompt":"combine","image":"data:image/png;base64,cmVm","images":["Zm9v"]}`))
	rec := httptest.NewRecorder()

	handler.HandleImageEdits(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	images, _ := gotBody["images"].([]any)
	if len(images) != 2 {
		t.Fatalf("images = %v, want two entries", gotBody["images"])
	}
	got := []string{}
	for _, it := range images {
		m, _ := it.(map[string]any)
		got = append(got, m["image_url"].(string))
	}
	want := []string{"data:image/png;base64,Zm9v", "data:image/png;base64,cmVm"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("images = %v, want %v (images[] first, then the single image field)", got, want)
		}
	}
}

// A reference image outside the native output scope (n, size, webp, jpeg,
// compression, background, quality) keeps the Responses path so its output
// controls are still honoured.
func TestHandleImages_Codex_ReferenceImageOutsideNativeScopeStaysOnResponses(t *testing.T) {
	controls := []struct {
		name string
		body string
	}{
		{name: "n greater than one", body: `,"n":2`},
		{name: "fixed size", body: `,"size":"1024x1024"`},
		{name: "webp output", body: `,"output_format":"webp"`},
		{name: "jpeg output", body: `,"output_format":"jpeg"`},
		{name: "output compression", body: `,"output_compression":80`},
		{name: "transparent background", body: `,"background":"transparent"`},
		{name: "xhigh quality", body: `,"quality":"xhigh"`},
	}
	for _, tt := range controls {
		t.Run(tt.name, func(t *testing.T) {
			up := newCodexImageUpstream(t, codexImageStream("aXNSZWN0", `{"input_tokens":8,"output_tokens":2}`), http.StatusOK)
			overrideCodexProvider(t, providers.ProviderConfig{
				BaseURL:    up.server.URL + "/backend-api/codex/responses",
				AuthHeader: "Authorization",
				AuthScheme: "bearer",
			})
			handler, _ := newCodexImageHandler(t)

			req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(
				`{"model":"codex/gpt-image-2.5","prompt":"edit","image":"data:image/png;base64,cmVm"`+tt.body+`}`))
			rec := httptest.NewRecorder()

			handler.HandleImages(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if up.path != "/backend-api/codex/responses" {
				t.Errorf("path = %q, want the Responses endpoint", up.path)
			}
			if _, present := up.body["tools"]; !present {
				t.Errorf("a Responses request must carry the image_generation tool: %v", up.body)
			}
			input, _ := up.body["input"].([]any)
			content, _ := input[0].(map[string]any)["content"].([]any)
			found := false
			for _, part := range content {
				if m, _ := part.(map[string]any); m["type"] == "input_image" {
					found = true
				}
			}
			if !found {
				t.Errorf("the reference image must reach the Responses input: %v", up.body["input"])
			}
		})
	}
}

// The shared scope predicate itself: a GPT Image model with a reference image
// and default output controls is native; anything else stays on Responses.
func TestCodexUseNativeEdit(t *testing.T) {
	tests := []struct {
		name  string
		model string
		req   *codexImageRequest
		want  bool
	}{
		{
			name:  "gpt image tool model with a reference is native",
			model: "gpt-image-2.5",
			req:   &codexImageRequest{Prompt: "edit", Image: "data:image/png;base64,cmVm"},
			want:  true,
		},
		{
			name:  "suffixed virtual model never goes native",
			model: "gpt-5.6-sol-image",
			req:   &codexImageRequest{Prompt: "edit", Image: "data:image/png;base64,cmVm"},
			want:  false,
		},
		{
			name:  "gpt image tool model without a reference is not an edit",
			model: "gpt-image-2.5",
			req:   &codexImageRequest{Prompt: "generate"},
			want:  false,
		},
		{
			name:  "explicit size leaves the native scope",
			model: "gpt-image-2.5",
			req:   &codexImageRequest{Prompt: "edit", Images: []string{"data:image/png;base64,cmVm"}, Size: "1024x1024"},
			want:  false,
		},
		{
			name:  "n greater than one leaves the native scope",
			model: "gpt-image-2.5",
			req:   &codexImageRequest{Prompt: "edit", Images: []string{"data:image/png;base64,cmVm"}, N: 2},
			want:  false,
		},
		{
			name:  "webp leaves the native scope",
			model: "gpt-image-2.5",
			req:   &codexImageRequest{Prompt: "edit", Images: []string{"data:image/png;base64,cmVm"}, OutputFormat: "webp"},
			want:  false,
		},
		{
			name:  "auto size and png stay native",
			model: "gpt-image-2.5",
			req:   &codexImageRequest{Prompt: "edit", Images: []string{"data:image/png;base64,cmVm"}, Size: "auto", OutputFormat: "PNG"},
			want:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codexUseNativeEdit(tt.model, tt.req); got != tt.want {
				t.Errorf("codexUseNativeEdit(%q, %+v) = %v, want %v", tt.model, tt.req, got, tt.want)
			}
		})
	}
}

// The native edit body carries exactly Codex CLI's ImageEditRequest shape.
func TestCodexNativeEditBody(t *testing.T) {
	req := &codexImageRequest{
		Prompt: "make it blue",
		Images: []string{"data:image/png;base64,cmVm", "https://cdn.example/b.png"},
	}
	body, err := codexNativeEditBody("gpt-image-2.5", req)
	if err != nil {
		t.Fatalf("build native edit body: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("parse body: %v", err)
	}
	if payload["model"] != "gpt-image-2.5" || payload["prompt"] != "make it blue" {
		t.Errorf("model/prompt = %v/%v", payload["model"], payload["prompt"])
	}
	if payload["n"] != float64(1) || payload["size"] != "auto" {
		t.Errorf("n/size = %v/%v, want 1/auto", payload["n"], payload["size"])
	}
	if payload["quality"] != "auto" || payload["background"] != "auto" {
		t.Errorf("quality/background = %v/%v, want auto/auto", payload["quality"], payload["background"])
	}
	images, _ := payload["images"].([]any)
	if len(images) != 2 {
		t.Fatalf("images = %v, want two", payload["images"])
	}
	if m, _ := images[0].(map[string]any); m["image_url"] != "data:image/png;base64,cmVm" {
		t.Errorf("images[0] = %v", images[0])
	}
	if m, _ := images[1].(map[string]any); m["image_url"] != "https://cdn.example/b.png" {
		t.Errorf("images[1] = %v, want the remote URL untouched", images[1])
	}
	for _, key := range []string{"tools", "input", "stream", "reasoning"} {
		if _, present := payload[key]; present {
			t.Errorf("a native edit body must not carry %q: %v", key, payload)
		}
	}
}

// A native Images response carries a plain JSON body; the b64 image is served
// and a missing one is an error rather than an invented entitlement failure.
func TestCodexNativeEditJSON(t *testing.T) {
	t.Run("b64 image", func(t *testing.T) {
		image, err := codexNativeEditJSON([]byte(`{"created":1,"data":[{"b64_json":"ZWRpdGVk"}]}`))
		if err != nil || image != "ZWRpdGVk" {
			t.Errorf("image = %q, err = %v, want ZWRpdGVk", image, err)
		}
	})
	t.Run("no image is an error", func(t *testing.T) {
		if _, err := codexNativeEditJSON([]byte(`{"created":1,"data":[]}`)); err == nil {
			t.Error("expected an error when the payload carries no image")
		}
	})
	t.Run("invalid JSON is an error", func(t *testing.T) {
		if _, err := codexNativeEditJSON([]byte(`not json`)); err == nil {
			t.Error("expected an error for invalid JSON")
		}
	})
	t.Run("upstream error message surfaces", func(t *testing.T) {
		_, err := codexNativeEditJSON([]byte(`{"error":{"message":"no entitlement"}}`))
		if err == nil || !strings.Contains(err.Error(), "no entitlement") {
			t.Errorf("err = %v, want the upstream message", err)
		}
	})
}

// The native edit URL is the base's images/edits sibling, whatever shape the
// connection's BaseURL override takes: a Responses endpoint, a bare host, or a
// gateway path.
func TestCodexNativeEditURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{"responses endpoint", "https://chatgpt.com/backend-api/codex/responses", "https://chatgpt.com/backend-api/codex/images/edits"},
		{"responses endpoint with trailing slash", "https://my.gateway.example.com/backend-api/codex/responses/", "https://my.gateway.example.com/backend-api/codex/images/edits"},
		{"bare host override", "https://my.gateway.example.com", "https://my.gateway.example.com/images/edits"},
		{"gateway path override", "https://my.gateway.example.com/backend-api/codex", "https://my.gateway.example.com/backend-api/codex/images/edits"},
		{"already the edits endpoint", "https://my.gateway.example.com/backend-api/codex/images/edits", "https://my.gateway.example.com/backend-api/codex/images/edits"},
		{"empty falls back to the default host", "", "https://chatgpt.com/backend-api/codex/images/edits"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codexNativeEditURL(tt.base); got != tt.want {
				t.Errorf("codexNativeEditURL(%q) = %q, want %q", tt.base, got, tt.want)
			}
		})
	}
}

// A hi-res base64 result (a 1536x1024 PNG is 4-6MB base64) rides one data:
// line, so the scan cap must hold it, and a stream that dies mid-read must
// surface an explicit error instead of falling through to the caller's
// generic entitlement message.
func TestParseCodexImageStream_OversizeFrameSurvives(t *testing.T) {
	big := strings.Repeat("QUJD", 1_600_000) // 6.4MB of base64 payload
	stream := "event: response.output_item.done\n" +
		`data: {"item":{"type":"image_generation_call","result":"` + big + `"}}` + "\n\n"
	image, _, streamErr := parseCodexImageStream(strings.NewReader(stream))
	if image != big {
		t.Fatalf("image len = %d, want the full %d-byte result (streamErr=%q)", len(image), len(big), streamErr)
	}
	if streamErr != "" {
		t.Errorf("streamErr = %q, want none", streamErr)
	}
}

type codexFailReader struct {
	data []byte
	pos  int
}

func (r *codexFailReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, fmt.Errorf("connection reset")
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

func TestParseCodexImageStream_ReadFailureSurfaces(t *testing.T) {
	stream := "event: response.output_item.done\n" +
		`data: {"item":{"type":"image_generation_call","result":"aW1n"`
	image, _, streamErr := parseCodexImageStream(&codexFailReader{data: []byte(stream)})
	if image != "" {
		t.Errorf("image = %q, want none", image)
	}
	if streamErr != "codex image stream read failed" {
		t.Errorf("streamErr = %q, want codex image stream read failed", streamErr)
	}
}
