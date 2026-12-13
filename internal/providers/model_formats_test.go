package providers

import "testing"

func TestGetModelFormats_OpenCodeZenLanes(t *testing.T) {
	tests := []struct {
		name          string
		provider      string
		model         string
		wantDeclared  bool
		wantTarget    string
		wantSupported string
	}{
		{"claude goes to messages", "ocz", "claude-sonnet-4-6", true, FormatClaude, FormatClaude},
		{"qwen goes to messages", "opencode-zen", "qwen3.6-plus", true, FormatClaude, FormatClaude},
		{"union alpha goes to messages", "ocz", "union-alpha", true, FormatClaude, FormatClaude},
		{"muse spark goes to responses", "ocz", "muse-spark-1.3", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"contributor free goes to responses", "ocz", "muse-spark-1.3-contributor-free", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"gpt family goes to responses", "ocz", "gpt-5.4", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"grok family goes to responses", "ocz", "grok-4.6", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"deepseek stays on chat", "ocz", "deepseek-v4-pro", true, FormatOpenAI, FormatOpenAI},
		{"gemini stays on chat", "ocz", "gemini-3.6-flash", true, FormatOpenAI, FormatOpenAI},
		{"thinking suffix hits the base entry", "ocz", "muse-spark-1.3(high)", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"unfetched gpt id uses the family fallback", "ocz", "gpt-9.9-imaginary", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"unfetched deepseek id uses the family fallback", "ocz", "deepseek-v4-flash-vision-exp", true, FormatOpenAI, FormatOpenAI},
		{"unfetched unknown id defaults to the chat lane", "ocz", "brand-new-zen-model", true, FormatOpenAI, FormatOpenAI},
		{"providers without transports declare nothing", "openai", "gpt-5.4", false, "", ""},
		{"free tier free-form ids keep the family fallback", "oc", "muse-spark-1.2-contributor-free", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"muse ember paid goes to responses", "ocz", "muse-ember-1.0", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"muse ember free goes to responses", "oc", "muse-ember-1.1-free", true, FormatOpenAIResponses, FormatOpenAIResponses},
		{"muse wonder goes to responses", "ocz", "muse-wonder-1.0", true, FormatOpenAIResponses, FormatOpenAIResponses},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, declared := GetModelFormats(tt.provider, tt.model)
			if declared != tt.wantDeclared {
				t.Fatalf("declared = %v, want %v", declared, tt.wantDeclared)
			}
			if !declared {
				return
			}
			if got.TargetFormat != tt.wantTarget {
				t.Errorf("TargetFormat = %q, want %q", got.TargetFormat, tt.wantTarget)
			}
			if tt.wantSupported != "" && !got.SupportsFormat(tt.wantSupported) {
				t.Errorf("expected %q among supported formats %v", tt.wantSupported, got.SupportedFormats)
			}
		})
	}
}

// The curated DeepSeek entry is chat-only; only ids the catalog has never seen
// fall back to the family table that also allows a Claude client.
func TestGetModelFormats_CuratedDeepSeekIsChatOnly(t *testing.T) {
	curated, _ := GetModelFormats("ocz", "deepseek-v4-pro")
	if curated.SupportsFormat(FormatClaude) {
		t.Errorf("the curated deepseek-v4-pro entry serves chat only, got %v", curated.SupportedFormats)
	}
	fallback, declared := GetModelFormats("ocz", "deepseek-v4-pro-xlarge")
	if !declared || !fallback.SupportsFormat(FormatClaude) {
		t.Errorf("an unfetched deepseek id keeps the family fallback, got %+v", fallback)
	}
}

// Kimi Code serves both lanes off one key, so a /v1/responses client is routed
// to /responses instead of being downgraded to the single chat URL.
func TestGetModelFormats_KimiDeclaresResponsesLane(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
	}{
		{"flagship", "kimi", "kimi-k3"},
		{"code subscription id", "kimi", "k3"},
		{"pay-as-you-go id", "kimi", "kimi-k2.5"},
		{"thinking suffix hits the base entry", "kimi", "kimi-k2.5-thinking(max)"},
		{"legacy provider id", "kimi-coding", "kimi-for-coding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, declared := GetModelFormats(tt.provider, tt.model)
			if !declared {
				t.Fatalf("kimi models must declare a format contract")
			}
			if got.TargetFormat != FormatOpenAIResponses {
				t.Errorf("TargetFormat = %q, want %q", got.TargetFormat, FormatOpenAIResponses)
			}
			if !got.SupportsFormat(FormatOpenAIResponses) {
				t.Errorf("expected %q among supported formats %v", FormatOpenAIResponses, got.SupportedFormats)
			}
			if !got.SupportsFormat(FormatOpenAI) {
				t.Errorf("a chat client must keep its own lane, got %v", got.SupportedFormats)
			}
		})
	}
}

