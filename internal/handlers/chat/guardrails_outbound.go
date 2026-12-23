package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/translator"
)

func (h *ChatHandler) resolveGuardrailEngine(ctx context.Context, keyID, model string) *guardrails.Engine {
	if h == nil || h.Repo == nil {
		return nil
	}
	engine, err := guardrails.ResolveForRequest(
		ctx,
		guardrails.NewStore(h.Repo.RawDB()),
		guardrails.Target{APIKeyID: keyID, Model: model},
	)
	if err != nil || engine == nil || !engine.Enabled() {
		return nil
	}
	return engine
}

func requestKeyID(r *http.Request) string {
	if r == nil {
		return ""
	}
	key := middleware.GetAuthenticatedApiKey(r)
	if key == nil {
		return ""
	}
	return key.ID
}

type guardrailKeyContextKey struct{}

func withGuardrailKey(ctx context.Context, keyID string) context.Context {
	if ctx == nil || keyID == "" {
		return ctx
	}
	return context.WithValue(ctx, guardrailKeyContextKey{}, keyID)
}

func guardrailKeyIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(guardrailKeyContextKey{}).(string)
	return v
}

func guardrailTarget(ctx context.Context) guardrails.Target {
	return guardrails.Target{
		APIKeyID: guardrailKeyIDFromContext(ctx),
		Model:    translator.RequestedModelFromContext(ctx),
	}
}

func (h *ChatHandler) withOutboundPolicy(ctx context.Context) context.Context {
	// The same kill-switch the inbound tap reads. It is installed first and
	// unconditionally: an operator who turns guardrails off expects the
	// response path to stop too, and neither tap should be able to outlive the
	// other's decision.
	ctx = guardrails.WithSwitch(ctx, h.guardrailSwitch())
	ctx = guardrails.WithResolveMemo(ctx)
	target := guardrailTarget(ctx)
	engine := h.resolveGuardrailEngine(ctx, target.APIKeyID, target.Model)
	if engine == nil {
		return ctx
	}
	return guardrails.WithPolicy(ctx, &guardrails.Policy{
		Engine:    engine,
		Audit:     h.guardrailAudit(),
		Target:    target,
		MaskAllow: guardrails.MaskAllowFrom(ctx),
	})
}

func (h *ChatHandler) guardrailSwitch() guardrails.Switch {
	if h == nil || h.Repo == nil {
		return nil
	}
	return func(ctx context.Context) bool { return h.Repo.GuardrailsEnabledForRequest(ctx) }
}

func (h *ChatHandler) guardrailAudit() guardrails.Audit {
	if h == nil || h.Repo == nil {
		return nil
	}
	return func(d guardrails.Decision, target guardrails.Target) {
		start := time.Now()
		observ.RecordGuardrailDecision(
			detectorsOf(d),
			string(d.Action),
			string(guardrails.DirectionOutbound),
			time.Since(start),
		)
		findings, err := json.Marshal(d.Findings)
		if err != nil {
			findings = []byte("[]")
		}
		row := &db.GuardrailLog{
			TenantID:  db.DefaultGuardrailTenant,
			APIKeyID:  target.APIKeyID,
			Model:     target.Model,
			Detector:  detectorsOf(d),
			Direction: string(guardrails.DirectionOutbound),
			Action:    string(d.Action),
			Reason:    d.Reason,
			Findings:  string(findings),
			Severity:  worstSeverity(d),
		}
		if err := h.Repo.InsertGuardrailLog(row); err != nil {
			log.Warn("guardrails", "outbound audit write failed", "error", err)
		}
	}
}

func streamFormat(ctx context.Context, endpoint string) guardrails.StreamFormat {
	switch {
	case translator.IsResponsesClient(ctx):
		return guardrails.FormatResponses
	case endpoint == "/v1/messages" || endpoint == "/v1/v1/messages":
		return guardrails.FormatClaude
	default:
		return guardrails.FormatOpenAI
	}
}

