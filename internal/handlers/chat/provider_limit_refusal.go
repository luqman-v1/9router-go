package chat

// The refusal half of provider limits: what a client is told, and the error type
// the failover loops use to tell a provider's own refusal apart from an upstream
// failure. The enforcement half — state, policy reads, the limiter, the debug
// trail — lives in provider_limits.go.

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"

	"9router/proxy/internal/budget"
)

const (
	axisContract   = "contract"
	axisTokenQuota = "token_quota"
	axisBudget     = "budget"
)

func providerRefusalStatus(axis string) int {
	switch axis {
	case axisContract, axisTokenQuota:
		return http.StatusForbidden
	case axisBudget:
		return http.StatusPaymentRequired
	default:
		return http.StatusTooManyRequests
	}
}

func providerRefusalType(axis string) string {
	switch axis {
	case axisContract:
		return "provider_contract_expired"
	case axisTokenQuota:
		return "provider_token_quota_exhausted"
	case axisBudget:
		return "provider_budget_exhausted"
	default:
		return "rate_limit_exceeded"
	}
}

func providerLimitedBody(attempts []providerLimitAttempt) []byte {
	last := attempts[len(attempts)-1]
	payload := map[string]any{
		"error": map[string]any{
			"message":    fmt.Sprintf("provider %s refused this request (%s)", last.Provider, last.Axis),
			"type":       providerRefusalType(last.Axis),
			"scope":      providerLimitScope,
			"code":       providerRefusalStatus(last.Axis),
			"retryAfter": last.RetryAfter,
			"attempts":   attempts,
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		// The body is built from ints and strings, so this cannot fail in
		// practice; a fixed body keeps a marshalling surprise from turning a
		// refusal into a 500.
		return []byte(`{"error":{"message":"provider refused this request","type":"rate_limit_exceeded","scope":"provider","code":429}}`)
	}
	return encoded
}

// providerLimitError is a refusal that names the attempt that produced it, so the
// failover loops can tell it apart from an upstream 429 without reading its
// message text — which is also why it exists as a type rather than a sentinel:
// the loop needs the attempt, not a boolean.
//
// It embeds the upstream error instead of replacing it, so every writer that
// already answers `errors.As(err, &ue)` keeps reporting the 429 and its body
// unchanged, and only the callers that need the extra fact have to ask for it.
type providerLimitError struct {
	*upstreamError
	attempt providerLimitAttempt
}

// Unwrap exposes the embedded upstream error to errors.As, which is what makes
// the existing write sites work with no changes at all.
func (e *providerLimitError) Unwrap() error { return e.upstreamError }

func (h *ChatHandler) providerLimitError(ctx context.Context, provider string, attempt providerLimitAttempt) error {
	state := providerLimitStateFrom(ctx)
	attempts := state.recordRefusal(attempt)
	return &providerLimitError{
		upstreamError: &upstreamError{
			StatusCode: providerRefusalStatus(attempt.Axis),
			Body:       providerLimitedBody(attempts),
		},
		attempt: attempt,
	}
}

func providerRefusalMessage(provider string, attempt providerLimitAttempt) string {
	switch attempt.Axis {
	case axisContract:
		return fmt.Sprintf("provider %s contract has ended; an operator must renew it", provider)
	case axisTokenQuota:
		return fmt.Sprintf("provider %s lifetime token quota is spent (%d)", provider, attempt.Limit)
	case axisBudget:
		return fmt.Sprintf("provider %s spend budget is spent ($%s of $%s this %s period)",
			provider, budget.FormatMicros(attempt.SpentMicros), budget.FormatMicros(attempt.LimitMicros), attempt.Period)
	default:
		return fmt.Sprintf("provider %s refused this request at its %s limit (%d)", provider, attempt.Axis, attempt.Limit)
	}
}

func providerLimitRefusal(err error) (providerLimitAttempt, bool) {
	var refusal *providerLimitError
	if !errors.As(err, &refusal) || refusal == nil {
		return providerLimitAttempt{}, false
	}
	return refusal.attempt, true
}
