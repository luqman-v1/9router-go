package providers

import (
	"regexp"
	"strings"
)

// Name-based vision detection — last resort when neither the catalog file nor
// the capability tables know a model. Vendors put the modality in the id
// ("qwen3-vl-plus", "glm-4.6v", "deepseek-v4-flash-vision-exp"), so a custom or
// freshly released model still gets image input instead of silently dropping it.
//
// Only ever turns vision ON. Never used to turn a declared capability off.
//
// Port of open-sse/providers/visionPatterns.js.

const nameSep = "[-_/:.]"

var notVisionName = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`(^|` + nameSep + `)(image|img)(` + nameSep + `|$)`,
	"stable-image", "gen[0-9]_image", "nanobanana", "imagine",
	"t2v", "i2v", "flux", "dall", "sdxl", "diffusion",
	"embed", "rerank", "guard", "moderation",
	"tts", "stt", "whisper", "voice", "speech", "audio",
}, "|"))

var visionName = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`(^|` + nameSep + `)(vision|vl|vlm|multimodal|omni|visual)(` + nameSep + `|$)`,
	`[0-9]\.[0-9]+v(` + nameSep + `|$)`,
	`(^|` + nameSep + `)glm-[0-9]+v(` + nameSep + `|$)`,
	"(^|[-_/:.])(llava|pixtral|internvl|cogvlm|minicpm-v|moondream|idefics|fuyu)",
}, "|"))

func looksLikeVisionModel(modelID string) bool {
	if modelID == "" {
		return false
	}
	id := strings.ToLower(modelID)
	if notVisionName.MatchString(id) {
		return false
	}
	return visionName.MatchString(id)
}
