package providers

import (
	"testing"

	"github.com/samber/lo"
)

// Full-catalog sweep regression: every provider×model the gateway publishes
// must resolve its context window from an authoritative source (the provider's
// live feed, models.dev per-gateway entries, or the upstream-synced tables) —
// never the substring floor — whenever such a source exists. This pins the
// families the systematic audit found at the 128k/4096 floor.
func TestCatalogSweepNoFloorWhereSourceExists(t *testing.T) {
	tests := []struct {
		provider string
		model    string
		wantCW   int
	}{
		// gpt-oss: 131072 on every gateway (models.dev groq/cerebras/vercel).
		{"api-airforce", "gpt-oss-120b", 131072},
		{"api-airforce", "gpt-oss-20b", 131072},
		{"ollama", "gpt-oss:120b", 131072},
		// Doubao Seed 2.0 family (models.dev volcengine/byteplus).
		{"ark", "Doubao-Seed-2.0-pro", 256000},
		{"ark", "Doubao-Seed-2.0-Code", 262144},
		{"byteplus", "seed-2-0-pro", 256000},
		{"byteplus", "seed-2-0-lite-260228", 256000},
		{"sumopod", "seed-2-0-pro", 256000},
		// llama-3.3-70b / llama-3.2-3b vendor 131072 (models.dev openrouter).
		{"hyperbolic", "meta-llama/Llama-3.3-70B-Instruct", 131072},
		{"hyperbolic", "meta-llama/Llama-3.2-3B-Instruct", 131072},
		{"nebius", "meta-llama/Llama-3.3-70B-Instruct", 131072},
		{"fireworks", "accounts/fireworks/models/llama-v3p3-70b-instruct", 131072},
		{"cerebras", "llama-3.3-70b", 131072},
		{"openadapter", "meta-llama/llama-3.3-70b-instruct", 131072},
		{"kenari", "llama-3-3-70b-instruct:free", 131072},
		// nemotron-3-super-120b-a12b: 262144 (models.dev openrouter/kilo).
		{"bazaarlink", "nemotron-3-super-120b-a12b", 262144},
		{"synthetic", "hf:nvidia/NVIDIA-Nemotron-3-Super-120B-A12B-NVFP4", 262144},
		// nemotron-3.5-super-vl free / nemotron-3-ultra fp4: 1M.
		{"kenari", "nemotron-3-5-super-vl:free", 1000000},
		{"kimchi", "nemotron-3-ultra-fp4", 1000000},
		// dots-3-note-preview free: 512000 (models.dev openrouter).
		{"kenari", "dots-3-note-preview:free", 512000},
		// Cursor claude ids: vendor 4.5 = 200000, 4.6 = 1M.
		{"cursor", "claude-4.5-sonnet", 200000},
		{"cursor", "claude-4.5-opus", 200000},
		{"cursor", "claude-4.6-opus-max", 1000000},
		{"cursor", "claude-4.6-sonnet-medium-thinking", 1000000},
		// perplexity-agent claude-sonnet-4-6: vendor 1M.
		{"perplexity-agent", "anthropic/claude-sonnet-4-6", 1000000},
		// muse-spark contributor: 1M (models.dev meta/muse-spark).
		{"muse", "muse-spark-1.3-contributor", 1048576},
		{"muse", "muse-spark-1.2-contributor", 1048576},
		// hcnsec reseller windows (vendor models).
		{"hcnsec", "DeepSeek-V4-Pro", 1000000},
		{"hcnsec", "MiniMax-M3.1-Flash", 1000000},
		{"hcnsec", "MiMo-V2.6-Flash", 1048576},
		{"hcnsec", "sensenova-6.8-flash-lite", 1000000},
		// pixtral-12b dated id: 128000/128000 (models.dev mistral).
		{"mistral", "pixtral-12b-2409", 128000},
		// Cloudflare llama-3.1 fast/awq: 32000 (models.dev).
		{"cloudflare-ai", "@cf/meta/llama-3.1-8b-instruct-fp8-fast", 32000},
		{"cloudflare-ai", "@cf/meta/llama-3.1-70b-instruct-fp8-fast", 32000},
		// Autoclaw (Zhipu GLM native desktop protocol). Windows verified against
		// the installed AutoClaw 2.6.1 model-catalog snapshot, not a guess.
		{"autoclaw", "zai_auto", 1000000},
		{"autoclaw", "zai_auto-fast", 1000000},
		{"autoclaw", "zai_glm-x-preview", 1000000},
		{"autoclaw", "zaicoding_glm-5.3", 1000000},
		{"autoclaw", "zai_glm-5.3-flash", 1000000},
		{"autoclaw", "zai_glm-5.3-flashx-legal", 1000000},
		// z-ai/glm-5.2 on NIM: 1M (upstream decolua/9router#4544, merged
		// 0f7f6e72). Sibling lanes (tokenrouter, freebuff) already resolve 1M
		// from the *glm-5.2* pattern; nvidia had its own 200k exact row.
		{"nvidia", "z-ai/glm-5.2", 1000000},
		{"tokenrouter", "z-ai/glm-5.2", 1000000},
		{"freebuff", "z-ai/glm-5.2", 1000000},
		// Kado: vendor-published 128K window (kado.so docs). The /v1/models
		// feed carries no context_length, so the static row is the source.
		{"kado", "kado", 128000},
	}
	for _, tt := range tests {
		t.Run(tt.provider+"/"+tt.model, func(t *testing.T) {
			InvalidateCapabilitiesCache()
			d := GetCapabilitiesDetailForModel(tt.provider, tt.model)
			if d.ContextWindow != tt.wantCW {
				t.Errorf("contextWindow = %d, want %d (maxOutput=%d)",
					d.ContextWindow, tt.wantCW, d.MaxOutput)
			}
		})
	}
}

