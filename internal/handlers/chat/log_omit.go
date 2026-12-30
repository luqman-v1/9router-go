package chat

import (
	"context"
	"net/http"
	"strings"
)

// Per-request log omission (#2691), the Helicone-compatible
// Helicone-Omit-Request / Helicone-Omit-Response headers: a caller can stop
// this request's prompt/response bodies from being written to the
// request-detail store while the request is still served.
//
// The headers may only NARROW what the operator's ObservabilityMode allows —
// shouldLogRequestDetail still gates whether a detail row exists, and "off"
// logs nothing regardless of headers. When a row is written, the omitted
// bodies are never captured into it; the row keeps provider, model, status,
// tokens, latency and cost, and each omitted body is replaced by omitMarker
// so the dashboard's payload view explains the gap instead of looking like a
// bug. Usage accounting is untouched — the usageHistory row and the daily
// aggregate are written the same way, so budgets cannot under-count an
// omitted request.
//
// Self-host note: this fork's request details live in its own SQLite, so the
// guarantee is "never written", not "deleted from a hosted log store later".

const (
	omitRequestHeader  = "Helicone-Omit-Request"
	omitResponseHeader = "Helicone-Omit-Response"
)

// omitMarker is stored in place of an omitted body.
const omitMarker = "[omitted by request]"

// logOmission carries the per-request omission flags.
type logOmission struct {
	omitRequest  bool
	omitResponse bool
}

type logOmissionCtxKey struct{}

// withLogOmission reads the omission headers off the request onto its
// context. A request that sets neither keeps its context untouched, so the
// common path pays no allocation.
func withLogOmission(ctx context.Context, r *http.Request) context.Context {
	om := logOmission{
		omitRequest:  truthyOmitHeader(r.Header.Get(omitRequestHeader)),
		omitResponse: truthyOmitHeader(r.Header.Get(omitResponseHeader)),
	}
	if !om.omitRequest && !om.omitResponse {
		return ctx
	}
	return context.WithValue(ctx, logOmissionCtxKey{}, om)
}

// logOmissionFromContext returns the request's omission flags; a request that
// never set the headers omits nothing.
func logOmissionFromContext(ctx context.Context) logOmission {
	if om, ok := ctx.Value(logOmissionCtxKey{}).(logOmission); ok {
		return om
	}
	return logOmission{}
}

// truthyOmitHeader accepts the boolean spellings Helicone documents ("true").
// Anything else — absent, empty, misspelled — reads as "do not omit": the
// header may only narrow logging, so an unparsed value must fail toward
// logging, never toward silently dropping details.
func truthyOmitHeader(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return true
	}
	return false
}
