package executor

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// WorkBuddy (Tencent) gateway compliance — conversation attribution headers.
// Mirrors upstream decolua/9router 91c02d64 (open-sse/utils/workbuddy.js).
//
// The gateway attributes each request to a conversation and a turn, and
// rejects shapes it reads as a competing client or a replay. The ids below
// are derived, not invented: the same conversation keeps one id across
// retries, and the same unanswered user turn keeps one request id, so a
// retried turn reads as the same turn rather than a new one.

const workbuddyUAVersion = "5.5.6"

// workbuddyID derives a stable WorkBuddy attribution id: the first 32 hex
// chars of sha256("<UA>|<kind>|<key>"), which is upstream idFor.
func workbuddyID(kind, key string) string {
	sum := sha256.Sum256([]byte(workbuddyUATag + "|" + kind + "|" + key))
	return hex.EncodeToString(sum[:])[:32]
}

const workbuddyUATag = "WorkBuddy/" + workbuddyUAVersion

// withWorkbuddyHeaders attaches the conversation-attribution headers the
// gateway requires on every chat request (upstream withWorkbuddyHeaders).
func withWorkbuddyHeaders(h map[string]any, body map[string]any) {
	messageID := workbuddyRandomHex()
	setWorkbuddyHeader(h, "X-Conversation-Message-ID", messageID)
	setWorkbuddyHeader(h, "X-Request-ID", messageID)
	conv := workbuddyConversationKey(body)
	turn := workbuddyTurnKey(body)
	if turn != "" {
		setWorkbuddyHeader(h, "X-Conversation-Request-ID", workbuddyID("turn", conv+"|"+turn))
	} else {
		setWorkbuddyHeader(h, "X-Conversation-Request-ID", messageID)
	}
	if conv != "" {
		setWorkbuddyHeader(h, "X-Conversation-ID", workbuddyID("conversation", conv))
	}
}

func setWorkbuddyHeader(h map[string]any, name, value string) {
	if h == nil {
		return
	}
	// An existing value wins only when the channel already set it; the
	// executor's map is built fresh per request, so this is the first write.
	h[name] = value
}

// workbuddyRandomHex mints a random 16-byte hex id (upstream randomBytes(16)).
func workbuddyRandomHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand is available everywhere this binary ships; a failure
		// here would take the whole process down, so fall back to a
		// time-derived value rather than panicking on a request path.
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// workbuddySessionOf reads the session key a client pinned, if any.
func workbuddySessionOf(body map[string]any) string {
	if body == nil {
		return ""
	}
	if s, ok := body["session_id"].(string); ok && s != "" {
		return s
	}
	if s, ok := body["prompt_cache_key"].(string); ok && s != "" {
		return s
	}
	return ""
}

// workbuddyConversationKey derives the conversation id input: the session id
// when the client pinned one, else a signature of the first user message.
func workbuddyConversationKey(body map[string]any) string {
	if session := workbuddySessionOf(body); session != "" {
		return "session:" + session
	}
	messages, _ := body["messages"].([]any)
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := message["role"].(string); role != "user" {
			continue
		}
		if sig := workbuddySignatureOf(message["content"]); sig != "" {
			return "first:" + sig
		}
	}
	return ""
}

// workbuddySignatureOf fingerprints a message's content: text verbatim, and
// a short hash for every non-text, non-tool-result part, so an image or a
// file block still separates conversations without shipping its bytes.
func workbuddySignatureOf(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var out strings.Builder
		for _, raw := range v {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			t, _ := part["type"].(string)
			switch t {
			case "", "text":
				if text, ok := part["text"].(string); ok {
					out.WriteString(text)
				}
			case "tool_result", "tool-result":
				// carried by the tool sequence, not the signature
			default:
				digest := sha256.Sum256(workbuddyMustJSON(part))
				out.WriteString("[" + t + ":" + hex.EncodeToString(digest[:])[:8] + "]")
			}
		}
		return out.String()
	default:
		return ""
	}
}

// workbuddyTurnKey fingerprints the unanswered user turn: the last user
// message whose preceding message is not a tool result and not an assistant
// carrying tool_calls (that is, a turn the model has not answered yet).
func workbuddyTurnKey(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	for i := len(messages) - 1; i >= 0; i-- {
		message, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		if role, _ := message["role"].(string); role != "user" || workbuddyAnsweredBefore(messages, i) {
			continue
		}
		if sig := workbuddySignatureOf(message["content"]); sig != "" {
			return fmt.Sprintf("u%d:%s", i, sig)
		}
		return ""
	}
	return ""
}

// workbuddyAnsweredBefore reports whether the message before index answers
// the turn at index (a tool result, or an assistant turn with tool_calls).
func workbuddyAnsweredBefore(messages []any, index int) bool {
	if index <= 0 {
		return false
	}
	previous, ok := messages[index-1].(map[string]any)
	if !ok {
		return false
	}
	if role, _ := previous["role"].(string); role == "tool" {
		return true
	}
	if role, _ := previous["role"].(string); role == "assistant" {
		if calls, ok := previous["tool_calls"].([]any); ok && len(calls) > 0 {
			return true
		}
	}
	return false
}

func workbuddyMustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
