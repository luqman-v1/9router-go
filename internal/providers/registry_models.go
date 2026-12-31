package providers

import "strings"

// CodexAutoPingModel is the model used to auto-ping the Codex 5h reset window.
const CodexAutoPingModel = "gpt-5.6-terra"

// CodexImagesMainModel is the main model answering Codex tool-call image
// requests. It hosts the image_generation tool (gpt-6-sol); if rejected by a
// ChatGPT account, it falls back to gpt-5.6-terra (upstream PR #5546).
const CodexImagesMainModel = "gpt-6-sol"

// CodexImagesFallbackModel is the model used when a ChatGPT account rejects
// gpt-6-sol for image tool hosting (upstream PR #5546).
const CodexImagesFallbackModel = "gpt-5.6-terra"

// ProviderModels maps provider aliases/IDs to their supported models in 9router.
// Ported verbatim from open-sse/providers/registry (registry/{id}.js models arrays,
// keyed by uiAlias/alias and by provider id so both lookups resolve).
var ProviderModels = map[string][]string{
	"aai":               {"universal-3-pro", "universal-2", "best", "nano"},
	"agnes":             {"agnes-2.5-flash", "agnes-2.5-pro", "agnes-2.5-pro-beta", "agnes-3.0-flash", "agnes-3.0-pro"},
	"af":                {"gpt-oss-120b", "gpt-oss-20b", "kimi-k2.7-code"},
	"ag":                {"gemini-helium-xhigh", "gemini-helium-high", "gemini-helium-medium", "gemini-helium-low", "gemini-helium", "gemini-4-carbon-high", "gemini-4-carbon-medium", "gemini-4-carbon-low", "gemini-4-carbon", "gemini-4-argon-high", "gemini-4-argon-medium", "gemini-4-argon-low", "gemini-4-argon", "gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-hydrogen", "gemini-4-neon-xhigh", "gemini-4-neon-high", "gemini-4-neon-medium", "gemini-4-neon-low", "gemini-4-neon", "gemini-3.8-flash-high", "gemini-3.8-flash-medium", "gemini-3.8-flash-low", "gemini-3.8-flash", "gemini-3.7-flash-high", "gemini-3.7-flash-medium", "gemini-3.7-flash-low", "gemini-3.6-flash-high", "gemini-3.6-flash-medium", "gemini-3.6-flash-low", "gemini-3.1-pro-high", "gemini-pro-agent", "gemini-3.1-pro-low", "claude-sonnet-5-5-high", "claude-sonnet-5-5-medium", "claude-sonnet-5-5-low", "claude-sonnet-5-5", "claude-sonnet-5-5-max", "claude-opus-5-5-high", "claude-opus-5-5-medium", "claude-opus-5-5-low", "claude-opus-5-5", "claude-opus-5-5-max", "claude-sonnet-4-6", "claude-opus-4-6-thinking", "gpt-oss-120b-medium", "gemini-3.1-flash-image"},
	"alicode":           {"qwen3.5-plus", "kimi-k2.5", "glm-5", "MiniMax-M2.5", "qwen3-max-2026-01-23", "qwen3-coder-next", "qwen3-coder-plus", "glm-4.7"},
	"alicode-intl":      {"qwen3.5-plus", "kimi-k2.5", "glm-5", "MiniMax-M2.5", "qwen3-coder-next", "qwen3-coder-plus", "glm-4.7"},
	"alims-intl":        {"qwen3.5-plus", "kimi-k2.5", "glm-5", "MiniMax-M2.5", "qwen3-coder-next", "qwen3-coder-plus", "glm-4.7"},
	"alitp-intl":        {"auto", "qwen4-max", "qwen4-max-preview", "qwen3.8-max", "qwen3.8-max-preview", "qwen3.8-flash", "qwen3.7-max", "qwen3.7-plus", "qwen3.6-flash", "glm-5.3", "glm-5.2", "deepseek-v4-pro", "deepseek-v4-pro-0813", "deepseek-v4-flash-0731", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017"},
	"autoclaw":          {"zai_auto", "zai_auto-fast", "zai_glm-x-preview", "zaicoding_glm-5.3", "zai_glm-5.3-flash", "zai_glm-5.3-flashx-legal"},
	"qwencloud":         {"auto", "qwen4-max", "qwen4-max-preview", "qwen3.8-max", "qwen3.8-flash", "qwen3.7-max", "qwen3.7-plus", "qwen3.6-flash", "glm-5.3", "glm-5.2", "deepseek-v4-pro", "deepseek-v4-pro-0813", "deepseek-v4-flash-0731", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017"},
	"agy-acp":           {"gemini-helium-xhigh", "gemini-helium-high", "gemini-helium-medium", "gemini-helium-low", "gemini-helium", "gemini-4-carbon-high", "gemini-4-carbon-medium", "gemini-4-carbon-low", "gemini-4-carbon", "gemini-4-argon-high", "gemini-4-argon-medium", "gemini-4-argon-low", "gemini-4-argon", "gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-hydrogen", "gemini-4-neon-xhigh", "gemini-4-neon-high", "gemini-4-neon-medium", "gemini-4-neon-low", "gemini-4-neon", "gemini-3.8-flash-high", "gemini-3.8-flash-medium", "gemini-3.8-flash-low", "gemini-3.8-flash", "gemini-3.7-flash-high", "gemini-3.7-flash-medium", "gemini-3.7-flash-low", "gemini-3.1-pro-high", "gemini-pro-agent", "gemini-3.1-pro-low", "claude-sonnet-5-5-high", "claude-sonnet-5-5-medium", "claude-sonnet-5-5-low", "claude-sonnet-5-5", "claude-sonnet-5-5-max", "claude-opus-5-5-high", "claude-opus-5-5-medium", "claude-opus-5-5-low", "claude-opus-5-5", "claude-opus-5-5-max", "claude-sonnet-4-6", "claude-opus-4-6-thinking", "gpt-oss-120b-medium", "gpt-oss-120b", "claude-sonnet", "claude-opus"},
	"anthropic":         {"claude-sonnet-4-20250514", "claude-opus-4-20250514", "claude-3-5-sonnet-20241022"},
	"antigravity":       {"gemini-helium-xhigh", "gemini-helium-high", "gemini-helium-medium", "gemini-helium-low", "gemini-helium", "gemini-4-carbon-high", "gemini-4-carbon-medium", "gemini-4-carbon-low", "gemini-4-carbon", "gemini-4-argon-high", "gemini-4-argon-medium", "gemini-4-argon-low", "gemini-4-argon", "gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-hydrogen", "gemini-4-neon-xhigh", "gemini-4-neon-high", "gemini-4-neon-medium", "gemini-4-neon-low", "gemini-4-neon", "gemini-3.8-flash-high", "gemini-3.8-flash-medium", "gemini-3.8-flash-low", "gemini-3.8-flash", "gemini-3.7-flash-high", "gemini-3.7-flash-medium", "gemini-3.7-flash-low", "gemini-3.6-flash-high", "gemini-3.6-flash-medium", "gemini-3.6-flash-low", "gemini-3.1-pro-high", "gemini-pro-agent", "gemini-3.1-pro-low", "claude-sonnet-5-5-high", "claude-sonnet-5-5-medium", "claude-sonnet-5-5-low", "claude-sonnet-5-5", "claude-sonnet-5-5-max", "claude-opus-5-5-high", "claude-opus-5-5-medium", "claude-opus-5-5-low", "claude-opus-5-5", "claude-opus-5-5-max", "claude-sonnet-4-6", "claude-opus-4-6-thinking", "gpt-oss-120b-medium", "gemini-3.1-flash-image"},
	"api-airforce":      {"gpt-oss-120b", "gpt-oss-20b", "kimi-k2.7-code"},
	"ark":               {"Doubao-Seed-2.0-Code", "Doubao-Seed-2.0-pro", "Doubao-Seed-2.0-lite", "Doubao-Seed-Code", "DeepSeek-V4-Flash", "DeepSeek-V4-Pro", "GLM-5.1", "MiniMax-M2.7", "Kimi-K2.6"},
	"assemblyai":        {"universal-3-pro", "universal-2", "best", "nano"},
	"baidu":             {"deepseek-v4-pro", "deepseek-v4-flash", "glm-5.2", "glm-5.1", "kimi-k2.6", "qwen3.5-397b-a17b", "qwen3.5-27b"},
	"bazaarlink":        {"auto:free", "claude-opus-4.7", "claude-sonnet-4.6", "claude-haiku-4.5", "gpt-5.5", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "grok-4.3", "grok-4.20", "gemini-3.1-pro-preview", "gemini-3-flash-preview", "gemini-3.1-flash-lite-preview", "kimi-k2.6", "kimi-k2.5", "glm-5.1", "glm-5", "mimo-v2.5-pro", "mimo-v2.5", "minimax-m3", "minimax-m2.7", "minimax-m2.5", "qwen3.6-plus", "nemotron-3-super-120b-a12b"},
	"bedrock":           {"us.anthropic.claude-opus-5", "us.anthropic.claude-sonnet-5", "us.anthropic.claude-fable-5", "us.anthropic.claude-opus-4-8", "us.anthropic.claude-opus-4-7", "us.anthropic.claude-sonnet-4-6", "us.anthropic.claude-opus-4-5-20251101-v1:0", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "us.anthropic.claude-opus-4-1-20250805-v1:0", "us.anthropic.claude-sonnet-4-20250514-v1:0", "us.anthropic.claude-3-haiku-20240307-v1:0"},
	"bedrock-xai":       {"us.xai.grok-4.6", "global.xai.grok-4.6"},
	"br":                {"us.anthropic.claude-opus-5", "us.anthropic.claude-sonnet-5", "us.anthropic.claude-fable-5", "us.anthropic.claude-opus-4-8", "us.anthropic.claude-opus-4-7", "us.anthropic.claude-sonnet-4-6", "us.anthropic.claude-opus-4-5-20251101-v1:0", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "us.anthropic.claude-opus-4-1-20250805-v1:0", "us.anthropic.claude-sonnet-4-20250514-v1:0", "us.anthropic.claude-3-haiku-20240307-v1:0"},
	"brx":               {"us.xai.grok-4.6", "global.xai.grok-4.6"},
	"bb":                {"claude-fable-5", "claude-opus-4.8", "claude-sonnet-4.6", "gpt-5.5", "gpt-5.4-pro", "gpt-5.4", "gpt-5.3-codex", "gpt-5.4-nano", "deepseek-v4-flash", "grok-4.3"},
	"bfl":               {"flux-pro-1.1", "flux-pro-1.1-ultra", "flux-pro", "flux-dev", "flux-kontext-pro", "flux-kontext-max"},
	"black-forest-labs": {"flux-pro-1.1", "flux-pro-1.1-ultra", "flux-pro", "flux-dev", "flux-kontext-pro", "flux-kontext-max"},
	"blackbox":          {"claude-fable-5", "claude-opus-4.8", "claude-sonnet-4.6", "gpt-5.5", "gpt-5.4-pro", "gpt-5.4", "gpt-5.3-codex", "gpt-5.4-nano", "deepseek-v4-flash", "grok-4.3"},
	"bluesminds":        {"gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano", "claude-sonnet-4-5", "claude-haiku-4-5", "gemini-2.0-flash", "gemini-2.0-flash-exp", "qwen-turbo", "kimi-k2", "kimi-k2-thinking", "glm-4.7", "minimax-m2.5", "claude-opus-4-5", "gemini-2.5-pro"},
	"bm":                {"gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano", "claude-sonnet-4-5", "claude-haiku-4-5", "gemini-2.0-flash", "gemini-2.0-flash-exp", "qwen-turbo", "kimi-k2", "kimi-k2-thinking", "glm-4.7", "minimax-m2.5", "claude-opus-4-5", "gemini-2.5-pro"},
	"bpm":               {"seed-2-0-pro-260328", "seed-2-0-code-preview-260328", "seed-2-0-mini-260215", "seed-2-0-lite-260228", "kimi-k2-thinking-251104", "glm-4-7-251222", "gpt-oss-120b-250805"},
	"byteplus":          {"seed-2-0-pro-260328", "seed-2-0-code-preview-260328", "seed-2-0-mini-260215", "seed-2-0-lite-260228", "kimi-k2-thinking-251104", "glm-4-7-251222", "gpt-oss-120b-250805"},
	"bzl":               {"auto:free", "claude-opus-4.7", "claude-sonnet-4.6", "claude-haiku-4.5", "gpt-5.5", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "grok-4.3", "grok-4.20", "gemini-3.1-pro-preview", "gemini-3-flash-preview", "gemini-3.1-flash-lite-preview", "kimi-k2.6", "kimi-k2.5", "glm-5.1", "glm-5", "mimo-v2.5-pro", "mimo-v2.5", "minimax-m3", "minimax-m2.7", "minimax-m2.5", "qwen3.6-plus", "nemotron-3-super-120b-a12b"},
	"cbai":              {"glm-5.2", "glm-5.1", "glm-5.0", "glm-5.0-turbo", "glm-5v-turbo", "glm-4.7", "minimax-m3", "minimax-m2.7", "kimi-k2.7", "kimi-k2.6", "kimi-k2.5", "hy3-preview", "deepseek-v4-pro", "deepseek-v4.1-flash", "deepseek-v3-2-volc"},
	"cbcn":              {"glm-5.2", "glm-5.1", "glm-5v-turbo", "minimax-m3", "kimi-k2.7", "kimi-k2.6", "hy3", "hy4-preview", "glm-5.3", "glm-5.3-flash", "kimi-k3-1", "kimi-k2.8-preview", "deepseek-v4-pro", "deepseek-v4.1-flash"},
	"cc":                {"claude-fable-5-2", "claude-opus-5-6", "claude-opus-5-5", "claude-opus-5", "claude-fable-5", "claude-sonnet-5-6", "claude-sonnet-5-5", "claude-sonnet-5", "claude-haiku-5-5", "claude-haiku-4-5-20251001"},
	"cerebras":          {"gpt-oss-120b", "zai-glm-4.7", "llama-3.3-70b", "llama-4-scout-17b-16e-instruct", "qwen-3-235b-a22b-instruct-2507", "qwen-3-32b"},
	"cf":                {"@cf/cloudflare/clef", "@cf/cloudflare/clef-omni", "@cf/cloudflare/clef-flash", "@cf/cloudflare/clairic", "@cf/meta/llama-3.1-8b-instruct-awq", "@cf/mistralai/mistral-small-3.1-24b-instruct", "@cf/meta/llama-3.3-70b-instruct-fp8-fast", "@cf/moonshotai/kimi-k2.5", "@cf/zai-org/glm-4.7-flash", "@cf/qwen/qwen2.5-coder-32b-instruct", "@cf/black-forest-labs/flux-2-klein-9b", "@cf/black-forest-labs/flux-2-klein-4b", "@cf/black-forest-labs/flux-2-dev", "@cf/leonardo/lucid-origin", "@cf/leonardo/phoenix-1.0", "@cf/black-forest-labs/flux-1-schnell", "@cf/meta/llama-4-scout-17b-16e-instruct", "@cf/deepseek-ai/deepseek-v4.1-flash-1017", "@cf/google/gemma-4-26b-a4b-it", "@cf/zai-org/glm-5.3", "@cf/openai/gpt-oss-120b", "@cf/openai/gpt-oss-20b", "@cf/qwen/qwen3.8-27b"},

	"cl":            {"anthropic/claude-opus-4.7", "anthropic/claude-sonnet-4.6", "anthropic/claude-opus-4.6", "openai/gpt-5.3-codex", "openai/gpt-5.4", "google/gemini-3.1-pro-preview", "google/gemini-3.1-flash-lite-preview", "kwaipilot/kat-coder-pro"},
	"claude":        {"claude-fable-5-2", "claude-opus-5-6", "claude-opus-5-5", "claude-opus-5", "claude-fable-5", "claude-sonnet-5-6", "claude-sonnet-5-5", "claude-sonnet-5", "claude-haiku-5-5", "claude-haiku-4-5-20251001"},
	"cline":         {"anthropic/claude-opus-4.7", "anthropic/claude-sonnet-4.6", "anthropic/claude-opus-4.6", "openai/gpt-5.3-codex", "openai/gpt-5.4", "google/gemini-3.1-pro-preview", "google/gemini-3.1-flash-lite-preview", "kwaipilot/kat-coder-pro"},
	"clinepass":     {"cline-pass/glm-5.2", "cline-pass/kimi-k2.7-code", "cline-pass/kimi-k2.6", "cline-pass/deepseek-v4-pro", "cline-pass/deepseek-v4-flash", "cline-pass/mimo-v2.5", "cline-pass/mimo-v2.5-pro", "cline-pass/minimax-m3", "cline-pass/qwen3.7-max", "cline-pass/qwen3.7-plus"},
	"cloudflare-ai": {"@cf/cloudflare/clef", "@cf/cloudflare/clef-omni", "@cf/cloudflare/clef-flash", "@cf/cloudflare/clairic", "@cf/meta/llama-3.1-8b-instruct-awq", "@cf/mistralai/mistral-small-3.1-24b-instruct", "@cf/meta/llama-3.3-70b-instruct-fp8-fast", "@cf/moonshotai/kimi-k2.5", "@cf/zai-org/glm-4.7-flash", "@cf/qwen/qwen2.5-coder-32b-instruct", "@cf/black-forest-labs/flux-2-klein-9b", "@cf/black-forest-labs/flux-2-klein-4b", "@cf/black-forest-labs/flux-2-dev", "@cf/leonardo/lucid-origin", "@cf/leonardo/phoenix-1.0", "@cf/black-forest-labs/flux-1-schnell", "@cf/meta/llama-4-scout-17b-16e-instruct", "@cf/deepseek-ai/deepseek-v4.1-flash-1017", "@cf/google/gemma-4-26b-a4b-it", "@cf/zai-org/glm-5.3", "@cf/openai/gpt-oss-120b", "@cf/openai/gpt-oss-20b", "@cf/qwen/qwen3.8-27b"},

	"cmc": {"deepseek/deepseek-v4-pro", "deepseek/deepseek-v4-flash", "moonshotai/Kimi-K3.1-Pro", "moonshotai/Kimi-K2.7-Code", "moonshotai/Kimi-K2.7-Code-Highspeed", "moonshotai/Kimi-K2.6", "moonshotai/Kimi-K2.5", "zai-org/GLM-5.4", "zai-org/GLM-5.2", "zai-org/GLM-5.2-Fast", "zai-org/GLM-5.1", "zai-org/GLM-5", "MiniMaxAI/MiniMax-M3", "MiniMaxAI/MiniMax-M2.7", "MiniMaxAI/MiniMax-M2.5", "xiaomi/mimo-v2.5-pro", "xiaomi/mimo-v2.5", "Qwen/Qwen3.6-Max-Preview", "Qwen/Qwen3.6-Plus", "Qwen/Qwen3.7-Max", "Qwen/Qwen3.7-Plus", "stepfun/Step-3.7-Flash", "stepfun/Step-3.5-Flash", "nvidia/nemotron-3-ultra-550b-a55b", "google/gemini-4-carbon", "claude-fable-5-2"},
	// glm-5v-turbo / kimi-k2.7 / kimi-k2.6 are absent from the 2026-09-30
	// server snapshot (upstream #4614 drops them) but stay seeded here: an
	// unmerged PR is no reason to make a shipped model unroutable, and the
	// thinking-level parity fixture is captured from a tag where they exist.
	"codebuddy-cn":   {"glm-5.2", "glm-5.1", "glm-5v-turbo", "minimax-m3", "kimi-k2.7", "kimi-k2.6", "hy3", "hy4-preview", "glm-5.3", "glm-5.3-flash", "kimi-k3-1", "kimi-k2.8-preview", "deepseek-v4-pro", "deepseek-v4.1-flash"},
	"codebuddy-intl": {"glm-5.2", "glm-5.1", "glm-5.0", "glm-5.0-turbo", "glm-5v-turbo", "glm-4.7", "minimax-m3", "minimax-m2.7", "kimi-k2.7", "kimi-k2.6", "kimi-k2.5", "hy3-preview", "deepseek-v4-pro", "deepseek-v4.1-flash", "deepseek-v3-2-volc"},
	// ChatGPT (plan) — the SIWC Responses-API roster (upstream decolua/9router
	// 91c02d64, providers/registry/chatgpt.js). Same OpenAI model family as
	// codex but a different endpoint and quota; the ids are seeded here, not
	// imported from the codex list, so a codex-side removal never strands a
	// plan connection. WorkBuddy publishes no static catalogue: its roster is
	// discovered per account from /v3/config, so it carries no seed entry.
	"chatgpt": {"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-sol", "gpt-6-astra", "gpt-6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"},
	// gpt-5.5 / gpt-5.5-review / gpt-5.4 / gpt-5.4-mini / gpt-5.3-codex-spark, gpt-daybreak-blue-latest, and image variants removed:
	// absent from backend-api/codex/models for ChatGPT accounts, so they answer HTTP 400 (#4202, #4848).
	// The [1m] ids are the extended-context variants; they map to their base id upstream via `upstreamModelId`.
	"codex":          {"gpt-6.3-astra", "gpt-6.3-astra[1m]", "gpt-6.2-sol", "gpt-6.2-sol[1m]", "gpt-6.2-astra", "gpt-6.2-astra[1m]", "gpt-6.1-sol", "gpt-6-astra", "gpt-6-astra[1m]", "gpt-6-sol", "gpt-6-sol[1m]", "gpt-6-luna", "gpt-6-luna[1m]", "gpt-5.6-sol", "gpt-5.6-sol[1m]", "gpt-5.6-sol-review", "gpt-5.6-terra", "gpt-5.6-terra[1m]", "gpt-5.6-terra-review", "gpt-5.6-luna", "gpt-5.6-luna[1m]", "gpt-5.6-luna-review", "gpt-reserve", "codex-auto-review", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst", "gpt-image-2.5", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2", "gpt-image-1.5", "gpt-5.6-sol-image", "gpt-5.6-terra-image", "gpt-5.6-luna-image", "transcribe"},
	"cohere":         {"command-r-plus-08-2024", "command-r-08-2024", "command-a-03-2025"},
	"comfyui":        {"flux-dev", "sdxl"},
	"tokenharbor":    {"claude-opus-5.5", "claude-sonnet-5", "gpt-6-astra", "gpt-6-sol", "grok-4.7", "mimo-v2.6-flash:free", "mimo-v2.5:free", "qwen3.8-flash:free", "deepseek-v4.1-flash:free", "deepseek-v4-flash:free"},
	"dahl":           {"zai-org/GLM-5.3-Flash", "deepseek-ai/DeepSeek-V4-Flash-0731", "MiniMaxAI/MiniMax-M2.7"},
	"daoxe":          {"claude-sonnet-4-6", "claude-opus-4-8", "claude-haiku-4-5-20251001", "gpt-5.5", "gpt-5.4", "gemini-3.1-pro-preview", "grok-4.5", "grok-4.3", "kimi-k2.5"},
	"dx":             {"claude-sonnet-4-6", "claude-opus-4-8", "claude-haiku-4-5-20251001", "gpt-5.5", "gpt-5.4", "gemini-3.1-pro-preview", "grok-4.5", "grok-4.3", "kimi-k2.5"},
	"atria":          {"Atria-Dawn-Preview"},
	"commandcode":    {"deepseek/deepseek-v4-pro", "deepseek/deepseek-v4-flash", "moonshotai/Kimi-K3.1-Pro", "moonshotai/Kimi-K2.7-Code", "moonshotai/Kimi-K2.7-Code-Highspeed", "moonshotai/Kimi-K2.6", "moonshotai/Kimi-K2.5", "zai-org/GLM-5.4", "zai-org/GLM-5.2", "zai-org/GLM-5.2-Fast", "zai-org/GLM-5.1", "zai-org/GLM-5", "MiniMaxAI/MiniMax-M3", "MiniMaxAI/MiniMax-M2.7", "MiniMaxAI/MiniMax-M2.5", "xiaomi/mimo-v2.5-pro", "xiaomi/mimo-v2.5", "Qwen/Qwen3.6-Max-Preview", "Qwen/Qwen3.6-Plus", "Qwen/Qwen3.7-Max", "Qwen/Qwen3.7-Plus", "stepfun/Step-3.7-Flash", "stepfun/Step-3.5-Flash", "nvidia/nemotron-3-ultra-550b-a55b", "google/gemini-4-carbon", "claude-fable-5-2"},
	"commandcode-go": {"deepseek/deepseek-v4-pro", "deepseek/deepseek-v4-flash", "moonshotai/Kimi-K3.1-Pro", "moonshotai/Kimi-K2.7-Code", "moonshotai/Kimi-K2.7-Code-Highspeed", "moonshotai/Kimi-K2.6", "moonshotai/Kimi-K2.5", "zai-org/GLM-5.4", "zai-org/GLM-5.2", "zai-org/GLM-5.2-Fast", "zai-org/GLM-5.1", "zai-org/GLM-5", "MiniMaxAI/MiniMax-M3", "MiniMaxAI/MiniMax-M2.7", "MiniMaxAI/MiniMax-M2.5", "xiaomi/mimo-v2.5-pro", "xiaomi/mimo-v2.5", "Qwen/Qwen3.6-Max-Preview", "Qwen/Qwen3.6-Plus", "Qwen/Qwen3.7-Max", "Qwen/Qwen3.7-Plus", "stepfun/Step-3.7-Flash", "stepfun/Step-3.5-Flash", "nvidia/nemotron-3-ultra-550b-a55b"},
	"cu":             {"default", "grok-4.7", "grok-4.6", "grok-4.5", "grok-4", "grok-3", "grok-composer-2.5", "grok-composer-2", "claude-4.5-opus-high-thinking", "claude-4.5-opus-high", "claude-4.5-sonnet-thinking", "claude-4.5-sonnet", "claude-4.5-haiku", "claude-4.5-opus", "gpt-5.2-codex", "claude-4.6-opus-max", "claude-4.6-sonnet-medium-thinking", "kimi-k2.5", "gemini-3-flash-preview", "gpt-5.2", "gpt-5.3-codex"},
	"cursor":         {"default", "grok-4.7", "grok-4.6", "grok-4.5", "grok-4", "grok-3", "grok-composer-2.5", "grok-composer-2", "claude-4.5-opus-high-thinking", "claude-4.5-opus-high", "claude-4.5-sonnet-thinking", "claude-4.5-sonnet", "claude-4.5-haiku", "claude-4.5-opus", "gpt-5.2-codex", "claude-4.6-opus-max", "claude-4.6-sonnet-medium-thinking", "kimi-k2.5", "gemini-3-flash-preview", "gpt-5.2", "gpt-5.3-codex"},
	"cx":             {"gpt-6.3-astra", "gpt-6.3-astra[1m]", "gpt-6.2-sol", "gpt-6.2-sol[1m]", "gpt-6.2-astra", "gpt-6.2-astra[1m]", "gpt-6.1-sol", "gpt-6-astra", "gpt-6-astra[1m]", "gpt-6-sol", "gpt-6-sol[1m]", "gpt-6-luna", "gpt-6-luna[1m]", "gpt-5.6-sol", "gpt-5.6-sol[1m]", "gpt-5.6-sol-review", "gpt-5.6-terra", "gpt-5.6-terra[1m]", "gpt-5.6-terra-review", "gpt-5.6-luna", "gpt-5.6-luna[1m]", "gpt-5.6-luna-review", "gpt-reserve", "codex-auto-review", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst", "gpt-image-2.5", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2", "gpt-image-1.5", "gpt-5.6-sol-image", "gpt-5.6-terra-image", "gpt-5.6-luna-image", "transcribe"},
	"deepgram":       {"nova-3", "nova-2", "whisper-large", "nova"},
	"deepseek":       {"deepseek-v4-pro", "deepseek-v4-pro-max", "deepseek-v4-pro-none", "deepseek-v4.1-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-flash", "deepseek-chat", "deepseek-reasoner"},
	// deepseek-web mirrors OmniRoute
	// open-sse/config/providers/registry/deepseek/web/index.ts. These ids belong
	// to the web site's own catalogue and are deliberately not merged into the
	// API-key `deepseek` row above: a request naming one of them must reach the
	// browser-login provider, never the API-key one.
	"deepseek-web": {"deepseek-v4-pro", "deepseek-v4-pro-think", "deepseek-v4-pro-search", "deepseek-v4-pro-think-search", "deepseek-v4-flash", "deepseek-v4-flash-think", "deepseek-v4-flash-search", "deepseek-v4-flash-think-search", "deepseek-chat", "deepseek-reasoner", "DeepSeek-R1", "DeepSeek-R1-Search", "DeepSeek-V3.2", "DeepSeek-Search"},
	"hcnsec": {
		"auto",
		"DeepSeek-V4-Flash",
		"DeepSeek-V4-Pro",
		"DeepSeek-V4.1-Flash",
		"glm-5.3",
		"glm-5.3-flash",
		"MiMo-V2.6-Flash",
		"MiniCPM-V-4.7-35B-A3B",
		"MiniMax-M3.1-Flash",
		"Qwen3-Embedding-8B",
		"Qwen3.8-27B",
		"Qwen3.8-Flash-Next",
		"sensenova-6.8-flash-lite",
		"sensenova-u1.5-lite",
		"step-5-preview",
		"stepaudio-2.5-asr",
		"stepaudio-2.5-chat",
		"stepaudio-2.5-realtime",
		"stepaudio-2.5-tts",
	},
	"hc": {
		"auto",
		"DeepSeek-V4-Flash",
		"DeepSeek-V4-Pro",
		"DeepSeek-V4.1-Flash",
		"glm-5.3",
		"glm-5.3-flash",
		"MiMo-V2.6-Flash",
		"MiniCPM-V-4.7-35B-A3B",
		"MiniMax-M3.1-Flash",
		"Qwen3-Embedding-8B",
		"Qwen3.8-27B",
		"Qwen3.8-Flash-Next",
		"sensenova-6.8-flash-lite",
		"sensenova-u1.5-lite",
		"step-5-preview",
		"stepaudio-2.5-asr",
		"stepaudio-2.5-chat",
		"stepaudio-2.5-realtime",
		"stepaudio-2.5-tts",
	},
	"sumopod":     {"MiniMax-M2.7-highspeed", "MiniMax-M3", "MiniMax-M3.1-Flash-Preview", "claude-fable-5-1", "claude-haiku-4-5", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-5", "deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-0731:netra", "deepseek-v4-flash-vision-exp", "deepseek-v4-pro", "deepseek-v4.1-flash:netra", "gemini/gemini-3-flash-preview", "gemini/gemini-3.1-flash-lite", "gemini/gemini-3.1-pro-preview", "gemini/gemini-3.5-flash", "gemini/gemini-3.5-flash-lite", "gemini/gemini-3.7-flash", "gemini/gemini-3.8-flash", "glm-5", "glm-5-turbo", "glm-5.1", "glm-5.2", "glm-5.3-flash", "glm-5v-turbo", "gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano", "gpt-4o", "gpt-4o-mini", "gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "gpt-5.6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-6-luna", "grok-4.7", "hy3", "kimi-k3", "mimo-v2.5", "mimo-v2.5-pro", "mimo-v2.6-flash", "mimo-v2.6-pro", "mimo-v2.6-pro-ultraspeed", "qwen3.6-flash", "qwen3.7-flash-2026-07-15", "qwen3.7-max", "qwen3.7-plus", "qwen3.8-flash", "qwen3.8-max", "seed-2-0-code", "seed-2-0-lite", "seed-2-0-mini", "seed-2-0-pro"},
	"dg":          {"nova-3", "nova-2", "whisper-large", "nova"},
	"ds":          {"deepseek-v4-pro", "deepseek-v4-pro-max", "deepseek-v4-pro-none", "deepseek-v4.1-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-flash", "deepseek-chat", "deepseek-reasoner"},
	"fal":         {"fal-ai/flux/schnell", "fal-ai/flux/dev", "fal-ai/flux-pro/v1.1", "fal-ai/flux-pro/v1.1-ultra", "fal-ai/recraft-v3", "fal-ai/ideogram/v2", "fal-ai/stable-diffusion-v35-large"},
	"fal-ai":      {"fal-ai/flux/schnell", "fal-ai/flux/dev", "fal-ai/flux-pro/v1.1", "fal-ai/flux-pro/v1.1-ultra", "fal-ai/recraft-v3", "fal-ai/ideogram/v2", "fal-ai/stable-diffusion-v35-large"},
	"featherless": {"deepseek-ai/DeepSeek-V4-Pro", "deepseek-ai/DeepSeek-V4-Flash", "zai-org/GLM-5.2", "zai-org/GLM-5.1", "moonshotai/Kimi-K2.7-Code", "moonshotai/Kimi-K2.6", "moonshotai/Kimi-K2.5"},
	"fireworks":   {"accounts/fireworks/models/deepseek-v3p1", "accounts/fireworks/models/llama-v3p3-70b-instruct", "accounts/fireworks/models/qwen3-235b-a22b", "nomic-ai/nomic-embed-text-v1.5"},
	"fl":          {"deepseek-ai/DeepSeek-V4-Pro", "deepseek-ai/DeepSeek-V4-Flash", "zai-org/GLM-5.2", "zai-org/GLM-5.1", "moonshotai/Kimi-K2.7-Code", "moonshotai/Kimi-K2.6", "moonshotai/Kimi-K2.5"},
	// Free-pi seeds exactly one id — the one its CLI defaults to
	// (MODEL_ID in free-pi-cli src/provider.ts).
	"free-pi": {"deepseek/deepseek-v4-flash"},
	"fp":      {"deepseek/deepseek-v4-flash"},
	"freepi":  {"deepseek/deepseek-v4-flash"},
	// ElevenLabs declares one catalogue for both service kinds, so the STT ids
	// sit beside the TTS ones (open-sse/providers/registry/elevenlabs.js models[]).
	"fish-audio": {"s2.1-pro-free", "s2.1-pro", "s2-pro", "s1"},
	"fish":       {"s2.1-pro-free", "s2.1-pro", "s2-pro", "s1"},
	"elevenlabs": {"eleven_v4", "eleven_v4_turbo", "eleven_flash_v2_5", "eleven_flash_v2", "eleven_multilingual_v2", "eleven_v3", "scribe_v1", "scribe_v2", "scribe_v3"},
	"el":         {"eleven_v4", "eleven_v4_turbo", "eleven_flash_v2_5", "eleven_flash_v2", "eleven_multilingual_v2", "eleven_v3", "scribe_v1", "scribe_v2", "scribe_v3"},
	"gc":         {"gemini-4-hydrogen", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-argon", "gemini-3.1-pro-preview", "gemini-3-pro-preview", "gemini-3-flash-preview", "gemini-3.1-flash-lite-preview", "gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite"},
	"gcli":       {"grok-build", "grok-4.7", "grok-4.5", "grok-4.5-high", "grok-4.5-medium", "grok-4.5-low"},
	// Helium and Hydrogen tiers below are one backend id per effort on Antigravity;
	// the native Gemini API (this provider) serves only the bare id, and a tier id
	// answers 404 "not found for API version v1main" (verified live).
	"gemini": {"gemini-helium", "gemini-4-hydrogen", "gemini-4-argon", "gemini-3.8-flash", "gemini-3.8-flash-tts", "gemini-3.8-flash-lite-tts", "gemini-3.7-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite", "gemini-3.1-pro-preview", "gemini-3.1-flash-lite-preview", "gemini-3-flash-preview", "gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite", "gemma-4-31b-it", "gemini-embedding-2-preview", "gemini-embedding-001", "text-embedding-005", "text-embedding-004", "gemini-3.1-flash-image-preview", "gemini-3-pro-image-preview", "gemini-2.5-flash-image", "gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite", "gemini-2.0-flash", "gemini-2.5-flash-native-audio-preview-09-17", "gemini-3.5-transcribe-live", "gemini-3.1-flash-tts-preview", "gemini-2.5-flash-preview-tts", "gemini-2.5-pro-preview-tts", "embedding-001"},
	// Google AI Ultra plan (upstream decolua/9router a8dada61 registry models[]).
	// The plan answers the Gemini 4 hydrogen/neon/carbon line plus both
	// Flash-Lite spellings: the versioned gemini-3.5-flash-lite and the
	// unversioned gemini-flash-lite-latest alias that tracks the newest
	// Flash-Lite (d661a58a).
	"gaip":           {"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon", "gemini-3.5-flash-lite", "gemini-flash-lite-latest"},
	"google-ai-plan": {"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon", "gemini-3.5-flash-lite", "gemini-flash-lite-latest"},
	"gemini-cli":     {"gemini-4-hydrogen", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-argon", "gemini-3.1-pro-preview", "gemini-3-pro-preview", "gemini-3-flash-preview", "gemini-3.1-flash-lite-preview", "gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite"},
	// gemini-web lists both naming forms the site's own registry produces, so a
	// request written either way resolves. The registry names a model after its
	// category ("Pro", "Flash", "Argon") and its display label carries the
	// version ("3.1 Pro", "4 Argon"), so the same model is reachable as
	// gemini-argon and as gemini-4-argon. Both are catalogued rather than one
	// plus an alias table: the version moves with every release and would have
	// to be re-typed here each time, while the category does not.
	//
	// Which of these a session can actually be served is decided live, not here:
	// an anonymous session reaches the Flash-Lite entry only, and the executor
	// refuses a request for a model the session does not offer rather than
	// letting the site substitute another and file it under the requested name.
	"gemini-web": {
		"gemini-image",
		"gemini-3.1-pro", "gemini-3.7-flash", "gemini-3.1-flash-lite",
		"gemini-pro", "gemini-flash", "gemini-flash-lite", "gemini-argon",
		"gemini-3-pro", "gemini-4-argon",
	},
	"gh":                  {"gpt-5-mini", "gpt-5.3-codex", "gpt-5.4", "gpt-5.4-mini", "gpt-5.5", "gpt-5.6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-6-astra", "gpt-6-luna", "gpt-6-sol", "gpt-6.1-sol", "claude-fable-5", "claude-haiku-4.5", "claude-haiku-5.5", "claude-opus-4.8", "claude-opus-4.8-fast", "claude-opus-5", "claude-opus-5.5", "claude-sonnet-4.6", "claude-sonnet-5", "claude-sonnet-5.5", "gemini-3.7-flash", "gemini-3.8-flash", "gemini-4-argon", "gemini-4-hydrogen", "kimi-k3", "mai-code-1.1-flash", "text-embedding-3-small", "text-embedding-ada-002"},
	"github":              {"gpt-5-mini", "gpt-5.3-codex", "gpt-5.4", "gpt-5.4-mini", "gpt-5.5", "gpt-5.6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-6-astra", "gpt-6-luna", "gpt-6-sol", "gpt-6.1-sol", "claude-fable-5", "claude-haiku-4.5", "claude-haiku-5.5", "claude-opus-4.8", "claude-opus-4.8-fast", "claude-opus-5", "claude-opus-5.5", "claude-sonnet-4.6", "claude-sonnet-5", "claude-sonnet-5.5", "gemini-3.7-flash", "gemini-3.8-flash", "gemini-4-argon", "gemini-4-hydrogen", "kimi-k3", "mai-code-1.1-flash", "text-embedding-3-small", "text-embedding-ada-002"},
	"glm":                 {"glm-5.4", "glm-5.3", "glm-5.3-flash", "glm-5.2", "glm-5.1", "glm-5-turbo", "glm-5", "glm-4.7", "glm-4.6v"},
	"glm-cn":              {"glm-5.4", "glm-5.3", "glm-5.3-flash", "glm-5.2", "glm-5.1", "glm-5-turbo", "glm-5", "glm-4.7", "glm-4.6v", "glm-4.6", "glm-4.5-air"},
	"grok-cli":            {"grok-build", "grok-4.7", "grok-4.5", "grok-4.5-high", "grok-4.5-medium", "grok-4.5-low"},
	"totu-ai":             {"openai/gpt-5", "anthropic/claude-opus-4.8", "google/gemini-3.6-flash"},
	"nodecode":            {"nodecode-cyber-v1"},
	"atlara":              {"DeepSeek-V4.1-Flash", "GLM-5.3"},
	"kado":                {"kado"},
	"hopscotch":           {"z-ai/glm-5.3", "google-aistudio/gemini-4-neon"},
	"sidehop":             {"deepseek-v4.1-flash-1214", "kimi-k3.1-pro", "deepseek-v4.1-flash", "deepseek-v4-pro", "deepseek-v3.2", "deepseek-v4.1-flash-1017", "kimi-k3", "glm-5.4", "glm-5.3", "glm-5.3-flash", "minimax-m3.1-flash", "muse-ember-1.1", "mistral-5-flash", "muse-glimmer-1.5", "gpt-oss-120b", "gpt-oss-20b", "qwen3.5-9b", "qwen3-235b-a22b-2507", "qwen4-35b-a3b", "gemma-4-31b", "gemma-4-26b-a4b", "deepseek-v4.1-flash-uncensored", "glm-5.3-flash-uncensored", "abliterated-large-flash-v2", "abliterated-large-v2", "abliterated-large-flash", "deepseek-v4.1-flash-1017-uncensored", "qwen3.6-plus-uncensored", "gemma-4-26b-a4b-uncensored", "glm-4.7-flash-heretic", "venice-uncensored-1.2", "venice-uncensored-role-play", "kimi-k3.1-pro-abliterated"},
	"martllm":             {"deepseek/deepseek-v4.1-flash", "z-ai/glm-5.3"},
	"trustedrouter":       {"deepseek/deepseek-v4-flash", "deepseek/deepseek-v4.1-flash", "anthropic/claude-opus-5.6", "anthropic/claude-sonnet-5.6", "openai/gpt-5.6-sol", "openai/gpt-5.4-mini", "google/gemini-3.8-flash", "z-ai/glm-5.4", "moonshotai/kimi-k3.1-pro", "qwen/qwen3.8-max", "minimax/minimax-m4"},
	"scrokroad":           {"deepseek-v4.1-flash", "glm-5.3-flash-uncensored", "glm-5.4-uncensored", "kimi-k3.1-pro"},
	"uc-web":              {"seedream-v4.5", "seedream-v5", "seedream-v5-flash", "nano-banana-pro-ultra", "nano-banana-pro", "nano-banana", "nano-banana-2", "gpt-image", "gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "wan-2.6-image", "wan-2.7-text-to-image", "wan-2.7-text-to-image-pro", "prefect-pony-xl", "1.0", "1.1", "2.0", "flux-2-max", "SDXL", "realism", "realism-2", "z-image-turbo", "default", "turbo", "wan-2.2-uncensored-v2", "wan-2.2-uncensored", "wan-2.6", "wan-2.6-ultra", "wan-2.7", "wan-2.7-pro", "wan-2.7-uncensored", "wan-2.7-uncensored-v2", "wan-3.0", "wan-3.0-uncensored", "wan-3.0-uncensored-pro", "sora-2", "sora-2-pro", "grok-imagine-video", "bytedance-seedance-2.0", "seedance-2.0-fast", "seedance-2.0-uncensored", "seedance-2.0-fast-uncensored", "seedance-2.0-mini-uncensored", "seedance-2.0-mini-turbo", "seedance-v1.5-pro-uncensored", "seedance-2.5-uncensored", "seedance-2.5", "vidu-q3-uncensored", "av-gen-v2", "cosmos-predict", "minimax-h3", "happyhorse-1.0", "wan/v2.2-a14b"},
	"veoaifree-web":       {"veo", "seedance", "nano-banana"},
	"grok-web":            {"grok-3", "grok-3-mini", "grok-3-thinking", "grok-4", "grok-4-mini", "grok-4-thinking", "grok-4-heavy", "grok-4.1-mini", "grok-4.1-fast", "grok-4.1-expert", "grok-4.1-thinking", "grok-4.2", "grok-4.20", "grok-4.20-beta", "grok-image", "grok-video"},
	"groq":                {"llama-3.3-70b-versatile", "meta-llama/llama-4-maverick-17b-128e-instruct", "qwen/qwen3-32b", "openai/gpt-oss-120b", "whisper-large-v3", "whisper-large-v3-turbo", "distil-whisper-large-v3-en"},
	"gw":                  {"grok-3", "grok-3-mini", "grok-3-thinking", "grok-4", "grok-4-mini", "grok-4-thinking", "grok-4-heavy", "grok-4.1-mini", "grok-4.1-fast", "grok-4.1-expert", "grok-4.1-thinking", "grok-4.2", "grok-4.20", "grok-4.20-beta", "grok-image", "grok-video"},
	"hf":                  {"black-forest-labs/FLUX.1-schnell", "black-forest-labs/FLUX.1-dev", "black-forest-labs/FLUX.1-Krea-dev", "black-forest-labs/FLUX.1-Kontext-dev", "black-forest-labs/FLUX.2-dev", "black-forest-labs/FLUX.2-klein-9B", "black-forest-labs/FLUX.2-klein-4B", "black-forest-labs/FLUX.2-klein-base-9B", "black-forest-labs/FLUX.2-klein-base-4B", "stabilityai/stable-diffusion-xl-base-1.0", "stabilityai/stable-diffusion-3.5-large", "stabilityai/stable-diffusion-3.5-large-turbo", "Qwen/Qwen-Image", "Qwen/Qwen-Image-2512", "Qwen/Qwen-Image-Edit", "Qwen/Qwen-Image-Edit-2509", "Qwen/Qwen-Image-Edit-2511", "ideogram-ai/ideogram-4-fp8", "tencent/HunyuanImage-3.0", "Tongyi-MAI/Z-Image-Turbo", "krea/Krea-2-Turbo", "HiDream-ai/HiDream-I1-Fast", "playgroundai/playground-v2.5-1024px-aesthetic", "openai/whisper-large-v3", "openai/whisper-large-v3-turbo"},
	"huggingface":         {"black-forest-labs/FLUX.1-schnell", "black-forest-labs/FLUX.1-dev", "black-forest-labs/FLUX.1-Krea-dev", "black-forest-labs/FLUX.1-Kontext-dev", "black-forest-labs/FLUX.2-dev", "black-forest-labs/FLUX.2-klein-9B", "black-forest-labs/FLUX.2-klein-4B", "black-forest-labs/FLUX.2-klein-base-9B", "black-forest-labs/FLUX.2-klein-base-4B", "stabilityai/stable-diffusion-xl-base-1.0", "stabilityai/stable-diffusion-3.5-large", "stabilityai/stable-diffusion-3.5-large-turbo", "Qwen/Qwen-Image", "Qwen/Qwen-Image-2512", "Qwen/Qwen-Image-Edit", "Qwen/Qwen-Image-Edit-2509", "Qwen/Qwen-Image-Edit-2511", "ideogram-ai/ideogram-4-fp8", "tencent/HunyuanImage-3.0", "Tongyi-MAI/Z-Image-Turbo", "krea/Krea-2-Turbo", "HiDream-ai/HiDream-I1-Fast", "playgroundai/playground-v2.5-1024px-aesthetic", "openai/whisper-large-v3", "openai/whisper-large-v3-turbo"},
	"hunyuan":             {"hunyuan-turbos-latest", "hunyuan-t1-latest"},
	"hyp":                 {"Qwen/QwQ-32B", "deepseek-ai/DeepSeek-R1", "deepseek-ai/DeepSeek-V3", "meta-llama/Llama-3.3-70B-Instruct", "meta-llama/Llama-3.2-3B-Instruct", "Qwen/Qwen2.5-72B-Instruct", "Qwen/Qwen2.5-Coder-32B-Instruct", "NousResearch/Hermes-3-Llama-3.1-70B"},
	"hyperbolic":          {"Qwen/QwQ-32B", "deepseek-ai/DeepSeek-R1", "deepseek-ai/DeepSeek-V3", "meta-llama/Llama-3.3-70B-Instruct", "meta-llama/Llama-3.2-3B-Instruct", "Qwen/Qwen2.5-72B-Instruct", "Qwen/Qwen2.5-Coder-32B-Instruct", "NousResearch/Hermes-3-Llama-3.1-70B"},
	"if":                  {"qwen3-coder-plus", "qwen3-max", "qwen3-vl-plus", "qwen3-max-preview", "qwen3-235b", "qwen3-235b-a22b-instruct", "qwen3-235b-a22b-thinking-2507", "qwen3-32b", "kimi-k2", "deepseek-v3.2", "deepseek-v3.1", "deepseek-v3", "deepseek-r1", "glm-4.7", "iflow-rome-30ba3b"},
	"iflow":               {"qwen3-coder-plus", "qwen3-max", "qwen3-vl-plus", "qwen3-max-preview", "qwen3-235b", "qwen3-235b-a22b-instruct", "qwen3-235b-a22b-thinking-2507", "qwen3-32b", "kimi-k2", "deepseek-v3.2", "deepseek-v3.1", "deepseek-v3", "deepseek-r1", "glm-4.7", "iflow-rome-30ba3b"},
	"kc":                  {"anthropic/claude-sonnet-4-20250514", "anthropic/claude-opus-4-20250514", "google/gemini-2.5-pro", "google/gemini-2.5-flash", "openai/gpt-4.1", "openai/o3", "deepseek/deepseek-chat", "deepseek/deepseek-reasoner"},
	"kenari":              {"nvidia/nemotron-3-ultra-550b-a55b:free", "nvidia/nemotron-3.5-super-vl:free", "nemotron-3-5-super-vl:free", "qwen3-8-omni-flash:free", "glm-4-7-flash:free", "llama-3-3-70b-instruct:free", "dots-3-note-preview:free", "solar-mini4:free", "deepseek-v4", "deepseek-v4-1-flash", "glm-5-3-flash"},
	"kgw":                 {"kilo-auto/free", "nvidia/nemotron-3-super-120b-a12b:free", "nvidia/nemotron-3-ultra-550b-a55b:free", "kwaipilot/kat-coder-pro-v2.5:free", "kilo-auto/frontier", "kilo-auto/balanced"},
	"kilo-gateway":        {"kilo-auto/free", "nvidia/nemotron-3-super-120b-a12b:free", "nvidia/nemotron-3-ultra-550b-a55b:free", "kwaipilot/kat-coder-pro-v2.5:free", "kilo-auto/frontier", "kilo-auto/balanced"},
	"kilocode":            {"anthropic/claude-sonnet-4-20250514", "anthropic/claude-opus-4-20250514", "google/gemini-2.5-pro", "google/gemini-2.5-flash", "openai/gpt-4.1", "openai/o3", "deepseek/deepseek-chat", "deepseek/deepseek-reasoner"},
	"kimchi":              {"minimax-m3", "kimi-k2.7", "kimi-k2.6", "kimi-k2.5", "nemotron-3-ultra-fp4", "minimax-m2.7", "claude-opus-4-6", "claude-sonnet-4-6"},
	"kimi":                {"kimi-k3", "k3", "k3.1-pro", "k3.1-pro-highspeed", "k3.2-flash", "kimi-k3.1-pro", "kimi-for-coding", "kimi-for-coding-highspeed", "kimi-k2.7-code", "kimi-k2.7-code-highspeed", "kimi-k2.6", "kimi-k2.5", "kimi-k2.5-thinking", "kimi-latest"},
	"kmc":                 {"kimi-k3", "k3", "k3.1-pro", "k3.1-pro-highspeed", "k3.2-flash", "kimi-k3.1-pro", "kimi-for-coding", "kimi-for-coding-highspeed", "kimi-k2.7-code", "kimi-k2.7-code-highspeed", "kimi-k2.6", "kimi-k2.5", "kimi-k2.5-thinking", "kimi-latest"},
	"kimi-coding":         {"kimi-k3", "k3", "k3.1-pro", "k3.1-pro-highspeed", "k3.2-flash", "kimi-k3.1-pro", "kimi-for-coding", "kimi-for-coding-highspeed", "kimi-k2.7-code", "kimi-k2.7-code-highspeed", "kimi-k2.6", "kimi-k2.5", "kimi-k2.5-thinking", "kimi-latest"},
	"kiro":                {"claude-opus-5.5", "claude-opus-5.5-thinking", "claude-opus-5.5-agentic", "claude-opus-5.5-thinking-agentic", "claude-opus-5", "claude-opus-5-thinking", "claude-opus-5-agentic", "claude-opus-5-thinking-agentic", "claude-opus-4.8", "claude-opus-4.8-thinking", "claude-opus-4.8-agentic", "claude-opus-4.8-thinking-agentic", "claude-opus-4.7", "claude-opus-4.7-thinking", "claude-opus-4.7-agentic", "claude-opus-4.7-thinking-agentic", "claude-opus-4.5", "claude-opus-4.5-thinking", "claude-opus-4.5-agentic", "claude-opus-4.5-thinking-agentic", "claude-sonnet-5", "claude-sonnet-4.5", "claude-haiku-4.5", "deepseek-3.2", "qwen3-coder-next", "glm-5", "MiniMax-M2.5", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "claude-sonnet-5-thinking", "claude-sonnet-4.5-thinking", "claude-haiku-4.5-thinking", "gpt-5.6-sol-thinking", "gpt-5.6-terra-thinking", "gpt-5.6-luna-thinking", "claude-sonnet-5-agentic", "claude-sonnet-4.5-agentic", "claude-haiku-4.5-agentic", "gpt-5.6-sol-agentic", "gpt-5.6-terra-agentic", "gpt-5.6-luna-agentic", "claude-sonnet-5-thinking-agentic", "claude-sonnet-4.5-thinking-agentic", "claude-haiku-4.5-thinking-agentic", "gpt-5.6-sol-thinking-agentic", "gpt-5.6-terra-thinking-agentic", "gpt-5.6-luna-thinking-agentic"},
	"kr":                  {"claude-opus-5.5", "claude-opus-5.5-thinking", "claude-opus-5.5-agentic", "claude-opus-5.5-thinking-agentic", "claude-opus-5", "claude-opus-5-thinking", "claude-opus-5-agentic", "claude-opus-5-thinking-agentic", "claude-opus-4.8", "claude-opus-4.8-thinking", "claude-opus-4.8-agentic", "claude-opus-4.8-thinking-agentic", "claude-opus-4.7", "claude-opus-4.7-thinking", "claude-opus-4.7-agentic", "claude-opus-4.7-thinking-agentic", "claude-opus-4.5", "claude-opus-4.5-thinking", "claude-opus-4.5-agentic", "claude-opus-4.5-thinking-agentic", "claude-sonnet-5", "claude-sonnet-4.5", "claude-haiku-4.5", "deepseek-3.2", "qwen3-coder-next", "glm-5", "MiniMax-M2.5", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "claude-sonnet-5-thinking", "claude-sonnet-4.5-thinking", "claude-haiku-4.5-thinking", "gpt-5.6-sol-thinking", "gpt-5.6-terra-thinking", "gpt-5.6-luna-thinking", "claude-sonnet-5-agentic", "claude-sonnet-4.5-agentic", "claude-haiku-4.5-agentic", "gpt-5.6-sol-agentic", "gpt-5.6-terra-agentic", "gpt-5.6-luna-agentic", "claude-sonnet-5-thinking-agentic", "claude-sonnet-4.5-thinking-agentic", "claude-haiku-4.5-thinking-agentic", "gpt-5.6-sol-thinking-agentic", "gpt-5.6-terra-thinking-agentic", "gpt-5.6-luna-thinking-agentic"},
	"llm7":                {"gpt-5.5", "claude-opus-5", "deepseek-v4-flash", "grok-4.5", "kimi-k3"},
	"mimo":                {"mimo-v2.6-pro", "mimo-v2.6-flash", "mimo-v2.6-pro-ultraspeed", "mimo-x-pro-preview", "mimo-x-flash-preview", "mimo-v2.5-pro", "mimo-v2.5", "mimo-v2-omni", "mimo-v2-flash", "mimo-v2.5-tts"},
	"mimo-free":           {"mimo-auto"},
	"minimax":             {"MiniMax-M3.1-Flash", "MiniMax-M3", "MiniMax-M4", "MiniMax-M2.7", "MiniMax-M2.5", "MiniMax-M2.1", "minimax-image-01", "speech-2.8-hd", "speech-2.8-turbo", "speech-2.6-hd", "speech-2.6-turbo", "speech-02-hd", "speech-02-turbo", "speech-01-hd", "speech-01-turbo"},
	"minimax-cn":          {"MiniMax-M3.1-Flash", "MiniMax-M3", "MiniMax-M4", "MiniMax-M2.7", "MiniMax-M2.5", "MiniMax-M2.1", "speech-2.8-hd", "speech-2.8-turbo", "speech-2.6-hd", "speech-2.6-turbo", "speech-02-hd", "speech-02-turbo", "speech-01-hd", "speech-01-turbo"},
	"minimax-code":        {"MiniMax-M3.1-Flash-Preview", "MiniMax-M3", "MiniMax-M2.7", "MiniMax-M2.7-highspeed"},
	"minimax-code-global": {"MiniMax-M3.1-Flash-Preview", "MiniMax-M3", "MiniMax-M2.7", "MiniMax-M2.7-highspeed"},
	"mistral":             {"mistral-large-latest", "mistral-large-4", "deepseek-v4-1-flash-1017", "zai-glm-5-3-flash", "zai-glm-5-3", "glm-5-2", "devstral-latest", "codestral-latest", "codestral-2508", "mistral-small-latest", "mistral-small-4", "mistral-medium-latest", "mistral-medium-2604", "ministral-8b-latest", "ministral-3b-latest", "ministral-14b-2512", "magistral-medium-latest", "labs-leanstral-1-5-1", "pixtral-large-latest", "pixtral-12b-2409", "mistral-saba-latest", "codestral-mamba-latest", "mistral-moderation-latest", "mistral-embed"},
	"muse":                {"muse-spark-1.3", "muse-spark-1.2", "muse-spark-1.1", "muse-spark-1.3-contributor", "muse-spark-1.2-contributor"},
	"mmf":                 {"mimo-auto"},
	"morph":               {"morph-v3-large", "morph-v3-fast", "morph-qwen35-397b", "morph-minimax27-230b", "morph-qwen36-27b", "morph-dsv4flash"},
	"nan":                 {"deepseek-v4-flash", "mimo-v2.5", "mimo-v2.6-flash", "qwen3.8-flash", "qwen3.6", "glm5.3", "glm5.3-flash", "gemma4"},
	"nanobanana":          {"nanobanana-flash", "nanobanana-pro"},
	"nb":                  {"nanobanana-flash", "nanobanana-pro"},
	"nebius":              {"meta-llama/Llama-3.3-70B-Instruct", "Qwen/Qwen3-Embedding-8B"},
	"nous":                {"meituan/longcat-2.0:free", "meituan/longcat-2.5-preview:free", "stepfun/step-5-preview:free", "upstage/solar-mini4:free", "stepfun/step-3.7-flash:free", "poolside/laguna-s-2.1:free", "poolside/laguna-xs-2.1:free", "stealth/missingno"},
	"nvidia":              {"minimaxai/minimax-m2.7", "minimaxai/minimax-m3", "minimaxai/minimax-m3.1-flash", "z-ai/glm-5.2", "deepseek-ai/deepseek-v4-pro", "deepseek-ai/deepseek-v4-flash", "moonshotai/kimi-k2.6", "nvidia/nemotron-3.5-lightning-30b-a3b", "nvidia/nemotron-3.5-bolt-e4b", "nvidia/nemotron-3-nano-omni-30b-a3b-reasoning", "nvidia/nemotron-3-ultra-550b-a55b", "poolside/laguna-xs-2.1", "meta/llama-guard-4-12b", "nvidia/riva-translate-4b-instruct-v2", "meta/llama-3.3-70b-instruct", "nvidia/nemotron-3.5-embed-8b", "nvidia/nemotron-3.5-embed-1b", "nvidia/nemotron-3-embed-1b", "nvidia/nv-embedqa-mistral-7b-v2", "nvidia/embed-qa-4", "nvidia/llama-3.2-nemoretriever-1b-vlm-embed-v1", "nvidia/llama-3.2-nv-embedqa-1b-v1", "nvidia/nvclip", "nvidia/parakeet-ctc-1.1b-asr", "fastpitch", "tacotron2"},
	"oc":                  {"muse-spark-1.2-contributor-free", "muse-spark-1.3-contributor-free", "muse-ember-1.1-free", "union-alpha", "jev-1.13-free"},
	"ollama":              {"gpt-oss:120b", "kimi-k2.5", "glm-5", "minimax-m2.5", "glm-4.7-flash", "qwen3.5", "minimax-m3", "deepseek-v4.1-flash:cloud", "clef", "clef-flash", "clef:cloud"},
	// ollama-local serves the self-hosted Ollama daemon's OpenAI-compatible
	// endpoints. The phonon family is speech synthesis (upstream
	// ollama-local.js ttsConfig, commit 31a9d262): 15 tags across 8 voices,
	// all classified "tts" in ProviderModelKinds below so they stay out of
	// the LLM list and publish AudioOutput.
	"ollama-local":     {"clef", "clef-flash", "phonon:latest", "phonon", "phonon:multilingual", "phonon:40m-multilingual", "phonon:en", "phonon:31m-en", "phonon:40m-en", "phonon:de", "phonon:40m-de", "phonon:es", "phonon:40m-es", "phonon:fr", "phonon:40m-fr", "phonon:pt", "phonon:40m-pt", "nomic-embed-text", "nomic-embed-text:latest", "nomic-embed-text:v1.5", "nomic-embed-text:137m-v1.5-fp16", "nomic-embed-text-v2-moe", "nomic-embed-text-v2-moe:latest", "qwen3-embedding", "qwen3-embedding:latest", "qwen3-embedding:8b", "qwen3-embedding:8b-q4_K_M", "qwen3-embedding:8b-q8_0", "qwen3-embedding:8b-fp16", "qwen3-embedding:4b", "qwen3-embedding:4b-q4_K_M", "qwen3-embedding:4b-q8_0", "qwen3-embedding:4b-fp16", "qwen3-embedding:0.6b", "qwen3-embedding:0.6b-q8_0", "qwen3-embedding:0.6b-fp16", "bge-m3", "bge-m3:latest", "bge-m3:567m", "bge-m3:567m-fp16", "bge-large", "bge-large:latest", "bge-large:335m", "bge-large:335m-en-v1.5-fp16", "mxbai-embed-large", "mxbai-embed-large:latest", "mxbai-embed-large:335m", "mxbai-embed-large:v1", "mxbai-embed-large:335m-v1-fp16", "embeddinggemma", "embeddinggemma:latest", "embeddinggemma:300m", "embeddinggemma:300m-bf16", "embeddinggemma:300m-qat-q4_0", "embeddinggemma:300m-qat-q8_0", "embeddinggemma-2", "embeddinggemma-2:latest", "embeddinggemma-2:740m", "embeddinggemma-2:740m-bf16", "embeddinggemma-2:740m-q8_0", "embeddinggemma-2:570m", "embeddinggemma-2:570m-bf16-text-audio", "embeddinggemma-2:570m-q8_0-text-audio", "embeddinggemma-2:440m", "embeddinggemma-2:440m-bf16-text-vision", "embeddinggemma-2:440m-q8_0-text-vision", "embeddinggemma-2:270m", "embeddinggemma-2:270m-bf16-text", "embeddinggemma-2:270m-q8_0-text", "all-minilm", "all-minilm:latest", "all-minilm:33m", "all-minilm:22m", "all-minilm:l12-v2", "all-minilm:l6-v2", "all-minilm:33m-l12-v2-fp16", "all-minilm:22m-l6-v2-fp16", "snowflake-arctic-embed", "snowflake-arctic-embed:latest", "snowflake-arctic-embed:335m", "snowflake-arctic-embed:137m", "snowflake-arctic-embed:110m", "snowflake-arctic-embed:33m", "snowflake-arctic-embed:22m", "snowflake-arctic-embed:l", "snowflake-arctic-embed:m", "snowflake-arctic-embed:m-long", "snowflake-arctic-embed:s", "snowflake-arctic-embed:xs", "snowflake-arctic-embed:335m-l-fp16", "snowflake-arctic-embed:137m-m-long-fp16", "snowflake-arctic-embed:110m-m-fp16", "snowflake-arctic-embed:33m-s-fp16", "snowflake-arctic-embed:22m-xs-fp16", "snowflake-arctic-embed2", "snowflake-arctic-embed2:latest", "snowflake-arctic-embed2:568m", "snowflake-arctic-embed2:568m-l-fp16", "granite-embedding", "granite-embedding:latest", "granite-embedding:278m", "granite-embedding:30m", "granite-embedding:30m-en", "granite-embedding:278m-fp16", "granite-embedding:30m-en-fp16", "paraphrase-multilingual", "paraphrase-multilingual:latest", "paraphrase-multilingual:278m", "paraphrase-multilingual:278m-mpnet-base-v2-fp16", "laya", "laya:latest", "laya:421m-english-bf16", "laya:322m-multilingual-bf16", "laya:421m-typed-decisions-bf16"},
	"openai":           {"gpt-5.5", "gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "gpt-5.2", "gpt-5.1", "gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-4o", "gpt-4o-mini", "gpt-4-turbo", "gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano", "o3", "o3-mini", "o3-pro", "o4-mini", "o1", "o1-mini", "text-embedding-3-large", "text-embedding-3-small", "text-embedding-ada-002", "tts-1", "tts-1-hd", "gpt-4o-mini-tts", "whisper-1", "gpt-4o-transcribe", "gpt-4o-mini-transcribe", "gpt-image-2.5", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-1", "dall-e-3", "dall-e-2"},
	"opencode-acp":     {"big-pickle", "deepseek-v4.1-flash-free", "flint-v1.1-free", "hy4-flash-free", "iceman-free", "mimo-v2.6-flash-free", "muse-ember-1.1-free", "nemotron-3.5-lightning-free", "nemotron-3.5-super-vl-free", "seaglass-alpha-free", "subq-savant-1.4-free", "tidepool-alpha-free"},
	"opencode":         {"muse-spark-1.2-contributor-free", "muse-spark-1.3-contributor-free", "muse-ember-1.1-free", "union-alpha", "jev-1.13-free"},
	"opencode-go":      {"deepseek-flash", "glm-5.3-flash", "glm-5.3", "glm-5.2", "glm-5.1", "glm-5", "kimi-k2.7-code", "kimi-k2.6", "kimi-k2.5", "kimi-k3", "kimi-k3.1-pro", "deepseek-v4-pro", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4.1-flash", "longcat-2.0", "mimo-v2.6-flash", "mimo-v2.6-pro", "mimo-v2.5", "mimo-v2.5-pro", "mimo-v2-pro", "mimo-v2-omni", "minimax-m3", "minimax-m2.7", "minimax-m2.5", "space-bunny-free", "qwen3.8-max", "qwen3.8-flash", "qwen3.7-max", "qwen3.7-plus", "qwen3.6-plus", "qwen3.5-plus", "hy4-preview", "hy3", "hy3-preview", "omen-alpha", "grok-4.7", "grok-4.6", "grok-4.5", "gpt-5.6-luna", "gpt-6-luna", "muse-spark-1.2-contributor", "muse-spark-1.3-contributor", "claude-haiku-5-5", "gemini-4-argon-contributor", "longcat-2.5-preview-free", "step-5-preview", "beam-free", "jev-1.14"},
	"opencode-zen":     {"claude-fable-5", "claude-opus-5", "claude-opus-4-8", "claude-opus-4-7", "claude-opus-4-6", "claude-opus-4-5", "claude-sonnet-5", "claude-sonnet-4-6", "claude-sonnet-4-5", "claude-sonnet-4", "claude-haiku-4-5", "gemini-3.6-flash", "gemini-3.8-flash", "gemini-3.7-flash", "gemini-3.5-flash-lite", "gemini-3.5-flash", "gemini-3.1-pro", "gemini-3-flash", "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-5.5", "gpt-5.5-pro", "gpt-5.4", "gpt-5.4-pro", "gpt-5.4-mini", "gpt-5.4-nano", "gpt-5.3-codex-spark", "gpt-5.3-codex", "gpt-5.2", "gpt-5.2-codex", "gpt-5.1", "gpt-5.1-codex-max", "gpt-5.1-codex", "gpt-5.1-codex-mini", "gpt-5", "gpt-5-codex", "gpt-5-nano", "grok-build-0.1", "grok-4.6", "grok-4.5", "muse-spark-1.3", "muse-spark-1.2", "qwen3.6-plus", "qwen3.5-plus", "deepseek-v4-pro", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "glm-5.3-flash", "glm-5.3", "glm-5.2", "glm-5.1", "glm-5", "minimax-m3", "minimax-m2.7", "minimax-m2.5", "kimi-k3", "kimi-k2.7-code", "kimi-k2.6", "kimi-k2.5", "big-pickle", "deepseek-v4-flash-free", "mimo-v2.6-flash-free", "mimo-v2.5-free", "ling-3.0-flash-fin-free", "nemotron-3-ultra-free", "nemotron-3.5-lightning-free", "muse-spark-1.3-contributor-free", "muse-spark-1.2-contributor-free", "jev-1.13", "jev-1.13-free", "muse-ember-1.0", "muse-ember-1.1-free", "muse-wonder-1.0"},
	"openrouter":       {"openai/text-embedding-3-large", "openai/text-embedding-3-small", "openai/text-embedding-ada-002", "qwen/qwen3-embedding-8b", "perplexity/pplx-embed-v1-4b", "perplexity/pplx-embed-v1-0.6b", "nvidia/llama-nemotron-embed-vl-1b-v2:free", "elevenlabs/eleven-v4-turbo", "fish-audio/drama-3", "openai/gpt-4o-mini-tts", "openai/tts-1-hd", "openai/tts-1", "openai/dall-e-3", "openai/gpt-image-1", "google/imagen-3.0-generate-002", "black-forest-labs/FLUX.1-schnell", "google/veo-3.1", "openai/sora-2-pro", "bytedance/seedance-2.0", "typesafe/jev-1.13"},
	"oad":              {"glm-4.7", "deepseek/deepseek-chat", "qwen/qwen-2.5-72b-instruct", "meta-llama/llama-3.3-70b-instruct"},
	"openadapter":      {"glm-4.7", "deepseek/deepseek-chat", "qwen/qwen-2.5-72b-instruct", "meta-llama/llama-3.3-70b-instruct"},
	"pa":               {"perplexity/sonar", "openai/gpt-5.5", "openai/gpt-5.4", "openai/gpt-5.4-mini", "anthropic/claude-sonnet-4-6", "anthropic/claude-opus-4-8", "google/gemini-3.1-pro-preview", "xai/grok-4.20-reasoning", "perplexity/glm-5.2", "perplexity/kimi-k2.7-code", "nvidia/nemotron-3-super-120b-a12b"},
	"perplexity":       {"sonar-pro", "sonar"},
	"perplexity-agent": {"perplexity/sonar", "openai/gpt-5.5", "openai/gpt-5.4", "openai/gpt-5.4-mini", "anthropic/claude-sonnet-4-6", "anthropic/claude-opus-4-8", "google/gemini-3.1-pro-preview", "xai/grok-4.20-reasoning", "perplexity/glm-5.2", "perplexity/kimi-k2.7-code", "nvidia/nemotron-3-super-120b-a12b"},
	"perplexity-web":   {"pplx-auto", "pplx-sonar", "pplx-gpt", "pplx-gemini", "pplx-sonnet", "pplx-opus", "pplx-nemotron"},
	"poolside":         {"poolside/laguna-s-2.1", "poolside/laguna-xs-2.1"},
	"pplx":             {"sonar-pro", "sonar"},
	"ps":               {"poolside/laguna-s-2.1", "poolside/laguna-xs-2.1"},
	"pw":               {"pplx-auto", "pplx-sonar", "pplx-gpt", "pplx-gemini", "pplx-sonnet", "pplx-opus", "pplx-nemotron"},
	"qd":               {"ultimate", "auto", "performance", "efficient", "lite", "qmodel_38max", "qmodel_latest", "qmodel", "qfmodel", "kmodel_latest", "kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel", "smodel", "cmodel"},
	"qdcn":             {"ultimate", "auto", "performance", "efficient", "lite", "qmodel_38max", "qmodel_latest", "qmodel", "qfmodel", "kmodel_latest", "kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel", "smodel", "cmodel"},
	"qdteam":           {"ultimate", "auto", "performance", "efficient", "lite", "qmodel_38max", "qmodel_latest", "qmodel", "qfmodel", "kmodel_latest", "kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel", "smodel", "cmodel"},
	"qianfan":          {"deepseek-v4-pro", "deepseek-v4-flash", "glm-5.2", "glm-5.1", "kimi-k2.6", "qwen3.5-397b-a17b", "qwen3.5-27b"},
	// smodel (Sonus) / cmodel (Cantus): the frontier reasoning pair is absent
	// from many per-account catalogs, so the executor falls back to a static
	// model_config; they stay listed so the picker still offers them.
	"qoder":                {"ultimate", "auto", "performance", "efficient", "lite", "qmodel_38max", "qmodel_latest", "qmodel", "qfmodel", "kmodel_latest", "kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel", "smodel", "cmodel"},
	"qoder-cn":             {"ultimate", "auto", "performance", "efficient", "lite", "qmodel_38max", "qmodel_latest", "qmodel", "qfmodel", "kmodel_latest", "kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel", "smodel", "cmodel"},
	"qoder-team":           {"ultimate", "auto", "performance", "efficient", "lite", "qmodel_38max", "qmodel_latest", "qmodel", "qfmodel", "kmodel_latest", "kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel", "smodel", "cmodel"},
	"recraft":              {"recraftv3", "recraftv2"},
	"runway":               {"gen4_image", "gen4_image_turbo", "gen4_turbo", "gen3a_turbo"},
	"runwayml":             {"gen4_image", "gen4_image_turbo", "gen4_turbo", "gen3a_turbo"},
	"samba":                {"MiniMax-M2.7"},
	"sambanova":            {"MiniMax-M2.7"},
	"sdwebui":              {"stable-diffusion-v1-5", "sdxl-base-1.0"},
	"selfhosted-embedding": {"embedding"},
	"selfhosted-stt":       {"whisper-1"},
	"selfhosted-tts":       {"kokoro"},
	"sensenova":            {"sensenova-6.8-flash", "sensenova-6.8-flash-lite", "sensenova-u1.5-lite", "sensenova-u1.5-fast", "deepseek-v4-flash", "deepseek-flash", "glm-5.3", "glm-5.2", "kimi-k3"},
	"sensenova-intl":       {"sensenova-6.8-flash", "sensenova-6.8-flash-lite", "sensenova-6.7-flash-lite", "sensenova-u1.5-lite", "sensenova-u1-fast"},
	"synthetic":            {"hf:zai-org/GLM-5.3", "hf:zai-org/GLM-5.3-Flash", "hf:zai-org/GLM-4.7-Flash", "hf:moonshotai/Kimi-K3", "hf:deepseek-ai/DeepSeek-V4.1-Flash", "hf:deepseek-ai/DeepSeek-V4.1-Flash-1017", "hf:Qwen/Qwen3.8-27B", "hf:openai/gpt-oss-120b", "hf:nvidia/NVIDIA-Nemotron-3-Super-120B-A12B-NVFP4"},
	"siliconflow":          {"deepseek-ai/DeepSeek-V4-Pro", "deepseek-ai/DeepSeek-V4-Flash", "deepseek-ai/DeepSeek-V3.2", "deepseek-ai/DeepSeek-V3.2-Exp", "deepseek-ai/DeepSeek-V3.1", "deepseek-ai/DeepSeek-V3.1-Terminus", "deepseek-ai/DeepSeek-R1", "Qwen/Qwen3.5-397B-A17B", "Qwen/Qwen3.5-122B-A10B", "zai-org/GLM-5.1", "zai-org/GLM-5", "moonshotai/Kimi-K2.6", "moonshotai/Kimi-K2.5", "openai/gpt-oss-120b", "MiniMaxAI/MiniMax-M2.5", "inclusionAI/Ling-flash-2.0"},
	"stability":            {"stable-image-ultra", "stable-image-core", "sd3.5-large", "sd3.5-large-turbo", "sd3.5-medium"},
	"stability-ai":         {"stable-image-ultra", "stable-image-core", "sd3.5-large", "sd3.5-large-turbo", "sd3.5-medium"},
	"tencent":              {"hunyuan-turbos-latest", "hunyuan-t1-latest"},
	"together":             {"meta-llama/Llama-3.3-70B-Instruct-Turbo", "deepseek-ai/DeepSeek-R1", "Qwen/Qwen3-235B-A22B", "meta-llama/Llama-4-Maverick-17B-128E-Instruct-FP8", "BAAI/bge-large-en-v1.5", "togethercomputer/m2-bert-80M-8k-retrieval"},
	"tokenrouter":          {"anthropic/claude-haiku-4.5", "anthropic/claude-sonnet-4.6", "anthropic/claude-opus-4.8", "anthropic/claude-opus-4.8-fast", "openai/gpt-5.4", "openai/gpt-5.4-mini", "openai/gpt-5.4-pro", "openai/gpt-5.5", "openai/gpt-5.6-sol", "google/gemini-3.5-flash", "google/gemini-3.6-flash", "deepseek/deepseek-v4-flash", "deepseek/deepseek-v4-pro", "qwen/qwen3-coder-next", "qwen/qwen3.7-max", "qwen/qwen3.8-max", "moonshotai/kimi-k2.7-code", "moonshotai/kimi-k3-free", "z-ai/glm-5.3-free", "z-ai/glm-5.2", "z-ai/glm-5-turbo", "x-ai/grok-4.5"},
	"venice":               {"venice-uncensored-1-2", "zai-org-glm-5", "qwen3-235b-a22b-instruct-2507", "qwen3-coder-480b-a35b-instruct-turbo", "qwen3-vl-235b-a22b", "deepseek-v4-pro", "llama-3.3-70b", "hermes-3-llama-3.1-405b", "mistral-small-3-2-24b-instruct", "text-embedding-3-large", "text-embedding-bge-m3", "text-embedding-qwen3-8b", "venice-sd35", "flux-2-pro", "gpt-image-2"},
	"vertex":               {"gemini-4-hydrogen", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-argon", "gemini-3.1-pro-preview", "gemini-3.1-flash-lite-preview", "gemini-3-flash-preview", "gemini-2.5-flash", "veo-3.1-generate-preview", "veo-3.1-fast-generate-preview", "veo-3.0-generate-001", "veo-2.0-generate-001"},
	"vertex-partner":       {"deepseek-ai/deepseek-v3.2-maas", "qwen/qwen3-next-80b-a3b-thinking-maas", "qwen/qwen3-next-80b-a3b-instruct-maas", "zai-org/glm-5-maas"},
	"volcengine-ark":       {"Doubao-Seed-2.0-Code", "Doubao-Seed-2.0-pro", "Doubao-Seed-2.0-lite", "Doubao-Seed-Code", "DeepSeek-V4-Flash", "DeepSeek-V4-Pro", "GLM-5.1", "MiniMax-M2.7", "Kimi-K2.6"},
	"v1m":                  {"rev-latest", "v1m-decision-engine"},
	"nace":                 {"drex-max", "drex-v2.0"},
	"voyage":               {"voyage-3-large", "voyage-3.5", "voyage-3.5-lite", "voyage-code-3", "voyage-finance-2", "voyage-law-2", "voyage-multilingual-2"},
	"voyage-ai":            {"voyage-3-large", "voyage-3.5", "voyage-3.5-lite", "voyage-code-3", "voyage-finance-2", "voyage-law-2", "voyage-multilingual-2"},
	"vx":                   {"gemini-4-hydrogen", "gemini-4-hydrogen-high", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-4-argon", "gemini-3.1-pro-preview", "gemini-3.1-flash-lite-preview", "gemini-3-flash-preview", "gemini-2.5-flash", "veo-3.1-generate-preview", "veo-3.1-fast-generate-preview", "veo-3.0-generate-001", "veo-2.0-generate-001"},
	"vxp":                  {"deepseek-ai/deepseek-v3.2-maas", "qwen/qwen3-next-80b-a3b-thinking-maas", "qwen/qwen3-next-80b-a3b-instruct-maas", "zai-org/glm-5-maas"},
	"xai":                  {"grok-4.7", "grok-4.6", "grok-4.5", "grok-4", "grok-4-fast-reasoning", "grok-code-fast-1", "grok-3", "grok-2-image-1212", "grok-imagine-video", "grok-tts", "grok-voice-transcribe-2.0"},
	"xiaomi-mimo":          {"mimo-v2.6-pro", "mimo-v2.6-flash", "mimo-v2.6-pro-ultraspeed", "mimo-x-pro-preview", "mimo-x-flash-preview", "mimo-v2.5-pro", "mimo-v2.5", "mimo-v2-omni", "mimo-v2-flash", "mimo-v2.5-tts"},
	"xiaomi-tokenplan":     {"mimo-v2.6-pro", "mimo-v2.6-flash", "mimo-v2.5-asr", "mimo-v2.5-tts", "mimo-v2.5-tts-voiceclone", "mimo-v2.5-tts-voicedesign"},
	"xmtp":                 {"mimo-v2.6-pro", "mimo-v2.6-flash", "mimo-v2.5-asr", "mimo-v2.5-tts", "mimo-v2.5-tts-voiceclone", "mimo-v2.5-tts-voicedesign"},
	"zcode":                {"glm-5.4", "glm-5.3", "glm-5.3-flash"},
	"atmorouter":           {"cc/claude-sonnet-4-6", "cc/claude-opus-4-7", "cx/gpt-5.6-sol", "cb/gemini-3.1-pro", "cbcn/glm-5.3", "ali/kimi-k2.7-code", "ali/qwen3.8-max", "ali/deepseek-v4.1-flash"},
	"runcrate":             {"deepseek-ai/DeepSeek-V4.1-Flash", "deepseek-ai/DeepSeek-V4.1-Flash-1017", "zai-org/GLM-5.3", "zai-org/GLM-5.3-Flash", "Qwen/Qwen3.8-Flash", "openai/gpt-oss-120b"},
	"opendesign":           {"claude-haiku-5.5", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4-pro", "deepseek-v4.1-flash", "deepseek-v4.1-flash-eco", "glm-5.3-flash", "glm-5.3-flashx", "gpt-6-luna", "kimi-k2.7-code", "mimo-v2.6-flash", "mimo-v2.6-pro"},
	"od":                   {"claude-haiku-5.5", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4-pro", "deepseek-v4.1-flash", "deepseek-v4.1-flash-eco", "glm-5.3-flash", "glm-5.3-flashx", "gpt-6-luna", "kimi-k2.7-code", "mimo-v2.6-flash", "mimo-v2.6-pro"},
	"deeprelay":            {"deeprelay/deepseek-v4-pro", "deeprelay/deepseek-v4.1-flash", "deeprelay/kimi-k3.1-pro", "deeprelay/kimi-k3", "deeprelay/glm-5.3", "deeprelay/glm-5.3-flash", "deeprelay/glm-5.2", "deeprelay/qwen3.8-max", "deeprelay/qwen3.8-flash", "deeprelay/qwen3.7-max", "deeprelay/qwen3.7-plus", "deeprelay/qwen3.6-plus", "deeprelay/qwen3.5-9b", "deeprelay/minimax-m3.1-flash", "deeprelay/muse-spark-open-816b-a42b", "deeprelay/muse-glimmer-30b", "deeprelay/gpt-oss-120b", "deeprelay/qwen3-embedding-8b", "deeprelay/seedream-4.0", "deeprelay/wan2.7-t2v"},
	// OrcaRouter publishes the whole upstream catalog under provider-prefixed
	// ids and its /v1/models feed requires the key, so the seed rows stay a
	// hint: the live catalogue is authoritative and passthroughModels accepts
	// any prefixed id the account holds.
	"orcarouter": {"openai/gpt-5", "openai/gpt-4o-mini", "anthropic/claude-fable-5", "anthropic/claude-opus-4.8", "google/gemini-3.6-flash", "deepseek/deepseek-chat"},
}

// ProviderModelKinds maps provider alias/ID → model id → service kind for the
// models that are not plain chat (image, tts, stt, embedding, video, systemone).
// Upstream carries the same `kind` field on those registry entries and /v1/models
// filters on it (modelKind() in src/app/api/v1/models/route.js); without it here
// media models would leak into the LLM list.
var ProviderModelKinds = map[string]map[string]string{
	"fish-audio": {
		"s2.1-pro-free": "tts",
		"s2.1-pro":      "tts",
		"s2-pro":        "tts",
		"s1":            "tts",
	},
	"fish": {
		"s2.1-pro-free": "tts",
		"s2.1-pro":      "tts",
		"s2-pro":        "tts",
		"s1":            "tts",
	},
	"grok-web": {
		"grok-image": "image",
		"grok-video": "video",
	},
	"aai": {
		"best":            "stt",
		"nano":            "stt",
		"universal-2":     "stt",
		"universal-3-pro": "stt",
	},
	"ag": {
		"gemini-3.1-flash-image": "image",
	},
	"antigravity": {
		"gemini-3.1-flash-image": "image",
	},
	"assemblyai": {
		"best":            "stt",
		"nano":            "stt",
		"universal-2":     "stt",
		"universal-3-pro": "stt",
	},
	"bfl": {
		"flux-dev":           "image",
		"flux-kontext-max":   "image",
		"flux-kontext-pro":   "image",
		"flux-pro":           "image",
		"flux-pro-1.1":       "image",
		"flux-pro-1.1-ultra": "image",
	},
	"black-forest-labs": {
		"flux-dev":           "image",
		"flux-kontext-max":   "image",
		"flux-kontext-pro":   "image",
		"flux-pro":           "image",
		"flux-pro-1.1":       "image",
		"flux-pro-1.1-ultra": "image",
	},
	"cf": {
		"@cf/black-forest-labs/flux-1-schnell":  "image",
		"@cf/black-forest-labs/flux-2-dev":      "image",
		"@cf/black-forest-labs/flux-2-klein-4b": "image",
		"@cf/black-forest-labs/flux-2-klein-9b": "image",
		"@cf/cloudflare/clef":                   "systemone",
		"@cf/cloudflare/clef-omni":              "systemone",
		"@cf/cloudflare/clef-flash":             "systemone",
		"@cf/cloudflare/clairic":                "systemone",
		"@cf/leonardo/lucid-origin":             "image",
		"@cf/leonardo/phoenix-1.0":              "image",
	},
	"cloudflare-ai": {
		"@cf/black-forest-labs/flux-1-schnell":  "image",
		"@cf/black-forest-labs/flux-2-dev":      "image",
		"@cf/black-forest-labs/flux-2-klein-4b": "image",
		"@cf/black-forest-labs/flux-2-klein-9b": "image",
		"@cf/cloudflare/clef":                   "systemone",
		"@cf/cloudflare/clef-omni":              "systemone",
		"@cf/cloudflare/clef-flash":             "systemone",
		"@cf/cloudflare/clairic":                "systemone",
		"@cf/leonardo/lucid-origin":             "image",
		"@cf/leonardo/phoenix-1.0":              "image",
	},
	"codex": {
		"transcribe":             "stt",
		"gpt-5.6-luna-image":     "image",
		"gpt-5.6-sol-image":      "image",
		"gpt-5.6-terra-image":    "image",
		"gpt-image-1.5":          "image",
		"gpt-image-2":            "image",
		"gpt-image-2.5":          "image",
		"gpt-image-2.5-flare":    "image",
		"gpt-image-2.5-sunburst": "image",
		"gpt-image-2.6-flare":    "image",
		"gpt-image-2.6-sunburst": "image",
	},
	"veoaifree-web": {
		"nano-banana": "image",
		"veo":         "video",
		"seedance":    "video",
	},
	"uc-web": {
		"seedream-v4.5":                "image",
		"seedream-v5":                  "image",
		"seedream-v5-flash":            "image",
		"nano-banana-pro-ultra":        "image",
		"nano-banana-pro":              "image",
		"nano-banana":                  "image",
		"nano-banana-2":                "image",
		"gpt-image":                    "image",
		"gpt-image-2":                  "image",
		"gpt-image-2.5-flare":          "image",
		"gpt-image-2.5-sunburst":       "image",
		"wan-2.6-image":                "image",
		"wan-2.7-text-to-image":        "image",
		"wan-2.7-text-to-image-pro":    "image",
		"prefect-pony-xl":              "image",
		"1.0":                          "image",
		"1.1":                          "image",
		"2.0":                          "image",
		"flux-2-max":                   "image",
		"SDXL":                         "image",
		"realism":                      "image",
		"realism-2":                    "image",
		"z-image-turbo":                "image",
		"default":                      "video",
		"turbo":                        "video",
		"wan-2.2-uncensored-v2":        "video",
		"wan-2.2-uncensored":           "video",
		"wan-2.6":                      "video",
		"wan-2.6-ultra":                "video",
		"wan-2.7":                      "video",
		"wan-2.7-pro":                  "video",
		"wan-2.7-uncensored":           "video",
		"wan-2.7-uncensored-v2":        "video",
		"wan-3.0":                      "video",
		"wan-3.0-uncensored":           "video",
		"wan-3.0-uncensored-pro":       "video",
		"sora-2":                       "video",
		"sora-2-pro":                   "video",
		"grok-imagine-video":           "video",
		"bytedance-seedance-2.0":       "video",
		"seedance-2.0-fast":            "video",
		"seedance-2.0-uncensored":      "video",
		"seedance-2.0-fast-uncensored": "video",
		"seedance-2.0-mini-uncensored": "video",
		"seedance-2.0-mini-turbo":      "video",
		"seedance-v1.5-pro-uncensored": "video",
		"seedance-2.5-uncensored":      "video",
		"seedance-2.5":                 "video",
		"vidu-q3-uncensored":           "video",
		"av-gen-v2":                    "video",
		"cosmos-predict":               "video",
		"minimax-h3":                   "video",
		"happyhorse-1.0":               "video",
		"wan/v2.2-a14b":                "video",
	},

	"comfyui": {
		"flux-dev": "image",
		"sdxl":     "image",
	},
	"cx": {
		"transcribe":             "stt",
		"gpt-5.6-luna-image":     "image",
		"gpt-5.6-sol-image":      "image",
		"gpt-5.6-terra-image":    "image",
		"gpt-image-1.5":          "image",
		"gpt-image-2":            "image",
		"gpt-image-2.5":          "image",
		"gpt-image-2.5-flare":    "image",
		"gpt-image-2.5-sunburst": "image",
		"gpt-image-2.6-flare":    "image",
		"gpt-image-2.6-sunburst": "image",
	},
	"deepgram": {
		"nova":          "stt",
		"nova-2":        "stt",
		"nova-3":        "stt",
		"whisper-large": "stt",
	},
	"dg": {
		"nova":          "stt",
		"nova-2":        "stt",
		"nova-3":        "stt",
		"whisper-large": "stt",
	},
	// Only the STT ids appear here: this map covers the non-chat kinds, and the
	// TTS ids are resolved through their own catalogue key upstream.
	"elevenlabs": {
		"eleven_v4":              "tts",
		"eleven_v4_turbo":        "tts",
		"eleven_flash_v2_5":      "tts",
		"eleven_flash_v2":        "tts",
		"eleven_multilingual_v2": "tts",
		"eleven_v3":              "tts",
		"scribe_v1":              "stt",
		"scribe_v2":              "stt",
		"scribe_v3":              "stt",
	},
	"el": {
		"eleven_v4":              "tts",
		"eleven_v4_turbo":        "tts",
		"eleven_flash_v2_5":      "tts",
		"eleven_flash_v2":        "tts",
		"eleven_multilingual_v2": "tts",
		"eleven_v3":              "tts",
		"scribe_v1":              "stt",
		"scribe_v2":              "stt",
		"scribe_v3":              "stt",
	},
	"fal": {
		"fal-ai/flux-pro/v1.1":              "image",
		"fal-ai/flux-pro/v1.1-ultra":        "image",
		"fal-ai/flux/dev":                   "image",
		"fal-ai/flux/schnell":               "image",
		"fal-ai/ideogram/v2":                "image",
		"fal-ai/recraft-v3":                 "image",
		"fal-ai/stable-diffusion-v35-large": "image",
	},
	"fal-ai": {
		"fal-ai/flux-pro/v1.1":              "image",
		"fal-ai/flux-pro/v1.1-ultra":        "image",
		"fal-ai/flux/dev":                   "image",
		"fal-ai/flux/schnell":               "image",
		"fal-ai/ideogram/v2":                "image",
		"fal-ai/recraft-v3":                 "image",
		"fal-ai/stable-diffusion-v35-large": "image",
	},
	"fireworks": {
		"nomic-ai/nomic-embed-text-v1.5": "embedding",
	},
	"gemini": {
		"embedding-001":    "embedding",
		"gemini-2.0-flash": "stt",
		"gemini-2.5-flash-native-audio-preview-09-17": "stt",
		"gemini-3.5-transcribe-live":                  "stt",
		"gemini-2.5-flash":                            "stt",
		"gemini-2.5-flash-image":                      "image",
		"gemini-2.5-flash-lite":                       "stt",
		"gemini-2.5-flash-preview-tts":                "tts",
		"gemini-2.5-pro":                              "stt",
		"gemini-2.5-pro-preview-tts":                  "tts",
		"gemini-3-pro-image-preview":                  "image",
		"gemini-3.1-flash-image-preview":              "image",
		"gemini-3.1-flash-tts-preview":                "tts",
		"gemini-3.8-flash-tts":                        "tts",
		"gemini-3.8-flash-lite-tts":                   "tts",
		"gemini-embedding-001":                        "embedding",
		"gemini-embedding-2-preview":                  "embedding",
		"text-embedding-004":                          "embedding",
		"text-embedding-005":                          "embedding",
	},
	"gh": {
		"text-embedding-3-small": "embedding",
		"text-embedding-ada-002": "embedding",
	},
	"github": {
		"text-embedding-3-small": "embedding",
		"text-embedding-ada-002": "embedding",
	},
	"groq": {
		"distil-whisper-large-v3-en": "stt",
		"whisper-large-v3":           "stt",
		"whisper-large-v3-turbo":     "stt",
	},
	"hf": {
		"HiDream-ai/HiDream-I1-Fast":                    "image",
		"Qwen/Qwen-Image":                               "image",
		"Qwen/Qwen-Image-2512":                          "image",
		"Qwen/Qwen-Image-Edit":                          "image",
		"Qwen/Qwen-Image-Edit-2509":                     "image",
		"Qwen/Qwen-Image-Edit-2511":                     "image",
		"Tongyi-MAI/Z-Image-Turbo":                      "image",
		"black-forest-labs/FLUX.1-Kontext-dev":          "image",
		"black-forest-labs/FLUX.1-Krea-dev":             "image",
		"black-forest-labs/FLUX.1-dev":                  "image",
		"black-forest-labs/FLUX.1-schnell":              "image",
		"black-forest-labs/FLUX.2-dev":                  "image",
		"black-forest-labs/FLUX.2-klein-4B":             "image",
		"black-forest-labs/FLUX.2-klein-9B":             "image",
		"black-forest-labs/FLUX.2-klein-base-4B":        "image",
		"black-forest-labs/FLUX.2-klein-base-9B":        "image",
		"ideogram-ai/ideogram-4-fp8":                    "image",
		"krea/Krea-2-Turbo":                             "image",
		"openai/whisper-large-v3":                       "stt",
		"openai/whisper-large-v3-turbo":                 "stt",
		"playgroundai/playground-v2.5-1024px-aesthetic": "image",
		"stabilityai/stable-diffusion-3.5-large":        "image",
		"stabilityai/stable-diffusion-3.5-large-turbo":  "image",
		"stabilityai/stable-diffusion-xl-base-1.0":      "image",
		"tencent/HunyuanImage-3.0":                      "image",
	},
	"huggingface": {
		"HiDream-ai/HiDream-I1-Fast":                    "image",
		"Qwen/Qwen-Image":                               "image",
		"Qwen/Qwen-Image-2512":                          "image",
		"Qwen/Qwen-Image-Edit":                          "image",
		"Qwen/Qwen-Image-Edit-2509":                     "image",
		"Qwen/Qwen-Image-Edit-2511":                     "image",
		"Tongyi-MAI/Z-Image-Turbo":                      "image",
		"black-forest-labs/FLUX.1-Kontext-dev":          "image",
		"black-forest-labs/FLUX.1-Krea-dev":             "image",
		"black-forest-labs/FLUX.1-dev":                  "image",
		"black-forest-labs/FLUX.1-schnell":              "image",
		"black-forest-labs/FLUX.2-dev":                  "image",
		"black-forest-labs/FLUX.2-klein-4B":             "image",
		"black-forest-labs/FLUX.2-klein-9B":             "image",
		"black-forest-labs/FLUX.2-klein-base-4B":        "image",
		"black-forest-labs/FLUX.2-klein-base-9B":        "image",
		"ideogram-ai/ideogram-4-fp8":                    "image",
		"krea/Krea-2-Turbo":                             "image",
		"openai/whisper-large-v3":                       "stt",
		"openai/whisper-large-v3-turbo":                 "stt",
		"playgroundai/playground-v2.5-1024px-aesthetic": "image",
		"stabilityai/stable-diffusion-3.5-large":        "image",
		"stabilityai/stable-diffusion-3.5-large-turbo":  "image",
		"stabilityai/stable-diffusion-xl-base-1.0":      "image",
		"tencent/HunyuanImage-3.0":                      "image",
	},
	"mimo": {
		"mimo-v2.5-tts": "tts",
	},
	"gemini-web": {
		"gemini-image": "image",
	},
	"minimax": {
		"minimax-image-01": "image",
		"speech-01-hd":     "tts",
		"speech-01-turbo":  "tts",
		"speech-02-hd":     "tts",
		"speech-02-turbo":  "tts",
		"speech-2.6-hd":    "tts",
		"speech-2.6-turbo": "tts",
		"speech-2.8-hd":    "tts",
		"speech-2.8-turbo": "tts",
	},
	"minimax-cn": {
		"speech-01-hd":     "tts",
		"speech-01-turbo":  "tts",
		"speech-02-hd":     "tts",
		"speech-02-turbo":  "tts",
		"speech-2.6-hd":    "tts",
		"speech-2.6-turbo": "tts",
		"speech-2.8-hd":    "tts",
		"speech-2.8-turbo": "tts",
	},
	"mistral": {
		"mistral-embed":             "embedding",
		"mistral-moderation-latest": "moderation",
	},
	"nanobanana": {
		"nanobanana-flash": "image",
		"nanobanana-pro":   "image",
	},
	"nb": {
		"nanobanana-flash": "image",
		"nanobanana-pro":   "image",
	},
	"nebius": {
		"Qwen/Qwen3-Embedding-8B": "embedding",
	},
	"nvidia": {
		"fastpitch":                                      "tts",
		"nvidia/nemotron-3.5-embed-8b":                   "embedding",
		"nemotron-3.5-embed-8b":                          "embedding",
		"nvidia/nemotron-3.5-embed-1b":                   "embedding",
		"nemotron-3.5-embed-1b":                          "embedding",
		"nvidia/nemotron-3-embed-1b":                     "embedding",
		"nemotron-3-embed-1b":                            "embedding",
		"nvidia/nv-embedqa-mistral-7b-v2":                "embedding",
		"nv-embedqa-mistral-7b-v2":                       "embedding",
		"nvidia/embed-qa-4":                              "embedding",
		"embed-qa-4":                                     "embedding",
		"nvidia/llama-3.2-nemoretriever-1b-vlm-embed-v1": "embedding",
		"llama-3.2-nemoretriever-1b-vlm-embed-v1":        "embedding",
		"nvidia/llama-3.2-nv-embedqa-1b-v1":              "embedding",
		"llama-3.2-nv-embedqa-1b-v1":                     "embedding",
		"nvidia/nvclip":                                  "embedding",
		"nvclip":                                         "embedding",
		"parakeet-ctc-1.1b-asr":                          "stt",
		"nvidia/parakeet-ctc-1.1b-asr":                   "stt",
		"tacotron2":                                      "tts",
	},
	// ollama-local's phonon family is speech synthesis: the registry kind is
	// load-bearing because the id carries no "tts" signal, so the name-based
	// rule in capabilities.go cannot reach it (upstream ollama-local.js
	// ttsConfig, commit 31a9d262).
	"ollama-local": {
		"clef":                    "systemone",
		"clef-flash":              "systemone",
		"phonon:latest":           "tts",
		"phonon":                  "tts",
		"phonon:multilingual":     "tts",
		"phonon:40m-multilingual": "tts",
		"phonon:en":               "tts",
		"phonon:31m-en":           "tts",
		"phonon:40m-en":           "tts",
		"phonon:de":               "tts",
		"phonon:40m-de":           "tts",
		"phonon:es":               "tts",
		"phonon:40m-es":           "tts",
		"phonon:fr":               "tts",
		"phonon:40m-fr":           "tts",
		"phonon:pt":               "tts",
		"phonon:40m-pt":           "tts",
		// ollama-local embedding families (upstream decolua/9router@10cd6c08,
		// ollama.com/search?c=embedding): 97 tags across 14 families, all
		// kind "embedding" so they stay out of the LLM list and resolve on
		// the /v1/embeddings lane.
		"nomic-embed-text":                                "embedding",
		"nomic-embed-text:latest":                         "embedding",
		"nomic-embed-text:v1.5":                           "embedding",
		"nomic-embed-text:137m-v1.5-fp16":                 "embedding",
		"nomic-embed-text-v2-moe":                         "embedding",
		"nomic-embed-text-v2-moe:latest":                  "embedding",
		"qwen3-embedding":                                 "embedding",
		"qwen3-embedding:latest":                          "embedding",
		"qwen3-embedding:8b":                              "embedding",
		"qwen3-embedding:8b-q4_K_M":                       "embedding",
		"qwen3-embedding:8b-q8_0":                         "embedding",
		"qwen3-embedding:8b-fp16":                         "embedding",
		"qwen3-embedding:4b":                              "embedding",
		"qwen3-embedding:4b-q4_K_M":                       "embedding",
		"qwen3-embedding:4b-q8_0":                         "embedding",
		"qwen3-embedding:4b-fp16":                         "embedding",
		"qwen3-embedding:0.6b":                            "embedding",
		"qwen3-embedding:0.6b-q8_0":                       "embedding",
		"qwen3-embedding:0.6b-fp16":                       "embedding",
		"bge-m3":                                          "embedding",
		"bge-m3:latest":                                   "embedding",
		"bge-m3:567m":                                     "embedding",
		"bge-m3:567m-fp16":                                "embedding",
		"bge-large":                                       "embedding",
		"bge-large:latest":                                "embedding",
		"bge-large:335m":                                  "embedding",
		"bge-large:335m-en-v1.5-fp16":                     "embedding",
		"mxbai-embed-large":                               "embedding",
		"mxbai-embed-large:latest":                        "embedding",
		"mxbai-embed-large:335m":                          "embedding",
		"mxbai-embed-large:v1":                            "embedding",
		"mxbai-embed-large:335m-v1-fp16":                  "embedding",
		"embeddinggemma":                                  "embedding",
		"embeddinggemma:latest":                           "embedding",
		"embeddinggemma:300m":                             "embedding",
		"embeddinggemma:300m-bf16":                        "embedding",
		"embeddinggemma:300m-qat-q4_0":                    "embedding",
		"embeddinggemma:300m-qat-q8_0":                    "embedding",
		"embeddinggemma-2":                                "embedding",
		"embeddinggemma-2:latest":                         "embedding",
		"embeddinggemma-2:740m":                           "embedding",
		"embeddinggemma-2:740m-bf16":                      "embedding",
		"embeddinggemma-2:740m-q8_0":                      "embedding",
		"embeddinggemma-2:570m":                           "embedding",
		"embeddinggemma-2:570m-bf16-text-audio":           "embedding",
		"embeddinggemma-2:570m-q8_0-text-audio":           "embedding",
		"embeddinggemma-2:440m":                           "embedding",
		"embeddinggemma-2:440m-bf16-text-vision":          "embedding",
		"embeddinggemma-2:440m-q8_0-text-vision":          "embedding",
		"embeddinggemma-2:270m":                           "embedding",
		"embeddinggemma-2:270m-bf16-text":                 "embedding",
		"embeddinggemma-2:270m-q8_0-text":                 "embedding",
		"all-minilm":                                      "embedding",
		"all-minilm:latest":                               "embedding",
		"all-minilm:33m":                                  "embedding",
		"all-minilm:22m":                                  "embedding",
		"all-minilm:l12-v2":                               "embedding",
		"all-minilm:l6-v2":                                "embedding",
		"all-minilm:33m-l12-v2-fp16":                      "embedding",
		"all-minilm:22m-l6-v2-fp16":                       "embedding",
		"snowflake-arctic-embed":                          "embedding",
		"snowflake-arctic-embed:latest":                   "embedding",
		"snowflake-arctic-embed:335m":                     "embedding",
		"snowflake-arctic-embed:137m":                     "embedding",
		"snowflake-arctic-embed:110m":                     "embedding",
		"snowflake-arctic-embed:33m":                      "embedding",
		"snowflake-arctic-embed:22m":                      "embedding",
		"snowflake-arctic-embed:l":                        "embedding",
		"snowflake-arctic-embed:m":                        "embedding",
		"snowflake-arctic-embed:m-long":                   "embedding",
		"snowflake-arctic-embed:s":                        "embedding",
		"snowflake-arctic-embed:xs":                       "embedding",
		"snowflake-arctic-embed:335m-l-fp16":              "embedding",
		"snowflake-arctic-embed:137m-m-long-fp16":         "embedding",
		"snowflake-arctic-embed:110m-m-fp16":              "embedding",
		"snowflake-arctic-embed:33m-s-fp16":               "embedding",
		"snowflake-arctic-embed:22m-xs-fp16":              "embedding",
		"snowflake-arctic-embed2":                         "embedding",
		"snowflake-arctic-embed2:latest":                  "embedding",
		"snowflake-arctic-embed2:568m":                    "embedding",
		"snowflake-arctic-embed2:568m-l-fp16":             "embedding",
		"granite-embedding":                               "embedding",
		"granite-embedding:latest":                        "embedding",
		"granite-embedding:278m":                          "embedding",
		"granite-embedding:30m":                           "embedding",
		"granite-embedding:30m-en":                        "embedding",
		"granite-embedding:278m-fp16":                     "embedding",
		"granite-embedding:30m-en-fp16":                   "embedding",
		"paraphrase-multilingual":                         "embedding",
		"paraphrase-multilingual:latest":                  "embedding",
		"paraphrase-multilingual:278m":                    "embedding",
		"paraphrase-multilingual:278m-mpnet-base-v2-fp16": "embedding",
		"laya":                           "embedding",
		"laya:latest":                    "embedding",
		"laya:421m-english-bf16":         "embedding",
		"laya:322m-multilingual-bf16":    "embedding",
		"laya:421m-typed-decisions-bf16": "embedding"},
	"oc": {
		"jev-1.13-free": "systemone",
	},
	"ocg": {
		"jev-1.14": "systemone",
	},
	"opencode-go": {
		"jev-1.14": "systemone",
	},
	"ocz": {
		"jev-1.13":      "systemone",
		"jev-1.13-free": "systemone",
	},
	"openai": {
		"dall-e-2":               "image",
		"dall-e-3":               "image",
		"gpt-4o-mini-transcribe": "stt",
		"gpt-4o-mini-tts":        "tts",
		"gpt-4o-transcribe":      "stt",
		"gpt-image-1":            "image",
		"gpt-image-2.5":          "image",
		"gpt-image-2.5-flare":    "image",
		"gpt-image-2.5-sunburst": "image",
		"text-embedding-3-large": "embedding",
		"text-embedding-3-small": "embedding",
		"text-embedding-ada-002": "embedding",
		"tts-1":                  "tts",
		"tts-1-hd":               "tts",
		"whisper-1":              "stt",
	},
	"opencode": {
		"jev-1.13-free": "systemone",
	},
	"opencode-zen": {
		"jev-1.13":      "systemone",
		"jev-1.13-free": "systemone",
	},
	"openrouter": {
		"black-forest-labs/FLUX.1-schnell":          "image",
		"bytedance/seedance-2.0":                    "video",
		"google/imagen-3.0-generate-002":            "image",
		"google/veo-3.1":                            "video",
		"nvidia/llama-nemotron-embed-vl-1b-v2:free": "embedding",
		"openai/dall-e-3":                           "image",
		"openai/gpt-4o-mini-tts":                    "tts",
		"elevenlabs/eleven-v4-turbo":                "tts",
		"fish-audio/drama-3":                        "tts",
		"openai/gpt-image-1":                        "image",
		"openai/sora-2-pro":                         "video",
		"openai/text-embedding-3-large":             "embedding",
		"openai/text-embedding-3-small":             "embedding",
		"openai/text-embedding-ada-002":             "embedding",
		"openai/tts-1":                              "tts",
		"openai/tts-1-hd":                           "tts",
		"perplexity/pplx-embed-v1-0.6b":             "embedding",
		"perplexity/pplx-embed-v1-4b":               "embedding",
		"qwen/qwen3-embedding-8b":                   "embedding",
		"typesafe/jev-1.13":                         "systemone",
	},
	"recraft": {
		"recraftv2": "image",
		"recraftv3": "image",
	},
	"runway": {
		"gen3a_turbo":      "video",
		"gen4_image":       "image",
		"gen4_image_turbo": "image",
		"gen4_turbo":       "video",
	},
	"runwayml": {
		"gen3a_turbo":      "video",
		"gen4_image":       "image",
		"gen4_image_turbo": "image",
		"gen4_turbo":       "video",
	},
	"sdwebui": {
		"sdxl-base-1.0":         "image",
		"stable-diffusion-v1-5": "image",
	},
	"selfhosted-embedding": {
		"embedding": "embedding",
	},
	"selfhosted-stt": {
		"whisper-1": "stt",
	},
	"selfhosted-tts": {
		"kokoro": "tts",
	},
	"stability": {
		"sd3.5-large":        "image",
		"sd3.5-large-turbo":  "image",
		"sd3.5-medium":       "image",
		"stable-image-core":  "image",
		"stable-image-ultra": "image",
	},
	"stability-ai": {
		"sd3.5-large":        "image",
		"sd3.5-large-turbo":  "image",
		"sd3.5-medium":       "image",
		"stable-image-core":  "image",
		"stable-image-ultra": "image",
	},
	"together": {
		"BAAI/bge-large-en-v1.5":                    "embedding",
		"togethercomputer/m2-bert-80M-8k-retrieval": "embedding",
	},
	"venice": {
		"flux-2-pro":              "image",
		"gpt-image-2":             "image",
		"text-embedding-3-large":  "embedding",
		"text-embedding-bge-m3":   "embedding",
		"text-embedding-qwen3-8b": "embedding",
		"venice-sd35":             "image",
	},
	"v1m": {
		"rev-latest":          "systemone",
		"v1m-decision-engine": "systemone",
	},
	"nace": {
		"drex-max":  "systemone",
		"drex-v2.0": "systemone",
	},
	"vertex": {
		"veo-2.0-generate-001":          "video",
		"veo-3.0-generate-001":          "video",
		"veo-3.1-fast-generate-preview": "video",
		"veo-3.1-generate-preview":      "video",
	},
	"voyage": {
		"voyage-3-large":        "embedding",
		"voyage-3.5":            "embedding",
		"voyage-3.5-lite":       "embedding",
		"voyage-code-3":         "embedding",
		"voyage-finance-2":      "embedding",
		"voyage-law-2":          "embedding",
		"voyage-multilingual-2": "embedding",
	},
	"voyage-ai": {
		"voyage-3-large":        "embedding",
		"voyage-3.5":            "embedding",
		"voyage-3.5-lite":       "embedding",
		"voyage-code-3":         "embedding",
		"voyage-finance-2":      "embedding",
		"voyage-law-2":          "embedding",
		"voyage-multilingual-2": "embedding",
	},
	"vx": {
		"veo-2.0-generate-001":          "video",
		"veo-3.0-generate-001":          "video",
		"veo-3.1-fast-generate-preview": "video",
		"veo-3.1-generate-preview":      "video",
	},
	"xai": {
		"grok-2-image-1212":         "image",
		"grok-imagine-video":        "video",
		"grok-tts":                  "tts",
		"grok-voice-transcribe-2.0": "stt",
	},
	"xiaomi-mimo": {
		"mimo-v2.5-tts": "tts",
	},
	// The Token Plan catalog declares its speech ids with a service kind
	// (upstream decolua/9router@5e54377b): the ASR id carries no name signal,
	// so without these rows /v1/models publishes it as an LLM.
	"xiaomi-tokenplan": {
		"mimo-v2.5-asr":             "stt",
		"mimo-v2.5-tts":             "tts",
		"mimo-v2.5-tts-voiceclone":  "tts",
		"mimo-v2.5-tts-voicedesign": "tts",
	},
	"xmtp": {
		"mimo-v2.5-asr":             "stt",
		"mimo-v2.5-tts":             "tts",
		"mimo-v2.5-tts-voiceclone":  "tts",
		"mimo-v2.5-tts-voicedesign": "tts",
	},
	"hcnsec": {
		"Qwen3-Embedding-8B": "embedding",
		"stepaudio-2.5-asr":  "stt",
		"stepaudio-2.5-tts":  "tts",
	},
	"hc": {
		"Qwen3-Embedding-8B": "embedding",
		"stepaudio-2.5-asr":  "stt",
		"stepaudio-2.5-tts":  "tts",
	},
	// DeepRelay declares chat, embedding, image and video on one /v1 lane;
	// the non-chat ids are marked so /v1/models keeps them out of the LLM list.
	"deeprelay": {
		"deeprelay/qwen3-embedding-8b": "embedding",
		"deeprelay/seedream-4.0":       "image",
		"deeprelay/wan2.7-t2v":         "video",
	},
}

// GetProviderModelKind returns the declared service kind for a model ("image",
// "tts", ...) or "" when the model is a plain LLM entry. Unknown providers or
// models return "" so callers can fall back to the id heuristic upstream also
// uses for dynamic catalogs.
// serviceKindTTS is the ProviderModelKinds value for speech synthesis. The
// string is the stored wire value and must not change.
const serviceKindTTS = "tts"

func GetProviderModelKind(aliasOrID, modelID string) string {
	lookup := func(providerKey string) string {
		byModel, ok := ProviderModelKinds[providerKey]
		if !ok {
			return ""
		}
		if kind, ok := byModel[modelID]; ok {
			return kind
		}
		// Try stripped form if modelID carried provider prefix
		if stripped := strings.TrimPrefix(modelID, providerKey+"/"); stripped != modelID {
			if kind, ok := byModel[stripped]; ok {
				return kind
			}
		}
		// Try prefixed form if entry in map carries provider prefix
		if kind, ok := byModel[providerKey+"/"+modelID]; ok {
			return kind
		}
		return ""
	}

	if kind := lookup(aliasOrID); kind != "" {
		return kind
	}
	if canon, ok := ProviderAliasMap[aliasOrID]; ok {
		if kind := lookup(canon); kind != "" {
			return kind
		}
	}
	return ""
}

// IsFreeTierModel reports whether a registry model id is a free-tier entry.
// Upstream marks free models with a trailing ":free", "/free" or "-free"
// (open-sse/providers/registry model arrays), e.g. "deepseek-v4.1-flash:free".
func IsFreeTierModel(modelID string) bool {
	return strings.HasSuffix(modelID, ":free") ||
		strings.HasSuffix(modelID, "/free") ||
		strings.HasSuffix(modelID, "-free")
}

// GetProviderModels returns the list of models for a provider or alias.
func GetProviderModels(aliasOrID string) []string {
	if models, ok := ProviderModels[aliasOrID]; ok {
		return models
	}
	if canon, ok := ProviderAliasMap[aliasOrID]; ok {
		if models, ok := ProviderModels[canon]; ok {
			return models
		}
	}
	return nil
}

func UpstreamModelID(provider, model string) string {
	if model == "" {
		return model
	}
	for _, m := range GetProviderModels(provider) {
		if m == model {
			return model
		}
	}
	if ResolveAlias(provider) == "nvidia" && !strings.Contains(model, "/") {
		return "nvidia/" + model
	}
	return model
}

// ProviderModelPayloadShapes maps a provider/model to the payload shape it
// expects on the System One lane: "fields" for extraction models, "questions"
// for decision models. A missing entry defaults to "questions".
var ProviderModelPayloadShapes = map[string]map[string]string{
	"cloudflare-ai": {
		"@cf/cloudflare/clairic": "fields",
	},
	"cf": {
		"@cf/cloudflare/clairic": "fields",
	},
}

// ProviderModelUpstreamIDs maps a provider/model to the short selector the
// upstream System One endpoint expects. A missing entry forwards the model id.
var ProviderModelUpstreamIDs = map[string]map[string]string{
	"cloudflare-ai": {
		"@cf/cloudflare/clef":       "clef",
		"@cf/cloudflare/clef-omni":  "clef-omni",
		"@cf/cloudflare/clef-flash": "clef-flash",
		"@cf/cloudflare/clairic":    "clairic",
	},
	"cf": {
		"@cf/cloudflare/clef":       "clef",
		"@cf/cloudflare/clef-omni":  "clef-omni",
		"@cf/cloudflare/clef-flash": "clef-flash",
		"@cf/cloudflare/clairic":    "clairic",
	},
}

// GetProviderModelPayloadShape returns the payload shape for provider/model.
func GetProviderModelPayloadShape(provider, model string) string {
	canon := ResolveAlias(provider)
	for _, p := range []string{provider, canon} {
		if m, ok := ProviderModelPayloadShapes[p]; ok {
			if s, ok := m[model]; ok {
				return s
			}
		}
	}
	return "questions"
}

// GetProviderModelUpstreamID returns the upstream selector for provider/model.
func GetProviderModelUpstreamID(provider, model string) string {
	canon := ResolveAlias(provider)
	for _, p := range []string{provider, canon} {
		if m, ok := ProviderModelUpstreamIDs[p]; ok {
			if id, ok := m[model]; ok {
				return id
			}
		}
	}
	return model
}
