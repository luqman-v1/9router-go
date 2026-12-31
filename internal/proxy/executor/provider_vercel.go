package executor

import (
	"net/http"
)

// ForwardVercelAIGateway forwards to the Vercel AI Gateway chat lane. The
// gateway streams chat-lane thinking under the OpenRouter-style aliases
// (delta.reasoning and reasoning_details[]) rather than reasoning_content,
// so the passthrough lift runs for this lane only; it is a no-op when the
// upstream already emits reasoning_content. Port of upstream quirks
// reasoningAliasFields on the vercel-ai-gateway registry entry
// (decolua/9router 4ce08eec).
func ForwardVercelAIGateway(w http.ResponseWriter, req *Request) error {
	req.LiftReasoningAliases = true
	return ForwardOpenAI(w, req)
}
