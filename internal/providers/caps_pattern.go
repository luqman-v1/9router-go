package providers

import (
	"path"
	"strings"
)

type patternCapability struct {
	pattern string
	caps    Capabilities
	frags   []string
}

func initPatternIndex() {
	for i := range patternCapabilities {
		p := &patternCapabilities[i]
		if p.frags != nil {
			continue
		}
		lower := strings.ToLower(p.pattern)
		for _, frag := range strings.Split(lower, "*") {
			if frag != "" {
				p.frags = append(p.frags, frag)
			}
		}
	}
}

var patternCapabilities = []patternCapability{
	// Ahead of the generic sonnet row: vendor-prefixed 5.x ids
	// ("anthropic/claude-sonnet-5", "openrouter/claude-sonnet-5") have no exact
	// entry, and budget thinking on them sends a token budget Anthropic no
	// longer accepts.
	{pattern: "*claude*sonnet-5*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*opus-5*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*opus-4.6*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*opus-4.7*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*opus-4.8*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*sonnet-4.6*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*sonnet-4.7*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive"}},
	// Dashed ids (Bedrock `us.anthropic.claude-opus-4-7`) miss the dotted patterns above and
	// would fall to *claude*opus-4* (budget), which Opus 4.7/4.8 reject with a 400.
	{pattern: "*claude*opus-4-7*", caps: Capabilities{Vision: true, PDF: true, Reasoning: true, Search: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*opus-4-8*", caps: Capabilities{Vision: true, PDF: true, Reasoning: true, Search: true, ThinkingFormat: "claude-adaptive"}},
	{pattern: "*claude*haiku*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget"}},
	{pattern: "*claude*opus*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget"}},
	{pattern: "*claude*sonnet*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget"}},
	// Fable/Mythos: thinking is always on — `enabled`+budget_tokens and `disabled` both 400.
	// Covers prefixed ids such as Bedrock `us.anthropic.claude-fable-5-1`.
	{pattern: "*claude*fable*", caps: Capabilities{Vision: true, PDF: true, Reasoning: true, Search: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 128000}},
	{pattern: "*claude*mythos*", caps: Capabilities{Vision: true, PDF: true, Reasoning: true, Search: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 128000}},
	{pattern: "*claude-3*", caps: Capabilities{Vision: true, Tools: true}},
	{pattern: "*claude*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget"}},

	{pattern: "*gemini*image*", caps: Capabilities{Vision: true, ImageOutput: true, Tools: true, ContextWindow: 1048576}},
	// Gemini Omni is a reasoning model on the gemini-level wire with thinking
	// always on. Absent this row the generic *gemini* fallback (Reasoning
	// false) won, so GetThinkingLevels returned nil and the level never got
	// clamped. MUST stay above *gemini-4* / *gemini-3.8* for the same reason
	// as its patternThinking twin.
	{pattern: "*gemini*omni*", caps: Capabilities{Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false)}},
	// Gemini 4 (Argon): LOW/MEDIUM/HIGH only — no "minimal" tier, no
	// thinkingBudget, and thinking cannot be disabled. Same row upstream's
	// PATTERN_CAPABILITIES carries; without it "gemini-argon" matched nothing
	// and every consumer fell through to the 128k/4096 floor. The bridge
	// publishes the bare id "gemini-argon" as well as the "gemini-4-argon"
	// alias, so both spellings have to hit this row.
	{pattern: "*gemini*argon*", caps: Capabilities{Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false)}},
	// Gemini Helium: LOW/MEDIUM/HIGH/XHIGH on the Gemini 4 wire shape, 1M
	// context / 65536 output, thinking cannot be disabled.
	{pattern: "*gemini*helium*", caps: Capabilities{Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 65536}},
	// Gemini 4 Hydrogen: LOW/MEDIUM/HIGH/XHIGH — adds an xhigh tier above Argon,
	// thinking cannot be disabled. Same wire shape as Argon, higher ceiling.
	{pattern: "*gemini*hydrogen*", caps: Capabilities{Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false)}},
	{pattern: "*gemini-4*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 65536}},
	{pattern: "*gemini-3.8*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 65536}},
	{pattern: "*gemini-3.7*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 65536}},
	{pattern: "*gemini-3*pro*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 65535}},
	{pattern: "*gemini-3*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 65536}},
	{pattern: "*gemini-2.5*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "gemini-budget", ThinkingRange: &ThinkingRange{Min: 0, Max: 24576}, ContextWindow: 1048576, MaxOutput: 65536}},
	{pattern: "*gemini-2*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Search: true, Tools: true, ContextWindow: 1048576, MaxOutput: 65536}},
	{pattern: "*gemini*", caps: Capabilities{Vision: true, Search: true, Tools: true, ContextWindow: 1048576}},
	{pattern: "*gemma*", caps: Capabilities{Vision: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*nanobanana*", caps: Capabilities{Vision: true, ImageOutput: true, Tools: true}},

	// 1.05M is the API window for the whole gpt-6 family (astra, luna, sol alike).
	// It used to carry one gateway's 272k truncation, so every other provider's
	// gpt-6 models were published at 3.9x under their real window. A gateway
	// that really truncates lower says so in its own row below.
	// Image variants are image models, not chat models — first match wins, so
	// the row precedes the family entry (upstream PATTERN_CAPABILITIES).
	{pattern: "*gpt-6*image*", caps: Capabilities{ImageOutput: true, Tools: true}},
	{pattern: "*gpt-6*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1050000, MaxOutput: 128000}},
	{pattern: "*gpt-5*image*", caps: Capabilities{ImageOutput: true, Tools: true}},
	// The codex row precedes the numbered tiers (upstream order): gpt-5.6-codex
	// carries the 400k codex window, not the 1.05M tier window.
	{pattern: "*gpt-5*codex*", caps: Capabilities{Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 400000, MaxOutput: 128000}},
	// gpt-5.4 is where the 1.05M window starts, but the mini and nano tiers
	// stayed at 400k — first match wins, so those two have to be listed ahead of
	// it. The image row has to be ahead of all of them: gpt-5.6-sol-image would
	// otherwise match *gpt-5.6* and be published as a reasoning model, which is
	// how seven image entries ended up offering thinking levels that upstream
	// declares none for.
	{pattern: "*gpt-5.4-mini*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 400000, MaxOutput: 128000}},
	{pattern: "*gpt-5.4-nano*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 400000, MaxOutput: 128000}},
	{pattern: "*gpt-5.4*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1050000, MaxOutput: 128000}},
	{pattern: "*gpt-5.5*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1050000, MaxOutput: 128000}},
	{pattern: "*gpt-5.6*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1050000, MaxOutput: 128000}},

	{pattern: "*gpt-image*", caps: Capabilities{ImageOutput: true, Tools: true}},
	{pattern: "*gpt-5*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 400000, MaxOutput: 128000}},
	{pattern: "*gpt-4o*", caps: Capabilities{Vision: true, Search: true, Tools: true, ContextWindow: 128000, MaxOutput: 16384}},
	{pattern: "*gpt-4.1*", caps: Capabilities{Vision: true, Tools: true, ContextWindow: 1000000, MaxOutput: 32768}},
	{pattern: "*gpt-4-turbo*", caps: Capabilities{Vision: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*gpt-4*", caps: Capabilities{Tools: true, ContextWindow: 128000}},
	{pattern: "*gpt-3.5*", caps: Capabilities{Tools: true, ContextWindow: 16385, MaxOutput: 4096}},
	// gpt-oss carries a 131072 window on every gateway that publishes it
	// (models.dev: groq/cerebras/vercel/openrouter all agree); the old 128000
	// was a rounded guess. maxOutput stays unset so each gateway's catalog
	// figure (65536 groq/openrouter, 131072 vercel) fills it.
	{pattern: "*gpt-oss*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 131072}},
	{pattern: "*solar-pro*", caps: Capabilities{Reasoning: true, Tools: true}},

	{pattern: "*o1-mini*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000}},
	{pattern: "*o1*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 100000}},
	{pattern: "*o3*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 100000}},
	{pattern: "*o4*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 100000}},

	{pattern: "*grok*image*", caps: Capabilities{ImageOutput: true, Tools: true}},
	{pattern: "*grok-code*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 256000}},
	// Grok 4.7 needs its own row: without it the id falls to the *grok-4*
	// catch-all and then to the token-limit table's 128000/4096 floor, and
	// combos report the smallest member window. Upstream b0655314 probed the
	// 500k limit on the Grok CLI proxy (476k prompt accepted, 614k rejected
	// with "613738 tokens > 500000 tokens").
	{pattern: "*grok-4.7*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 500000, MaxOutput: 500000}},
	{pattern: "*grok-4.6*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 500000, MaxOutput: 500000}},
	{pattern: "*grok-4.5*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 500000, MaxOutput: 64000}},
	{pattern: "*grok-4*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 256000}},
	{pattern: "*grok-3*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 131072}},
	{pattern: "*grok*", caps: Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 256000}},

	// Limits and modalities mirror upstream PATTERN_CAPABILITIES (master
	// aba4c45d..1855aa44). Without them every qwen id fell to the substring
	// table's 131072/8192 floor — nous/qwen4-max published 131k against the
	// 1M window the provider's own /v1/models declares.
	{pattern: "*qwen*vl*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 262144}},
	{pattern: "*qwen*omni*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 262144, MaxOutput: 65536}},
	{pattern: "*qwen*coder*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000}},
	{pattern: "*qwen*max*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 65536}},
	{pattern: "*qwen3.5*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 65536}},
	{pattern: "*qwen3.6*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 65536}},
	{pattern: "*qwen3.7*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 65536}},
	// *qwen3.8* is a Go-only row (upstream has none): limits follow the 3.5–3.7
	// family, but ThinkingFormat stays unset — the qwen wire dialect on these
	// ids is unverified upstream, so the transport default keeps serving them.
	{pattern: "*qwen3.8*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ContextWindow: 1000000, MaxOutput: 65536}},
	{pattern: "*qwen*plus*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 65536}},
	{pattern: "*qwen*235b*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 262144}},
	{pattern: "*qwq*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "qwen", ThinkingCanDisable: new(false), ContextWindow: 131072}},
	{pattern: "*qwen*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 262144}},

	{pattern: "*kimi*k3*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072}},
	{pattern: "*kimi*for-coding*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 65536}},
	{pattern: "*kimi*k2.7*code*", caps: Capabilities{Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 65536}},
	{pattern: "*kimi*k2*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ContextWindow: 262144, MaxOutput: 262144}},
	{pattern: "*kimi*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "kimi", ContextWindow: 262144}},

	// GLM-5.2/5.3 carry a 1M window; the `*glm-5*` catch-all below is 200k, so
	// both versions need their own row (upstream #4544). The thinking
	// disable rule is set on the pattern rather than only on the exact
	// glm-5.3-flash entry above, so plain `glm-5.3` gets it too.
	//
	// glm-5.2 deliberately keeps no ThinkingCanDisable: the exact entry at
	// line 178 already declares it false and that predates #4656. Upstream
	// considers that entry probably wrong — z.ai's docs suggest 5.2 can
	// disable thinking — but left it out of scope; don't "fix" it here.
	// glm-5.4 accepts image, video and document input like glm-5.3-flash
	// (upstream decolua/9router#1c6051a9); without its own row the 1M window
	// would also fall to the 200k catch-all below.
	{pattern: "*glm-5.4*", caps: Capabilities{Vision: true, VideoInput: true, PDF: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 131072}},
	{pattern: "*glm-5.3*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingEffortSupported: true, ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 128000}},
	{pattern: "*glm-5.2*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingEffortSupported: true, ContextWindow: 1000000, MaxOutput: 128000}},
	{pattern: "*glm-5*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "zai", ContextWindow: 200000, MaxOutput: 128000}},
	{pattern: "*glm-4.7*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "zai", ContextWindow: 200000, MaxOutput: 128000}},
	{pattern: "*glm-4*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "zai", ContextWindow: 200000}},
	{pattern: "*glm*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "zai", ContextWindow: 200000}},
	{pattern: "*z-ai*", caps: Capabilities{Reasoning: true, Tools: true}},
	{pattern: "*zai*", caps: Capabilities{Reasoning: true, Tools: true}},

	{pattern: "*deepseek-v4.*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingEffortSupported: true, ContextWindow: 1000000, MaxOutput: 128000}},
	{pattern: "*deepseek-v4*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingEffortSupported: true, ContextWindow: 1000000, MaxOutput: 384000}},
	{pattern: "*deepseek*flash*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true}},
	{pattern: "*reasoner*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingCanDisable: new(false), ContextWindow: 128000}},
	{pattern: "*deepseek-r*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingCanDisable: new(false), ContextWindow: 128000}},
	{pattern: "*deepseek-chat*", caps: Capabilities{Tools: true, ContextWindow: 128000}},
	{pattern: "*deepseek*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ContextWindow: 128000}},

	{pattern: "*minimax*image*", caps: Capabilities{ImageOutput: true, Tools: true}},
	{pattern: "*minimax-m3*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "minimax", ContextWindow: 1000000, MaxOutput: 131072}},
	{pattern: "*minimax-m2.7*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "minimax", ThinkingCanDisable: new(false), ContextWindow: 204800, MaxOutput: 131072}},
	{pattern: "*minimax-m2.5*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "minimax", ThinkingCanDisable: new(false), ContextWindow: 204800, MaxOutput: 131072}},
	{pattern: "*minimax*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "minimax", ThinkingCanDisable: new(false), ContextWindow: 200000, MaxOutput: 131072}},

	{pattern: "*mimo*v2.6*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072}},
	{pattern: "*mimo*v2.5*", caps: Capabilities{Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072}},
	{pattern: "*mimo*omni*", caps: Capabilities{Vision: true, AudioInput: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 131072}},
	{pattern: "*mimo*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 131072}},

	{pattern: "*llama-4*", caps: Capabilities{Vision: true, Tools: true, ContextWindow: 1000000}},
	{pattern: "*llama*", caps: Capabilities{Tools: true, ContextWindow: 128000}},

	{pattern: "*codestral*", caps: Capabilities{Tools: true, ContextWindow: 256000}},
	{pattern: "*devstral*", caps: Capabilities{Vision: true, Tools: true}},
	{pattern: "*mistral-large*", caps: Capabilities{Vision: true, Tools: true, ContextWindow: 256000}},
	{pattern: "*mistral*", caps: Capabilities{Tools: true, ContextWindow: 128000}},

	{pattern: "*command-a-vision*", caps: Capabilities{Vision: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*command*", caps: Capabilities{Tools: true, ContextWindow: 128000}},

	{pattern: "*sonar*", caps: Capabilities{Search: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*pplx*", caps: Capabilities{Search: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*perplexity*", caps: Capabilities{Search: true, Tools: true, ContextWindow: 128000}},

	{pattern: "*laguna-s-2.1*free*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 32000}},
	{pattern: "*laguna-s-2.1*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 32000}},
	{pattern: "*laguna*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 32000}},

	{pattern: "*muse*spark*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072}},
	{pattern: "*muse*ember*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 270000}},
	{pattern: "*muse*wonder*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072}},
	{pattern: "*hunyuan*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "hunyuan", ContextWindow: 262144, MaxOutput: 262144}},
	{pattern: "hy3*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "hunyuan", ContextWindow: 262144, MaxOutput: 262144}},
	{pattern: "*step-*", caps: Capabilities{Reasoning: true, Tools: true, ThinkingFormat: "step", ContextWindow: 128000}},
	{pattern: "*nemotron*", caps: Capabilities{Reasoning: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*ling-*", caps: Capabilities{Reasoning: true, Tools: true, ContextWindow: 128000}},
	{pattern: "*muse-spark*", caps: Capabilities{Vision: true, Reasoning: true, Tools: true}},
}

func fragsMatch(p *patternCapability, lower string) bool {
	for _, frag := range p.frags {
		if !strings.Contains(lower, frag) {
			return false
		}
	}
	return true
}

// matchPattern checks if a string matches a glob pattern (only supports * as wildcard)
func matchPattern(pattern, s string) bool {
	matched, err := path.Match(strings.ToLower(pattern), strings.ToLower(s))
	if err != nil {
		return false
	}
	return matched
}
