package guardrails

import (
	"context"
	"errors"
	"net/http"

	"9router/proxy/internal/handlerutil"
)

type policyCtxKey struct{}

// Policy is the response policy governing one request, together with the audit
// sink that records what it decided.
type Policy struct {
	Engine *Engine
	Audit  Audit
	Target Target
	// MaskAllow lists the values the inbound tap masked for this request, so
	// the response tap restores them instead of masking them again (#2189).
	MaskAllow map[string]struct{}
}

type disabledCtxKey struct{}

// WithSwitch records the global kill-switch on the context so every tap
// downstream — including the executors, which never see the router — obeys
// the same switch.
func WithSwitch(ctx context.Context, sw Switch) context.Context {
	if ctx == nil || sw == nil {
		return ctx
	}
	return context.WithValue(ctx, disabledCtxKey{}, sw)
}

// SwitchFrom returns the recorded kill-switch, or nil (meaning on).
func SwitchFrom(ctx context.Context) Switch {
	if ctx == nil {
		return nil
	}
	sw, _ := ctx.Value(disabledCtxKey{}).(Switch)
	return sw
}

// WithPolicy records the policy that governs this response.
//
// A policy that enables nothing is not recorded at all, so a nil policy is what
// every tap checks for and an install that never configured guardrails pays one
// resolution and nothing after it.
func WithPolicy(ctx context.Context, p *Policy) context.Context {
	if ctx == nil || p == nil || !p.Engine.Enabled() {
		return ctx
	}
	return context.WithValue(ctx, policyCtxKey{}, p)
}

// PolicyFrom returns the policy governing this response, or nil.
func PolicyFrom(ctx context.Context) *Policy {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(policyCtxKey{}).(*Policy)
	return p
}

// ErrBlocked is what a policy refusal reports to the response path. It carries
// no matched value: a message a client can read must not confirm which
// patterns an install runs.
var ErrBlocked = errors.New(BlockedMessage)

func (p *Policy) AuditDecision(d *Decision) {
	if p == nil || p.Audit == nil || d == nil {
		return
	}
	p.Audit(*d, p.Target)
}

// ApplyBuffered applies the request's policy to a whole buffered response body.
//
// The buffered half can be judged completely before a single byte is written,
// so a block here is still able to become a real status code. It returns the
// body to relay, unchanged when no policy applies.
func ApplyBuffered(ctx context.Context, body []byte) ([]byte, error) {
	if !SwitchFrom(ctx).Enabled(ctx) {
		return body, nil
	}
	p := PolicyFrom(ctx)
	out := body
	if p != nil && p.Engine.Enabled() && len(body) != 0 {
		// Placeholders recorded under this request's session (#3038) are put
		// back before the scan, and the scan is told not to mask them again.
		// A request with no session restores nothing.
		filtered, decision := ScanResponseBodyRestore(p.Engine, body, p.MaskAllow, MaskRestoreFor(handlerutil.GetSessionID(ctx)))
		// A decision that found anything is reported, not only one that
		// rewrote or refused: log_only and warn exist to record what they saw, so
		// skipping the sink for them is the one outcome those actions cannot
		// have. An engine that found nothing returns allow with no findings, so
		// the guard is the same "did anything happen" test the audit needs.
		if len(decision.Findings) > 0 {
			p.AuditDecision(decision)
		}
		if decision.Blocked() {
			return nil, ErrBlocked
		}
		out = filtered
	}
	// The request's response_format json_schema (#2719) is judged here too:
	// it rides its own context key, so it is armed by the request alone and
	// runs for installs with no policy at all.
	if rs := ResponseSchemaFrom(ctx); rs != nil && len(out) != 0 {
		if d := rs.checkBody(ctx, p, out); d != nil {
			reportSchemaDecision(p, rs, d)
			if d.Blocked() {
				return nil, ErrBlocked
			}
		}
	}
	return out, nil
}

// ApplyOutbound is the writer-level tap for a streamed response.
//
// The tap has to sit at the writer: a non-streamed body is buffered whole and
// could be judged before anything is written, but a stream has already put its
// first bytes on the wire, and a PII value split across two frames cannot be
// un-sent. So the stream is filtered frame by frame, with a window of context
// held back so a value straddling a frame boundary is still caught.
func ApplyOutbound(ctx context.Context, w http.ResponseWriter, format StreamFormat) *Outbound {
	if !SwitchFrom(ctx).Enabled(ctx) {
		return nil
	}
	p := PolicyFrom(ctx)
	if p == nil || !p.Engine.Enabled() {
		return nil
	}
	// The tap reports the decisions it takes, so it reports them for the
	// target the policy was resolved for. Outbound's own Target is empty —
	// it knows the wire format, not the key or the model — and an audit row
	// written with it cannot say which request the finding belonged to.
	out := NewOutboundFor(w, p.Engine, func(d Decision, _ Target) { p.AuditDecision(&d) }, format, p.MaskAllow)
	if out != nil {
		// The request's response_format json_schema (#2719) is judged when
		// the stream ends: the text is accumulated as the frames arrive and
		// validated once nothing can extend it.
		out.schema = ResponseSchemaFrom(ctx)
		// Placeholders recorded under this request's session (#3038) are put
		// back in the window text, and the restored values join the allow set
		// so the scan does not mask them straight back.
		if restore := MaskRestoreFor(handlerutil.GetSessionID(ctx)); len(restore) > 0 {
			out.restore = restore
			out.maskAllow = allowUnion(out.maskAllow, restoreValues(restore))
		}
	}
	return out
}
