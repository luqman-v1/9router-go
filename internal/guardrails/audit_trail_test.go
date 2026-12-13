package guardrails

import (
	"context"
	"net/http/httptest"
	"testing"
)

// piiBody is one chat completion carrying an address, the shape every tap
// judges. The email detector fires on it under any action.
const piiBody = `{"choices":[{"message":{"content":"mail billing@acme-corp.com"}}]}`

// audited is one decision as the sink saw it, together with the target it was
// reported for.
type audited struct {
	decision Decision
	target   Target
}

// policyWithSink returns a context carrying a pii policy with the given action
// and a sink that records every decision handed to it.
func policyWithSink(t *testing.T, action Action) (context.Context, *[]audited) {
	t.Helper()
	var seen []audited
	ctx := WithPolicy(context.Background(), &Policy{
		Engine: NewEngine([]string{"pii"}, action),
		Audit: func(d Decision, tgt Target) {
			seen = append(seen, audited{decision: d, target: tgt})
		},
		Target: Target{APIKeyID: "key-1", Model: "gpt-test"},
	})
	return ctx, &seen
}

// TestApplyBufferedReportsALogOnlyFinding pins the audit contract on the
// buffered half of the outbound tap: log_only and warn record the finding and
// change nothing, so skipping the sink for a decision that did not rewrite or
// refuse left those actions with no trail at all — the one thing they exist to
// produce.
func TestApplyBufferedReportsALogOnlyFinding(t *testing.T) {
	for _, action := range []Action{ActionLogOnly, ActionWarn, ActionMask, ActionBlock} {
		t.Run(string(action), func(t *testing.T) {
			ctx, seen := policyWithSink(t, action)
			out, err := ApplyBuffered(ctx, []byte(piiBody))
			if action == ActionBlock {
				if err == nil {
					t.Fatalf("a block action returned no error")
				}
				if out != nil {
					t.Errorf("a blocked body was returned: %s", out)
				}
			} else if err != nil {
				t.Fatalf("ApplyBuffered: %v", err)
			}
			if len(*seen) != 1 {
				t.Fatalf("%s audited %d decisions, want exactly the one it took", action, len(*seen))
			}
			if (*seen)[0].decision.Action != action {
				t.Errorf("audited action = %s, want %s", (*seen)[0].decision.Action, action)
			}
			if len((*seen)[0].decision.Findings) == 0 {
				t.Errorf("the audited decision carried no findings")
			}
		})
	}
}

// TestApplyBufferedReportsNothingForCleanTraffic is the other half of the
// contract: a response with no finding is not reported, so an ordinary answer
// costs no audit row.
func TestApplyBufferedReportsNothingForCleanTraffic(t *testing.T) {
	ctx, seen := policyWithSink(t, ActionLogOnly)
	body := []byte(`{"choices":[{"message":{"content":"commit 9f2c4e7a1b8d3f6a"}}]}`)
	out, err := ApplyBuffered(ctx, body)
	if err != nil {
		t.Fatalf("ApplyBuffered: %v", err)
	}
	if string(out) != string(body) {
		t.Errorf("clean body was rewritten: %s", out)
	}
	if len(*seen) != 0 {
		t.Errorf("clean traffic audited %d decisions", len(*seen))
	}
}

// TestOutboundReportsALogOnlyFinding pins the same contract on the streamed
// half: the window is judged and released without a rewrite, so the audit sink
// is the only way the operator learns a finding happened.
func TestOutboundReportsALogOnlyFinding(t *testing.T) {
	var seen []audited
	rec := httptest.NewRecorder()
	out := NewOutboundFor(rec, NewEngine([]string{"pii"}, ActionLogOnly),
		func(d Decision, tgt Target) { seen = append(seen, audited{decision: d, target: tgt}) },
		FormatOpenAI, nil)

	frame := chunk("mail billing@acme-corp.com now")
	if _, err := out.Write([]byte(frame)); err != nil {
		t.Fatalf("write: %v", err)
	}
	out.Close()

	if len(seen) == 0 {
		t.Fatalf("a log_only decision on the streamed path was never audited")
	}
	if len(seen[0].decision.Findings) == 0 {
		t.Errorf("the audited decision carried no findings")
	}
	// log_only changes nothing, so the stream the client reads is the stream
	// the provider sent.
	if got := rec.Body.String(); got != frame {
		t.Errorf("log_only rewrote the stream:\n got %q\nwant %q", got, frame)
	}
}

// TestApplyOutboundReportsForThePolicyTarget pins the scope an outbound audit
// row carries. Outbound knows the wire format and nothing else, so it reports
// with an empty target; the tap that resolved the policy is the one that knows
// which key and model the decision applied to.
func TestApplyOutboundReportsForThePolicyTarget(t *testing.T) {
	ctx, seen := policyWithSink(t, ActionMask)
	rec := httptest.NewRecorder()
	out := ApplyOutbound(ctx, rec, FormatOpenAI)
	if out == nil {
		t.Fatal("ApplyOutbound returned no tap for an enabled policy")
	}
	if _, err := out.Write([]byte(chunk("mail billing@acme-corp.com now"))); err != nil {
		t.Fatalf("write: %v", err)
	}
	out.Close()

	if len(*seen) == 0 {
		t.Fatalf("no decision was audited")
	}
	for _, a := range *seen {
		if a.target.APIKeyID != "key-1" || a.target.Model != "gpt-test" {
			t.Errorf("audit target = %+v, want the policy's key-1/gpt-test", a.target)
		}
	}
}
