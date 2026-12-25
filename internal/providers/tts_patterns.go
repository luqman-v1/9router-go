package providers

import (
	"regexp"
	"strings"
)

// Name-based speech-synthesis detection — last resort when neither the
// registry's per-provider service kinds nor the capability tables know a model.
//
// It exists because the registry classification cannot reach a custom provider
// node: GetProviderModelKind needs an exact ProviderModelKinds[provider][model]
// hit, and an operator-defined node ("openai-compatible-chat-studio", prefix
// "studio") has no registry entry and no alias, so studio/gemini-3.8-flash-tts
// resolved with audioOutput false while its endpoint answered audio/wav. The
// same gap hits a builtin provider that carries a TTS id without declaring its
// kind (vertex, ag).
//
// Only ever turns audio output ON. Never used to turn a declared capability
// off — upstream advertises thinking levels for its TTS models, so clearing
// Reasoning here would break that parity (13 pairs in
// testdata/thinking_levels.json).
//
// Shaped after looksLikeVisionModel in vision_patterns.go, including the
// negative-first ordering.

var notTTSName = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`speech(` + nameSep + `|)to(` + nameSep + `|)text`,
	`text(` + nameSep + `|)to(` + nameSep + `|)speech(` + nameSep + `|)recognition`,
	`(^|` + nameSep + `)(stt|asr|whisper)(` + nameSep + `|$)`,
	`transcri`,
	`(^|` + nameSep + `)(voice(` + nameSep + `|)recognition)(` + nameSep + `|$)`,
}, "|"))

var ttsName = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`(^|` + nameSep + `)(tts|speech)(` + nameSep + `|$)`,
	`(^|` + nameSep + `)(tacotron[0-9]*|fastpitch|kokoro)(` + nameSep + `|$)`,
}, "|"))

func looksLikeTTSModel(modelID string) bool {
	if modelID == "" {
		return false
	}
	id := strings.ToLower(modelID)
	if notTTSName.MatchString(id) {
		return false
	}
	return ttsName.MatchString(id)
}
