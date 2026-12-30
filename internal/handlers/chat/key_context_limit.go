package chat

import (
	"context"
	"fmt"

	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/providers"
)

// ContextLimitError says a request does not fit the key's ceiling, even after
// the history was trimmed as far as it can go.
type ContextLimitError struct {
	// Window is the effective input budget after reserving output tokens.
	Window int
	// Used is the request's own size in tokens.
	Used int
	// Reason names what did not fit, for the message.
	Reason string
}

func (e *ContextLimitError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	// Use the conventional prompt-too-long wording while reporting the actual
	// input budget, not the larger window that includes reserved output tokens.
	return fmt.Sprintf("prompt is too long: %d tokens > %d maximum (effective input budget)", e.Used, e.Window)
}

func keyContextLimit(ctx context.Context) int {
	key := middleware.AuthenticatedApiKeyFromContext(ctx)
	if key == nil || key.ContextLimit == nil {
		return 0
	}
	if *key.ContextLimit <= 0 {
		return 0
	}
	return *key.ContextLimit
}

func contextAllowance(limit, modelWindow, modelMaxOutput, declaredOutput int) (window, maxInput, reservedOutput int) {
	window = modelWindow
	if limit > 0 && (window == 0 || limit < window) {
		window = limit
	}
	reservedOutput = modelMaxOutput
	if declaredOutput > 0 && (reservedOutput == 0 || declaredOutput < reservedOutput) {
		reservedOutput = declaredOutput
	}
	if reservedOutput > window {
		reservedOutput = window
	}
	maxInput = window - reservedOutput
	if maxInput <= 0 {
		reservedOutput = 0
		maxInput = window
	}
	return window, maxInput, reservedOutput
}

func applyKeyContextLimit(body []byte, limit, modelWindow, modelMaxOutput int) ([]byte, error) {
	if limit <= 0 || len(body) == 0 {
		return body, nil
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body, nil
	}
	out, err := applyKeyContextLimitMap(req, limit, modelWindow, modelMaxOutput)
	if err != nil {
		return body, err
	}
	if out == nil {
		return body, nil
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return body, nil
	}
	return encoded, nil
}

func applyKeyContextLimitMap(req map[string]any, limit, modelWindow, modelMaxOutput int) (map[string]any, error) {
	if limit <= 0 || req == nil {
		return nil, nil
	}

	_, declaredOutput, _ := outputBudgetField(req)
	window, maxInput, _ := contextAllowance(limit, modelWindow, modelMaxOutput, declaredOutput)

	// EstimatePromptTokensFromMap measures tokens across the prompt keys of every
	// wire format the gateway accepts (messages, system, tools, input, contents,
	// prompt). If an atypical request carries none of these, used evaluates to 0
	// and the input ceiling does not trim; the output clamp below still binds the answer.
	used := middleware.EstimatePromptTokensFromMap(req)
	trimmed := false
	if used > maxInput {
		encoded, err := json.Marshal(req)
		if err != nil {
			return nil, nil
		}
		cut := trimToContextBudget(encoded, maxInput)
		cut = repairToolPairing(cut)
		var cutReq map[string]any
		if err := json.Unmarshal(cut, &cutReq); err != nil {
			return nil, nil
		}
		used = middleware.EstimatePromptTokensFromMap(cutReq)
		if used > maxInput {
			return nil, &ContextLimitError{Window: maxInput, Used: used}
		}
		req = cutReq
		trimmed = true
	}

	// The answer may not push the request past the ceiling either. Every
	// spelling the client used is clamped, so whichever one the normalizer
	// keeps on the wire is the clamped one.
	room := window - used
	if room < 1 {
		room = 1
	}
	for _, field := range outputBudgetFields {
		if v, ok := numberField(req, field); ok && v > room {
			req[field] = room
			trimmed = true
		}
	}
	if !trimmed {
		return nil, nil
	}
	return req, nil
}

func trimToContextBudget(body []byte, budgetTokens int) []byte {
	trimmed := body
	used := middleware.EstimatePromptTokensFromMap(mustDecode(body))
	for window := budgetTokens; window > 0 && used > budgetTokens; window /= 2 {
		candidate := stripHistoryForContext(trimmed, window)
		candidateUsed := middleware.EstimatePromptTokensFromMap(mustDecode(candidate))
		if candidateUsed >= used {
			// Nothing more can be dropped; a narrower window would only drop
			// turns that are already gone.
			break
		}
		trimmed, used = candidate, candidateUsed
	}
	return trimmed
}

func mustDecode(body []byte) map[string]any {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil
	}
	return req
}

var outputBudgetFields = []string{"max_tokens", "max_completion_tokens", "max_output_tokens"}

func outputBudgetField(req map[string]any) (string, int, bool) {
	for _, name := range outputBudgetFields {
		if v, ok := numberField(req, name); ok {
			return name, v, true
		}
	}
	return "", 0, false
}

func numberField(req map[string]any, name string) (int, bool) {
	v, ok := req[name]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func modelContextLimits(provider, model string) (window, maxOutput int) {
	caps := providers.GetCapabilitiesDetailForModel(provider, model)
	return caps.ContextWindow, caps.MaxOutput
}