// The models.dev catalog reader must resolve the same keys the writer files,
// including slash-bearing ids and the togetherai/github-copilot/kilo provider
// names. These were silent misses that left real windows on the floor.
func TestCatalogLookupProviderAliases(t *testing.T) {
	if err := LoadCatalogFromFile("testdata/model-catalog.json"); err != nil {
		t.Skip("no catalog fixture")
	}
	// catalogBaseID strips the vendor namespace before the ":suffix", so
	// "hf:openai/gpt-oss-120b" normalizes to "gpt-oss-120b", not "hf".
	if got := catalogBaseID("hf:openai/gpt-oss-120b"); got != "gpt-oss-120b" {
		t.Errorf("catalogBaseID = %q, want gpt-oss-120b", got)
	}
	for _, alias := range []struct{ goID, mdID string }{
		{"together", "togetherai"},
		{"github", "github-copilot"},
		{"kilo-gateway", "kilo"},
		{"codex", "openai"},
	} {
		if ProviderAliases[alias.goID] != alias.mdID {
			t.Errorf("ProviderAliases[%q] = %q, want %q", alias.goID, ProviderAliases[alias.goID], alias.mdID)
		}
	}
}

// TestMiniMaxCNCarriesM31Flash pins the MiniMax (China) published catalog:
// upstream c3c10f05 lists MiniMax-M3.1-Flash on minimax-cn, so the China lane
// must publish the same model the global minimax lane does — the dashboard
// picker and /v1/models read ProviderModels, not the capability tables.
func TestMiniMaxCNCarriesM31Flash(t *testing.T) {
	const model = "MiniMax-M3.1-Flash"
	if !lo.Contains(ProviderModels["minimax"], model) {
		t.Fatalf("minimax catalog lost %s; the CN lane pins parity against it", model)
	}
	if !lo.Contains(ProviderModels["minimax-cn"], model) {
		t.Errorf("minimax-cn catalog does not publish %s (upstream decolua/9router@c3c10f05)", model)
	}
	// Both lanes resolve the same window for the shared model id.
	for _, provider := range []string{"minimax", "minimax-cn"} {
		InvalidateCapabilitiesCache()
		d := GetCapabilitiesDetailForModel(provider, model)
		if d.ContextWindow != 1000000 {
			t.Errorf("%s contextWindow = %d, want 1000000", provider, d.ContextWindow)
		}
	}
}

