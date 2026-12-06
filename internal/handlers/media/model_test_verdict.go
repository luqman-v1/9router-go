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

// cooldownVerdict reports whether a probe error means "this account is parked,
// nothing was ever asked of the model", and when the park lifts.
//
// The classification is deliberately a whitelist of gateway-authored sentences
// and is status-agnostic: the same selector error reaches the dashboard as a
// 502 on the chat lane and as a 404 on every media lane, because the media
// handlers answer their own pre-forward failures. Gating on one status would
// leave embedding, image, tts, stt, video and systemone providers painting
// untested models red while the account is in cooldown.
//
// It is also deliberately NOT a deny-list of rate-limit-ish words. A
// model-scoped quota refusal (a 429 the router records per-model rather than
// account-wide) never clears by waiting, and labelling it "blocked" would
// promise the operator a reset that cannot come.
func cooldownVerdict(errText string) (resetAt string, blocked bool) {
	for _, marker := range cooldownMarkers {
		if !strings.Contains(errText, marker) {
			continue
		}
		return extractEarliestReset(errText), true
	}
	return "", false
}

// extractEarliestReset pulls the RFC3339 stamp out of the selector's cooldown
// sentence. It returns "" when the text carries no stamp, which is the honest
// answer: the operator learns the account is parked, not when it frees up.
//
// The parse is the real validation. A bare token cut would hand back whatever
// ran up to the next delimiter, and probeDetail truncates at probeTextLimit,
// so a long provider name can leave a half-written stamp at the end of the
// body. Anything that does not parse is discarded rather than displayed.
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

// verdictForKind answers "did this endpoint return the thing it is for".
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

// chatVerdict reads the Chat Completions shape. The rejections matter in order:
// an error envelope under HTTP 200 (a gateway in front of the provider
// answering for it), a provider-reported status that is not success, then no
// completion at all. A length-limited reasoning reply is a pass: that model
// spent its budget on chain-of-thought and said so, which is a working
// connection (issue #3010).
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
