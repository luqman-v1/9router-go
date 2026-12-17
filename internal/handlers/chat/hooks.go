package chat

import (
	"context"

	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/middleware"
)

// Operator HTTP hooks (issue #2715): the request side of the LiteLLM
// custom-callback surface. The runner lives in internal/guardrails beside the
// policy machinery, so the executor picks the post-call stage up where it
// writes; this file only resolves the stage from the request's settings row
// and keeps the terminal-error check the fallback loops use.

// isHookRejection reports whether err is a hook stage's answer, which is
// final for the whole turn the way a guardrail block is.
func isHookRejection(err error) bool {
	return guardrails.IsHookRejection(err)
}

// hookStageForRequest resolves the operator's hook lists from the request's
// settings row, with the correlation fields filled in. nil means no hooks are
// configured — the default, which makes no network call.
func (h *ChatHandler) hookStageForRequest(ctx context.Context, model string) *guardrails.HookStage {
	if h == nil || h.Repo == nil {
		return nil
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil || (len(settings.PreCallHooks) == 0 && len(settings.PostCallHooks) == 0) {
		return nil
	}
	return &guardrails.HookStage{
		Pre:       settings.PreCallHooks,
		Post:      settings.PostCallHooks,
		Model:     model,
		RequestID: middleware.GetRequestIDFromContext(ctx),
		APIKeyID:  guardrailKeyIDFromContext(ctx),
	}
}
