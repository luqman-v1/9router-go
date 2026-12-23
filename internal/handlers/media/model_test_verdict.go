package media

import (
	"strings"
	"time"
)

// cooldownMarkers are the exact sentences the gateway itself emits when every
// account for a provider is parked. Both are produced by this codebase and
// neither is a provider's wording, so matching on them cannot sweep in an
// upstream quota message.
var cooldownMarkers = []string{
	// getBestConnection, when no account is selectable and none is excluded
	// for another reason (internal/handlers/chat/connections.go).
	"(all in cooldown, earliest reset ",
	// The combo lane, when every combo entry came back retryable
	// (internal/handlers/chat/combo.go).
	"all connections for this provider are rate-limited",
}

func cooldownVerdict(errText string) (resetAt string, blocked bool) {
	for _, marker := range cooldownMarkers {
		if !strings.Contains(errText, marker) {
			continue
		}
		return extractEarliestReset(errText), true
	}
	return "", false
}

func extractEarliestReset(errText string) string {
	const marker = "earliest reset "
	idx := strings.Index(errText, marker)
	if idx == -1 {
		return ""
	}
	for _, field := range strings.Fields(errText[idx+len(marker):]) {
		candidate := strings.Trim(field, ");,\r\n\t")
		if _, err := time.Parse(time.RFC3339, candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func verdictForKind(kind string, parsed probeBody, status int) testModelResult {
	switch kind {
	case "embedding":
		if !parsed.hasEmbedding() {
			return testModelResult{Status: status, Error: "Provider returned no embedding data"}
		}
	case "image":
		if !parsed.hasImages() {
			return testModelResult{Status: status, Error: "Provider returned no image data for this model"}
		}
	case "video":
		// A video job endpoint answers with the job it created, not with media:
		// an id, a status, or a remote url. Only a body carrying none of those
		// is a probe that found nothing.
		if !parsed.hasVideoJob() {
			return testModelResult{Status: status, Error: "Provider returned no video job for this model"}
		}
	case "tts":
		if !parsed.hasAudio() {
			return testModelResult{Status: status, Error: "Provider returned no audio for this model"}
		}
	case "stt":
		if !parsed.hasText() {
			return testModelResult{Status: status, Error: "Provider returned no transcription text for this model"}
		}
	case "systemone":
		if !parsed.hasAnswers() {
			return testModelResult{Status: status, Error: "Provider returned no answers for this model"}
		}
	default:
		return chatVerdict(parsed, status)
	}
	return testModelResult{OK: true, Status: status}
}

func chatVerdict(parsed probeBody, status int) testModelResult {
	if msg, ok := parsed.errorMessage(); ok {
		return testModelResult{Status: status, Error: truncateDetail(msg, probeTextLimit)}
	}
	if ps, ok := parsed.providerStatusError(); ok {
		return testModelResult{
			Status: status,
			Error:  "Provider status " + ps.status + ": " + truncateDetail(ps.text, probeTextLimit),
		}
	}
	choice, ok := parsed.firstChoice()
	if !ok {
		return testModelResult{Status: status, Error: "Provider returned no completion choices for this model"}
	}
	if choice.finishReason == "length" && choice.reasoningOnly() {
		return testModelResult{OK: true, Status: status, Note: "reasoning-only response (length-limited)"}
	}
	return testModelResult{OK: true, Status: status}
}