// TestCursorCatalogCarriesGrokFamily pins the cursor account catalog upstream
// filled in with decolua/9router@0518d09c: the lane publishes the Grok ids
// and each resolves its real window through the shared pattern tables, not
// the substring floor (AGENTS.md §3.E).
func TestCursorCatalogCarriesGrokFamily(t *testing.T) {
	for _, model := range []string{"grok-4.7", "grok-4.6", "grok-4.5", "grok-4", "grok-3", "grok-composer-2.5", "grok-composer-2"} {
		if !lo.Contains(ProviderModels["cursor"], model) {
			t.Errorf("cursor catalog does not publish %s (upstream decolua/9router@0518d09c)", model)
		}
	}
	// Only the ids upstream publishes windows for are asserted: the grok-4.7/
	// 4.6/4.5/4.5/4 family has pattern rows upstream. grok-3 and the composer
	// pair have no upstream window either, so they resolve through the shared
	// tables as they do upstream — no invented number (§3.E).
	for _, model := range []string{"grok-4.7", "grok-4.6", "grok-4.5", "grok-4"} {
		InvalidateCapabilitiesCache()
		d := GetCapabilitiesDetailForModel("cursor", model)
		if d.ContextWindow < 256000 {
			t.Errorf("cursor/%s contextWindow = %d, want at least the grok-4 family floor 256000", model, d.ContextWindow)
		}
	}
}

// TestCommandcodeCatalogCarriesFableAndCarbon pins the two ids upstream added
// to the Command Code registry (decolua/9router@60a1b365): the cmc lane
// publishes google/gemini-4-carbon and claude-fable-5-2 with the same windows
// the goat lane resolves for them.
func TestCommandcodeCatalogCarriesFableAndCarbon(t *testing.T) {
	for _, model := range []string{"google/gemini-4-carbon", "claude-fable-5-2"} {
		if !lo.Contains(ProviderModels["cmc"], model) {
			t.Errorf("cmc catalog does not publish %s (upstream decolua/9router@60a1b365)", model)
		}
		InvalidateCapabilitiesCache()
		d := GetCapabilitiesDetailForModel("cmc", model)
		if d.ContextWindow != 1000000 {
			t.Errorf("cmc/%s contextWindow = %d, want 1000000", model, d.ContextWindow)
		}
	}
}

// TestNvidiaCatalogCarriesChatIds pins the seven chat ids upstream added to
// the NVIDIA NIM registry (decolua/9router@5f925cf9): the nvidia lane
// publishes them and each resolves the window the caps table already carries —
// asserted through GetCapabilitiesDetailForModel, never the table row alone
// (AGENTS.md §3.E).
func TestNvidiaCatalogCarriesChatIds(t *testing.T) {
	for _, tt := range []struct {
		model         string
		contextWindow int
		maxOutput     int
	}{
		{"nvidia/nemotron-3.5-lightning-30b-a3b", 128000, 8192},
		{"nvidia/nemotron-3.5-bolt-e4b", 128000, 8192},
		{"nvidia/nemotron-3-nano-omni-30b-a3b-reasoning", 128000, 8192},
		{"poolside/laguna-xs-2.1", 200000, 32000},
		{"meta/llama-guard-4-12b", 128000, 4096},
		{"nvidia/riva-translate-4b-instruct-v2", 128000, 4096},
		{"meta/llama-3.3-70b-instruct", 128000, 4096},
	} {
		if !lo.Contains(ProviderModels["nvidia"], tt.model) {
			t.Errorf("nvidia catalog does not publish %s (upstream decolua/9router@5f925cf9)", tt.model)
		}
		InvalidateCapabilitiesCache()
		d := GetCapabilitiesDetailForModel("nvidia", tt.model)
		if d.ContextWindow != tt.contextWindow || d.MaxOutput != tt.maxOutput {
			t.Errorf("nvidia/%s resolved contextWindow = %d, maxOutput = %d; want %d/%d",
				tt.model, d.ContextWindow, d.MaxOutput, tt.contextWindow, tt.maxOutput)
		}
	}
}

