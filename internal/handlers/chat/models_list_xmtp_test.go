package chat

import "testing"

// The Token Plan catalog's ASR id carries no tts/audio name signal, so the
// id heuristic alone publishes it as an LLM: the registry kind row is the
// only thing that keeps it out of /v1/models (upstream decolua/9router@5e54377b).
func TestModelsListExcludesXiaomiTokenPlanSpeech(t *testing.T) {
	for _, model := range []string{"mimo-v2.5-asr", "mimo-v2.5-tts", "mimo-v2.5-tts-voiceclone", "mimo-v2.5-tts-voicedesign"} {
		if isLLMModelEntry("xmtp", "xiaomi-tokenplan", "xiaomi-tokenplan", model, false) {
			t.Errorf("%q stays in the LLM list", model)
		}
	}
	for _, model := range []string{"mimo-v2.6-pro", "mimo-v2.6-flash"} {
		if !isLLMModelEntry("xmtp", "xiaomi-tokenplan", "xiaomi-tokenplan", model, false) {
			t.Errorf("%q dropped from the LLM list", model)
		}
	}
}
