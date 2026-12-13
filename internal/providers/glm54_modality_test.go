package providers

import "testing"

// glm-5.4 takes image, video and document input on every lane that serves it
// (upstream decolua/9router#1c6051a9). The zcode lane carries an exact entry;
// every other lane resolves through the *glm-5.4* pattern, which must carry the
// same modality flags and the 1M window rather than the *glm-5* floor.
func TestGLM54AcceptsImageVideoAndDocumentInput(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
	}{
		{"zcode", "glm-5.4"},
		{"zai", "glm-5.4"},
		{"zai", "vendor/glm-5.4"},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			InvalidateCapabilitiesCache()
			d := GetCapabilitiesDetailForModel(tc.provider, tc.model)
			if !d.Vision {
				t.Errorf("vision = false, want true")
			}
			if !d.VideoInput {
				t.Errorf("videoInput = false, want true")
			}
			if !d.PDF {
				t.Errorf("pdf = false, want true")
			}
			if d.ContextWindow != 1000000 {
				t.Errorf("contextWindow = %d, want 1000000", d.ContextWindow)
			}
		})
	}
}

// The older floor must not regress: an id the new pattern does not match still
// resolves through *glm-5* at 200k.
func TestGLM54PatternDoesNotWidenOtherGLMModels(t *testing.T) {
	InvalidateCapabilitiesCache()
	d := GetCapabilitiesDetailForModel("zai", "glm-5.1")
	if d.ContextWindow != 200000 {
		t.Errorf("glm-5.1 contextWindow = %d, want 200000", d.ContextWindow)
	}
}
