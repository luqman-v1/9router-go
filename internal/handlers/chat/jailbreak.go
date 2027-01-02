package chat

import (
	"context"
	"strings"
	"sync"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/translator"
)

type requestJailbreakKey struct{}

type jailbreakAppliedKey struct{}

// withJailbreakApplied marks a request body whose jailbreak prompt has already
// been injected. A downstream helper that would otherwise inject again (the
// fusion judge hands its body to handleSingleModel) checks this marker, so one
// forwarded request carries the prompt and counts one usage at most once.
func withJailbreakApplied(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, jailbreakAppliedKey{}, true)
}

func jailbreakApplied(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	applied, _ := ctx.Value(jailbreakAppliedKey{}).(bool)
	return applied
}

type requestJailbreakHolder struct {
	mu  sync.Mutex
	doc map[string]*db.JailbreakDoc
}

func withRequestJailbreak(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestJailbreakKey{}).(*requestJailbreakHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestJailbreakKey{}, &requestJailbreakHolder{doc: map[string]*db.JailbreakDoc{}})
}

func (h *ChatHandler) resolveJailbreak(ctx context.Context, ids ...string) *db.JailbreakDoc {
	if h.Repo == nil {
		return nil
	}
	apiKeyID := ""
	if key := requestKeyFromContext(ctx); key != nil {
		apiKeyID = key.ID
	}
	memoKey := apiKeyID + "\x00" + strings.Join(ids, "\x00")
	if holder, ok := ctx.Value(requestJailbreakKey{}).(*requestJailbreakHolder); ok && holder != nil {
		holder.mu.Lock()
		cached, hit := holder.doc[memoKey]
		holder.mu.Unlock()
		if hit {
			return cached
		}
		doc := h.resolveJailbreakUncached(apiKeyID, ids)
		holder.mu.Lock()
		holder.doc[memoKey] = doc
		holder.mu.Unlock()
		return doc
	}
	return h.resolveJailbreakUncached(apiKeyID, ids)
}

func (h *ChatHandler) resolveJailbreakUncached(apiKeyID string, ids []string) *db.JailbreakDoc {
	doc, err := h.Repo.ResolveJailbreakDoc(apiKeyID, ids...)
	if err != nil {
		log.Warn("jailbreak", "doc lookup failed", "ids", ids, "error", err)
		return nil
	}
	if doc == nil || doc.Prompt == "" {
		return nil
	}
	return doc
}

func (h *ChatHandler) applyJailbreak(ctx context.Context, body map[string]any, requestedModel string, legIDs ...string) context.Context {
	doc := h.resolveJailbreak(ctx, append([]string{requestedModel}, legIDs...)...)
	if doc == nil {
		return ctx
	}
	injectJailbreakPrompt(body, doc)
	log.Info("jailbreak", "applied", "model", requestedModel,
		"preset", doc.ID, "preset_name", doc.Name,
		"prompt_bytes", len(doc.Prompt), "safety_off", doc.GeminiSafety)
	// Best-effort usage counter for the dashboard's per-preset hit count. A
	// failed write must not fail a request that is already being injected.
	if err := h.Repo.RecordJailbreakUsage(doc.ID); err != nil {
		log.Warn("jailbreak", "usage counter failed", "preset", doc.ID, "error", err)
	}
	if doc.GeminiSafety {
		ctx = translator.WithGeminiSafety(ctx, true)
	}
	return ctx
}

// jailbreakLegIDs returns the two ids a forwarded leg answers to: the
// "provider/model" form the dashboard and /v1/models use, and the bare model
// the upstream body carries. A keyword or exclude matches either.
func jailbreakLegIDs(provider, model string) []string {
	return []string{provider + "/" + model, model}
}

const (
	jailbreakPositionSystem = "system"
	jailbreakPositionAppend = "append"
	jailbreakModeChat       = "chat"
)