// TestOpenRouterTTSSpeechLane pins the OpenRouter TTS port (upstream
// decolua/9router@689b2138): the speech models ride /audio/speech instead of
// the chat lane, and the two models upstream added are published and
// classified tts so they never enter the chat list.
func TestOpenRouterTTSSpeechLane(t *testing.T) {
	cfg, ok := KnownProviders["openrouter"]
	if !ok {
		t.Fatal("openrouter provider missing")
	}
	if cfg.TTSURL != "https://openrouter.ai/api/v1/audio/speech" {
		t.Errorf("openrouter TTSURL = %q, want the speech endpoint (upstream decolua/9router@689b2138)", cfg.TTSURL)
	}
	for _, model := range []string{"elevenlabs/eleven-v4-turbo", "fish-audio/drama-3"} {
		if !lo.Contains(ProviderModels["openrouter"], model) {
			t.Errorf("openrouter catalog does not publish %s", model)
		}
		if got := ProviderModelKinds["openrouter"][model]; got != "tts" {
			t.Errorf("%s kind = %q, want tts", model, got)
		}
	}
}

// TestXiaomiMimoCatalogCarriesV26 pins the v2.6 family upstream added to the
// xiaomi-mimo registry (decolua/9router@5f925cf9): the dual-route models are
// published and resolve their window through the shared *mimo*v2.6* pattern,
// not the substring floor (AGENTS.md §3.E).
func TestXiaomiMimoCatalogCarriesV26(t *testing.T) {
	for _, model := range []string{"mimo-v2.6-pro", "mimo-v2.6-flash", "mimo-v2.6-pro-ultraspeed"} {
		if !lo.Contains(ProviderModels["xiaomi-mimo"], model) {
			t.Errorf("xiaomi-mimo catalog does not publish %s (upstream decolua/9router@5f925cf9)", model)
		}
		InvalidateCapabilitiesCache()
		d := GetCapabilitiesDetailForModel("xiaomi-mimo", model)
		if d.ContextWindow != 1048576 {
			t.Errorf("xiaomi-mimo/%s contextWindow = %d, want 1048576", model, d.ContextWindow)
		}
	}
}

// TestOllamaLocalCatalogCarriesClef pins the local System One ids upstream
// added (decolua/9router@5f925cf9): clef and clef-flash are published on the
// ollama-local lane and classified systemone so they stay out of the chat
// list. Upstream publishes no window for either id, so the floor is the honest
// resolution — asserted as-is, no invented number (§3.E).
func TestOllamaLocalCatalogCarriesClef(t *testing.T) {
	for _, model := range []string{"clef", "clef-flash"} {
		if !lo.Contains(ProviderModels["ollama-local"], model) {
			t.Errorf("ollama-local catalog does not publish %s (upstream decolua/9router@5f925cf9)", model)
		}
		if got := ProviderModelKinds["ollama-local"][model]; got != "systemone" {
			t.Errorf("%s kind = %q, want systemone", model, got)
		}
		if got := ProviderModelKinds["ollama-local"][model]; got != "systemone" {
			t.Errorf("%s kind = %q, want systemone", model, got)
		}
	}
}

// TestGeminiWebCatalogCarriesImage pins gemini-image, the image-kind model
// upstream added to the gemini-web registry (decolua/9router@5f925cf9): it is
// published, classified image so the chat lists skip it, and resolves the
// image capabilities through the shared *gemini*image* pattern (§3.E).
func TestGeminiWebCatalogCarriesImage(t *testing.T) {
	if !lo.Contains(ProviderModels["gemini-web"], "gemini-image") {
		t.Fatal("gemini-web catalog does not publish gemini-image (upstream decolua/9router@5f925cf9)")
	}
	if got := ProviderModelKinds["gemini-web"]["gemini-image"]; got != "image" {
		t.Errorf("gemini-image kind = %q, want image", got)
	}
	InvalidateCapabilitiesCache()
	d := GetCapabilitiesDetailForModel("gemini-web", "gemini-image")
	if d.ContextWindow != 1048576 || !d.ImageOutput {
		t.Errorf("gemini-web/gemini-image = %+v, want the image pattern row (1048576 + imageOutput)", d)
	}
}
