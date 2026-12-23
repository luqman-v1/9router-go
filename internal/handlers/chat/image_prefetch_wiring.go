package chat

import (
	"context"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// inlineImageTargets are the providers whose wire format cannot fetch a remote
// URL itself, so an inbound `http(s)` image reference would reach the model as
// a dead string. Ported from open-sse/translator/concerns/prefetch.js
// (TARGETS_NEED_BASE64); anything not listed here keeps remote URLs as-is.
//
// Upstream keys that set by wire *format*; this table keys it by provider id,
// and the difference is deliberate rather than an oversight. ProviderConfig
// .Format in this repository carries only the two Gemini variants and "claude"
// — it has no "kiro" or "commandcode" value to compare against — so the id is
// where those providers' wire format is actually recorded. A provider that
// routes a single model onto a different format is covered separately, by the
// model's own declared TargetFormat in wantsInlineImages.
var inlineImageTargets = map[string]bool{
	"gemini":      true,
	"gemini-cli":  true,
	"vertex":      true,
	"antigravity": true,
	"ollama":      true,
	"kiro":        true,
	"commandcode": true,
}

var imagePrefetchOpts = translator.PrefetchOptions{}

func wantsInlineImages(provider, model string, cfg *providers.ProviderConfig) bool {
	if inlineImageTargets[provider] {
		return true
	}
	if cfg != nil && cfg.IsGeminiNative() {
		return true
	}
	formats, declared := providers.GetModelFormats(provider, model)
	return declared && formats.TargetFormat == providers.FormatGemini
}

func prefetchImagesForTarget(ctx context.Context, provider, model string, cfg *providers.ProviderConfig, body []byte) []byte {
	if !wantsInlineImages(provider, model, cfg) {
		return body
	}
	return translator.PrefetchInlineImages(ctx, body, imagePrefetchOpts)
}
