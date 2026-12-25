package headroom

import (
	"context"
	json "encoding/json/v2"

	"9router/proxy/internal/handlerutil"
)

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