func TestIsOpencodeFreeTierModel(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		want     bool
	}{
		{"big-pickle on opencode", "opencode", "big-pickle", false},
		{"big-pickle on opencode-zen", "opencode-zen", "big-pickle", false},
		{"big-pickle on opencode-go", "opencode-go", "big-pickle", false},
		{"big-pickle on antigravity", "antigravity", "big-pickle", false},
		{"big-pickle on alias ocz", "ocz", "big-pickle", false},
		{"big-pickle on unrelated provider", "openai", "big-pickle", false},
		{"uncataloged free model on antigravity", "antigravity", "longcat-2.5-preview-free", false},
		{"uncataloged free model on opencode", "opencode", "longcat-2.5-preview-free", true},
		{"uncataloged free model on opencode-zen", "opencode-zen", "longcat-2.5-preview-free", true},
		{"uncataloged free model on opencode-go", "opencode-go", "longcat-2.5-preview-free", true},
		{"uncataloged free model on alias oc", "oc", "longcat-2.5-preview-free", true},
		{"uncataloged free model on alias ocz", "ocz", "longcat-2.5-preview-free", true},
		{"uncataloged free model on unrelated provider", "openai", "longcat-2.5-preview-free", false},
		{"curated free model on opencode-zen", "opencode-zen", "deepseek-v4-flash-free", true},
		{"curated free model on opencode-go", "opencode-go", "space-bunny-free", true},
		{"non-free model on opencode", "opencode", "gpt-5", false},
		{"non-free model on opencode-zen", "opencode-zen", "deepseek-v4-pro", false},
		{"non-free model on antigravity", "antigravity", "claude-sonnet-4-6", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsOpencodeFreeTierModel(tt.provider, tt.model)
			if got != tt.want {
				t.Errorf("IsOpencodeFreeTierModel(%q, %q) = %v, want %v", tt.provider, tt.model, got, tt.want)
			}
		})
	}
}

func TestGetModelFormats_OpenCodeGoLanes(t *testing.T) {
	tests := []struct {
		name          string
		provider      string
		model         string
		wantDeclared  bool
		wantTarget    string
		wantSupported string
	}{
		{"gemini argon contributor goes to gemini", "opencode-go", "gemini-4-argon-contributor", true, FormatGemini, FormatGemini},
		{"unknown gemini goes to gemini via family fallback", "opencode-go", "gemini-2.5-flash", true, FormatGemini, FormatGemini},
		{"claude haiku goes to claude", "opencode-go", "claude-haiku-5-5", true, FormatClaude, FormatClaude},
		{"longcat free goes to openai", "opencode-go", "longcat-2.5-preview-free", true, FormatOpenAI, FormatOpenAI},
		{"step 5 preview goes to openai", "opencode-go", "step-5-preview", true, FormatOpenAI, FormatOpenAI},
		{"beam free goes to openai", "opencode-go", "beam-free", true, FormatOpenAI, FormatOpenAI},
		{"ocg alias resolves same", "ocg", "gemini-4-argon-contributor", true, FormatGemini, FormatGemini},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, declared := GetModelFormats(tt.provider, tt.model)
			if declared != tt.wantDeclared {
				t.Fatalf("declared = %v, want %v", declared, tt.wantDeclared)
			}
			if !declared {
				return
			}
			if got.TargetFormat != tt.wantTarget {
				t.Errorf("TargetFormat = %q, want %q", got.TargetFormat, tt.wantTarget)
			}
			if tt.wantSupported != "" && !got.SupportsFormat(tt.wantSupported) {
				t.Errorf("expected %q among supported formats %v", tt.wantSupported, got.SupportedFormats)
			}
		})
	}
}

// subq-savant's live roster lists Responses as its only API: its
// /chat/completions adapter rejects every tool round-trip
// (input/N/output validation_error). A Chat client must therefore be
// translated, never forwarded on the chat lane.
func TestGetModelFormats_SubqSavantIsResponsesOnly(t *testing.T) {
	for _, provider := range []string{"oc", "opencode", "ocz", "opencode-zen", "ocg", "opencode-go"} {
		t.Run(provider, func(t *testing.T) {
			got, declared := GetModelFormats(provider, "subq-savant-1.4-free")
			if !declared {
				t.Fatal("subq-savant must be a declared model")
			}
			if got.TargetFormat != FormatOpenAIResponses {
				t.Errorf("TargetFormat = %q, want %q", got.TargetFormat, FormatOpenAIResponses)
			}
			if !got.SupportsFormat(FormatOpenAIResponses) {
				t.Errorf("expected %q among supported formats %v", FormatOpenAIResponses, got.SupportedFormats)
			}
			if got.SupportsFormat(FormatOpenAI) {
				t.Errorf("the chat lane must not be advertised, got %v", got.SupportedFormats)
			}
		})
	}
	// A future id on the same family keeps the lane without a table edit.
	if got, declared := GetModelFormats("ocg", "subq-savant-1.5-free"); !declared || got.TargetFormat != FormatOpenAIResponses {
		t.Errorf("family fallback = %+v, declared=%v", got, declared)
	}
}