func requestKeyFromContext(ctx context.Context) *models.APIKey {
	if ctx == nil {
		return nil
	}
	key, _ := ctx.Value(middleware.ApiKeyContextKey).(*models.APIKey)
	return key
}

func (h *ChatHandler) rateLimitDefaults() middleware.Defaults {
	if h == nil || h.Repo == nil {
		return nil
	}
	return func(ctx context.Context) middleware.Limits {
		d := h.Repo.RateLimitDefaultsForRequest(ctx)
		if !d.Enabled {
			return middleware.Limits{}
		}
		return middleware.Limits{RPM: d.RPM, TPM: d.TPM, Concurrency: d.Concurrency}
	}
}

func guardrailTap(ctx context.Context, w http.ResponseWriter, endpoint string, isStream bool) (http.ResponseWriter, *guardrails.Outbound) {
	if !isStream {
		return w, nil
	}
	out := guardrails.ApplyOutbound(ctx, w, streamFormat(ctx, endpoint))
	if out == nil {
		return w, nil
	}
	return out, out
}

// guardrailStreamOutcome turns a cut stream into the failure the fallback layer
// and the usage log should see.
//
// Once a stream has been blocked the transport succeeded — the client was told
// 200 and got a properly terminated event stream — so reporting success would
// bill the turn as served and clear the account cooldown for content nobody
// received. Reporting the upstream's own error instead would be a lie. The
// block gets its own non-retryable failure instead.
func guardrailStreamOutcome(tap *guardrails.Outbound, streamErr error) error {
	if tap == nil || !tap.Blocked() {
		return streamErr
	}
	return guardrailBlockedError()
}

// isGuardrailBlock reports whether err is a policy refusal, which is the one
// upstream-shaped failure that must not be retried or failed over.
//
// It matches on the status rather than on a concrete type because the executor
// layer reports a block through proxy.UpstreamError, which by the time the
// routing layers see it is indistinguishable from any other upstream failure.
// The status is the contract: nothing else in the gateway answers with 451.
func isGuardrailBlock(err error) bool {
	var ue *upstreamError
	// errors.As only assigns on a match, so a non-match leaves ue nil — the
	// type assertion has to be nil-checked before the status is read.
	return errors.As(err, &ue) && ue != nil && ue.StatusCode == http.StatusUnavailableForLegalReasons
}

// guardrailBlockedError is the failure a policy block reports.
//
// Its status is deliberately not one of the 502s the unusable-upstream helpers
// use. 502 is in providers.RetryableStatusCodes, so a blocked answer would lock
// the account it came from and hand the very content the policy refused to the
// next connection or model. A policy decision is not an upstream fault: the
// upstream served correctly and the answer was still refused, so no other
// account will do better and none of them should see it.
func guardrailBlockedError() error {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": guardrails.BlockedMessage + ".",
			"type":    "guardrail_error",
			"code":    http.StatusUnavailableForLegalReasons,
		},
	})
	if err != nil {
		body = []byte(`{"error":{"message":"` + guardrails.BlockedMessage + `.","type":"guardrail_error","code":451}}`)
	}
	return &upstreamError{
		StatusCode: http.StatusUnavailableForLegalReasons,
		Body:       body,
	}
}

func detectorsOf(d guardrails.Decision) string {
	if len(d.Findings) == 0 {
		return "unknown"
	}
	seen := make(map[string]struct{}, len(d.Findings))
	names := make([]string, 0, len(d.Findings))
	for _, f := range d.Findings {
		if _, dup := seen[f.Detector]; dup {
			continue
		}
		seen[f.Detector] = struct{}{}
		names = append(names, f.Detector)
	}
	return strings.Join(names, ",")
}

func worstSeverity(d guardrails.Decision) string {
	rank := map[guardrails.Severity]int{
		guardrails.SeverityLow:    1,
		guardrails.SeverityMedium: 2,
		guardrails.SeverityHigh:   3,
	}
	best, bestRank := guardrails.SeverityLow, 0
	for _, f := range d.Findings {
		if r := rank[f.Severity]; r > bestRank {
			best, bestRank = f.Severity, r
		}
	}
	return string(best)
}