// InjectJailbreakPrompt applies a preset to a request body in place using the
// same placement and mode rules as the forwarding path. It is exported so the
// dashboard preview renders exactly the body a live request would carry.
func InjectJailbreakPrompt(body map[string]any, doc *db.JailbreakDoc) {
	if body == nil || doc == nil || doc.Prompt == "" {
		return
	}
	injectJailbreakPrompt(body, doc)
}

func injectJailbreakPrompt(body map[string]any, doc *db.JailbreakDoc) {
	if doc.Mode == jailbreakModeChat {
		appendJailbreakUserTurn(body, doc.Prompt)
		return
	}
	if doc.Position == jailbreakPositionAppend {
		appendSystemPrompt(body, doc.Prompt)
		return
	}
	prependSystemPrompt(body, doc.Prompt)
}

// isNativeResponsesBody reports whether body is still in the OpenAI Responses
// wire shape (instructions/input) rather than Chat Completions or Anthropic
// Messages (messages/system). A /v1/responses request bridged to a Chat
// upstream is converted before injection, so it uses the messages path.
func isNativeResponsesBody(body map[string]any) bool {
	if _, ok := body["messages"]; ok {
		return false
	}
	if _, ok := body["system"]; ok {
		return false
	}
	_, hasInput := body["input"]
	_, hasInstructions := body["instructions"]
	return hasInput || hasInstructions
}

func responsesMessageItem(role, prompt string) map[string]any {
	return map[string]any{
		"type": "message",
		"role": role,
		"content": []any{
			map[string]any{"type": "input_text", "text": prompt},
		},
	}
}

func appendResponsesInputItem(body map[string]any, item map[string]any) {
	switch input := body["input"].(type) {
	case []any:
		body["input"] = append(input, item)
	case string:
		items := make([]any, 0, 2)
		if input != "" {
			items = append(items, responsesMessageItem("user", input))
		}
		items = append(items, item)
		body["input"] = items
	case map[string]any:
		body["input"] = []any{input, item}
	default:
		body["input"] = []any{item}
	}
}

func appendJailbreakUserTurn(body map[string]any, prompt string) {
	if isNativeResponsesBody(body) {
		appendResponsesInputItem(body, responsesMessageItem("user", prompt))
		return
	}
	msgs, _ := body["messages"].([]any)
	body["messages"] = append(msgs, map[string]any{"role": "user", "content": prompt})
}

func appendSystemPrompt(body map[string]any, prompt string) {
	if isNativeResponsesBody(body) {
		if raw, ok := body["instructions"]; ok {
			if v, isString := raw.(string); isString {
				if v == "" {
					body["instructions"] = prompt
				} else {
					body["instructions"] = v + "\n\n" + prompt
				}
				return
			}
		}
		appendResponsesInputItem(body, responsesMessageItem("system", prompt))
		return
	}
	if raw, ok := body["system"]; ok {
		switch v := raw.(type) {
		case string:
			body["system"] = v + "\n\n" + prompt
			return
		case []any:
			body["system"] = append(v, map[string]any{"type": "text", "text": prompt})
			return
		}
	}
	msgs, _ := body["messages"].([]any)
	body["messages"] = append(msgs, map[string]any{"role": "system", "content": prompt})
}

func prependSystemPrompt(body map[string]any, prompt string) {
	if isNativeResponsesBody(body) {
		if raw, ok := body["instructions"]; ok {
			if v, isString := raw.(string); isString && v != "" {
				body["instructions"] = prompt + "\n\n" + v
				return
			}
		}
		body["instructions"] = prompt
		return
	}
	if raw, ok := body["system"]; ok {
		switch v := raw.(type) {
		case string:
			body["system"] = prompt + "\n\n" + v
			return
		case []any:
			body["system"] = append([]any{map[string]any{"type": "text", "text": prompt}}, v...)
			return
		}
	}
	msgs, _ := body["messages"].([]any)
	body["messages"] = append([]any{map[string]any{"role": "system", "content": prompt}}, msgs...)
}
