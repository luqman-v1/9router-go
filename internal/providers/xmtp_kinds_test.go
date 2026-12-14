package providers

import "testing"

// xiaomi-tokenplan's live catalog carries speech models that upstream marks
// with a service kind (decolua/9router@5e54377b); the catalog rows landed
// here without the matching ProviderModelKinds entries.
func TestXiaomiTokenPlanModelKinds(t *testing.T) {
	for _, key := range []string{"xiaomi-tokenplan", "xmtp"} {
		for model, want := range map[string]string{
			"mimo-v2.5-asr":             "stt",
			"mimo-v2.5-tts":             "tts",
			"mimo-v2.5-tts-voiceclone":  "tts",
			"mimo-v2.5-tts-voicedesign": "tts",
		} {
			if got := GetProviderModelKind(key, model); got != want {
				t.Errorf("GetProviderModelKind(%q, %q) = %q, want %q", key, model, got, want)
			}
		}
	}
}
