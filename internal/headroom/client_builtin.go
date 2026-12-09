package headroom

import (
	"context"
	json "encoding/json/v2"

	"9router/proxy/internal/handlerutil"
)

// compressNativeBuiltin runs the built-in engine over the native path's
// projected leaves.
//
// The projection is a temporary OpenAI-shaped message list, so the engine's
// message walk applies to it unchanged, and the same applyToolOutputText write
// back is reused: it validates count, role, ids and lengths before committing,
// and refuses a leaf that comes back empty or longer. Sharing that function
// rather than writing a second write-back keeps the two engines under one
// validation rule.
func (c *HeadroomClient) compressNativeBuiltin(proj *toolOutputProjection, reqMap map[string]any, body []byte) ([]byte, bool) {
	res, ok := c.builtin.CompressMessages(proj.messages)
	if !ok || res == nil {
		return body, false
	}
	updates := applyToolOutputText(proj, res.Messages)
	if updates <= 0 {
		return body, false
	}
	newBody, err := json.Marshal(reqMap, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	if len(newBody) >= len(body) {
		return body, false
	}
	return newBody, true
}

// compressBuiltin runs the in-process engine and commits its result.
//
// The engine's output goes through the same validateMessagesPreserved gate the
// external proxy's does. That is not redundant: the engine is a different code
// path that decodes, rewrites and re-marshals the messages, and the gate is what
// makes "the structure survived" a property of the response rather than a
// property of the producer. A body the engine produced and the gate rejects is
// dropped, and the original is forwarded.
func (c *HeadroomClient) compressBuiltin(ctx context.Context, rawMessages []any, reqMap map[string]any, body []byte) ([]byte, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	res, ok := c.builtin.CompressMessagesWithSession(handlerutil.GetSessionID(ctx), rawMessages)
	if !ok || res == nil {
		return nil, false
	}
	if !validateMessagesPreserved(rawMessages, res.Messages) {
		return nil, false
	}
	// The engine rewrites text leaves in place, so the whole body is re-marshaled
	// rather than patched. The commit is guarded by a byte comparison: a result
	// that is not smaller is discarded, because "the compressor reported savings"
	// and "the request is smaller" are different claims and only the second one
	// reaches the provider.
	reqMap["messages"] = res.Messages
	newBody, err := json.Marshal(reqMap, json.Deterministic(true))
	if err != nil {
		return nil, false
	}
	if len(newBody) >= len(body) {
		return nil, false
	}
	return newBody, true
}
