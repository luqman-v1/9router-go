package chat

import (
	"context"
	"net/http"
	"strconv"

	"9router/proxy/internal/middleware"
	"9router/proxy/internal/providers"
)

type contextBudget struct {
	// window is the total context the served model offers, in tokens.
	window int
	// maxOutput is the output allowance of the served model, in tokens.
	maxOutput int
	// input is the input the request carries, in tokens.
	input int
}

func (b contextBudget) maxInput() int {
	if b.maxOutput <= 0 || b.maxOutput >= b.window {
		return b.window
	}
	return b.window - b.maxOutput
}

func (b contextBudget) remainingInput() int {
	if room := b.maxInput() - b.input; room > 0 {
		return room
	}
	return 0
}

func resolveContextBudget(ctx context.Context, provider, model string, body []byte) contextBudget {
	caps := providers.GetCapabilitiesDetailForModel(provider, model)
	limit := 0
	if key := middleware.AuthenticatedApiKeyFromContext(ctx); key != nil && key.ContextLimit != nil {
		limit = *key.ContextLimit
	}
	window, _, maxOutput := contextAllowance(limit, caps.ContextWindow, caps.MaxOutput, 0)
	return contextBudget{
		window:    window,
		maxOutput: maxOutput,
		input:     middleware.EstimatePromptTokens(body),
	}
}

// injectContextHeaders writes the context budget of the request being served.
//
// The output allowance is reported whole: the headers are written before the
// upstream answers, so no output token has been produced yet.
func injectContextHeaders(w http.ResponseWriter, budget contextBudget) {
	if budget.window <= 0 {
		return
	}
	h := w.Header()
	h.Set("X-9router-Context-Window", strconv.Itoa(budget.window))
	h.Set("X-9router-Max-Input-Tokens", strconv.Itoa(budget.maxInput()))
	h.Set("X-9router-Input-Tokens", strconv.Itoa(budget.input))
	h.Set("X-9router-Remaining-Input-Tokens", strconv.Itoa(budget.remainingInput()))
	if budget.maxOutput > 0 {
		h.Set("X-9router-Max-Output-Tokens", strconv.Itoa(budget.maxOutput))
		h.Set("X-9router-Remaining-Output-Tokens", strconv.Itoa(budget.maxOutput))
	}
}

func clearContextHeaders(w http.ResponseWriter) {
	if w == nil {
		return
	}
	h := w.Header()
	h.Del("X-9router-Context-Window")
	h.Del("X-9router-Max-Input-Tokens")
	h.Del("X-9router-Max-Output-Tokens")
	h.Del("X-9router-Input-Tokens")
	h.Del("X-9router-Remaining-Input-Tokens")
	h.Del("X-9router-Remaining-Output-Tokens")
}