// Muse Ember's roster entry lists Responses as its only API on every
// OpenCode lane (zen feed, probed live 2026-12-10: api={responses},
// recommended_api=responses). The chat adapter answers every tool
// round-trip with a 400 validation_error (input/N/output), so a Chat
// client stops after the first turn: the tool call comes back, the tool
// result never does. The id must never route on /chat/completions.
func TestGetModelFormats_MuseEmberWonderAreResponsesOnly(t *testing.T) {
	for _, provider := range []string{"oc", "opencode", "ocz", "opencode-zen", "ocg", "opencode-go"} {
		t.Run(provider, func(t *testing.T) {
			got, declared := GetModelFormats(provider, "muse-ember-1.1-free")
			if !declared {
				t.Fatal("muse-ember-1.1-free must be a declared model")
			}
			if got.TargetFormat != FormatOpenAIResponses {
				t.Errorf("TargetFormat = %q, want %q", got.TargetFormat, FormatOpenAIResponses)
			}
			if !got.SupportsFormat(FormatOpenAIResponses) {
				t.Errorf("expected %q among supported formats %v", FormatOpenAIResponses, got.SupportedFormats)
			}
			if got.SupportsFormat(FormatOpenAI) {
				t.Errorf("the chat lane must not be advertised, got %v", got.SupportedFormats)
			}
		})
	}
	// A future id on the same families keeps the lane without a table edit.
	if got, declared := GetModelFormats("oc", "muse-ember-1.2-free"); !declared || got.TargetFormat != FormatOpenAIResponses {
		t.Errorf("ember family fallback = %+v, declared=%v", got, declared)
	}
	if got, declared := GetModelFormats("ocz", "muse-wonder-1.0"); !declared || got.TargetFormat != FormatOpenAIResponses || got.SupportsFormat(FormatOpenAI) {
		t.Errorf("wonder family fallback = %+v, declared=%v", got, declared)
	}
}

// A feed-declared contract outranks the static table: the roster is the
// provider's own statement of each model's lanes.
func TestGetModelFormats_DynamicDeclarationWins(t *testing.T) {
	providers_test_dynamic_reset(t)
	SetDynamicModelFormats("opencode", map[string]ModelFormats{
		"brand-new-responses-id": openCodeZenResponsesFormat,
		// Even an id the static table pins to chat follows the feed.
		"big-pickle": openCodeZenResponsesFormat,
	})
	if mf, ok := GetModelFormats("opencode", "brand-new-responses-id"); !ok || mf.TargetFormat != FormatOpenAIResponses || mf.SupportsFormat(FormatOpenAI) {
		t.Fatalf("dynamic responses-only contract = %+v, %v", mf, ok)
	}
	if mf, ok := GetModelFormats("oc", "big-pickle"); !ok || mf.TargetFormat != FormatOpenAIResponses {
		t.Fatalf("dynamic declaration must outrank the static chat entry: %+v, %v", mf, ok)
	}
	// Clearing restores the static table.
	ClearDynamicModelFormats("opencode")
	if mf, ok := GetModelFormats("opencode", "big-pickle"); !ok || mf.TargetFormat != FormatOpenAI {
		t.Fatalf("after clear, static chat entry must return: %+v, %v", mf, ok)
	}
}

// helpers for dynamic-format tests: cache state is process-wide, so each test
// isolates it and restores the previous snapshot on cleanup.
func providers_test_dynamic_reset(t *testing.T) {
	dynamicFormatsMu.RLock()
	prev := make(map[string]map[string]ModelFormats, len(dynamicFormats))
	for provider, models := range dynamicFormats {
		cp := make(map[string]ModelFormats, len(models))
		for id, mf := range models {
			cp[id] = mf
		}
		prev[provider] = cp
	}
	dynamicFormatsMu.RUnlock()
	t.Cleanup(func() {
		dynamicFormatsMu.Lock()
		for k := range dynamicFormats {
			delete(dynamicFormats, k)
		}
		for k, v := range prev {
			dynamicFormats[k] = v
		}
		dynamicFormatsMu.Unlock()
	})
}
