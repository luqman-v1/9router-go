package proxy

import (
	"errors"
	"strings"
	"testing"
)

// billingQuotaLine mimics a provider whose account is out of credit
// answering HTTP 200 with a structured billing-quota frame as the stream's
// first event (issue #1774). The stream was never committed, so the failure
// is credential-scoped and reversible.
const billingQuotaLine = `data: {"id":"gen-sick","object":"chat.completion.chunk","created":1,"model":"sick-model","choices":[],"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`

// TestSSECopy_PreOutputBillingQuotaIsSwallowedAndReversible pins the
// pre-output contract: the frame never reaches the client — not even as the
// gateway's own error frame — and the relay reports the reversible failure
// the combo rotates the account on.
func TestSSECopy_PreOutputBillingQuotaIsSwallowedAndReversible(t *testing.T) {
	cases := []struct {
		name   string
		stream string
	}{
		{name: "error frame then upstream closes", stream: billingQuotaLine + "\n\n"},
		{name: "error frame then DONE sentinel", stream: billingQuotaLine + "\n\ndata: [DONE]\n\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &mockResponseWriter{}
			err := SSECopy(rec, strings.NewReader(tc.stream), rec, nil)

			var quotaErr *PreOutputQuotaError
			if !errors.As(err, &quotaErr) {
				t.Fatalf("error = %v, want a *PreOutputQuotaError", err)
			}
			if !errors.Is(err, ErrStreamingPreOutputQuota) {
				t.Errorf("error = %v, want it to match ErrStreamingPreOutputQuota", err)
			}
			if quotaErr.Code != "insufficient_quota" {
				t.Errorf("quota code = %q, want insufficient_quota", quotaErr.Code)
			}
			if errors.Is(err, ErrStreamingInbandError) {
				t.Errorf("error = %v, must not read as the stop-chain in-band error", err)
			}

			out := rec.String()
			if strings.TrimSpace(out) != "" {
				t.Errorf("pre-output billing-quota frame reached the client: %q", out)
			}
			if _, ok := errorFrame(t, out); ok {
				t.Errorf("no gateway error frame may stand in for the swallowed frame: %q", out)
			}
			if strings.Contains(out, "exceeded your current quota") || strings.Contains(out, "insufficient_quota") {
				t.Errorf("provider billing-quota text reached the client: %q", out)
			}
		})
	}
}

// TestSSECopy_CommittedBillingQuotaRelaysAndStopsChain pins the post-output
// contract: the committed content stays, the error frame is relayed as the
// gateway's own frame, and the reported failure is the in-band stop, so a
// committed turn is never retried on the next account.
func TestSSECopy_CommittedBillingQuotaRelaysAndStopsChain(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"half an answer\"}}]}\n\n" +
		billingQuotaLine + "\n\n" +
		"data: [DONE]\n\n"

	rec := &mockResponseWriter{}
	err := SSECopy(rec, strings.NewReader(stream), rec, nil)

	if !errors.Is(err, ErrStreamingInbandError) {
		t.Fatalf("error = %v, want the in-band error (chain stops)", err)
	}
	if errors.Is(err, ErrStreamingPreOutputQuota) {
		t.Errorf("error = %v, must not read as pre-output once output was committed", err)
	}

	out := rec.String()
	if !strings.Contains(out, "half an answer") {
		t.Errorf("committed output was dropped: %q", out)
	}
	frame, ok := errorFrame(t, out)
	if !ok {
		t.Fatalf("mid-stream quota error frame not relayed: %q", out)
	}
	if !strings.Contains(frame.Error.Message, "exceeded your current quota") {
		t.Errorf("relayed frame lost the provider reason: %q", frame.Error.Message)
	}
	if strings.Contains(out, "insufficient_quota") {
		t.Errorf("raw provider frame must stay swallowed: %q", out)
	}
}

func TestInbandBillingQuotaCode(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "structured code",
			line: `data: {"choices":[],"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`,
			want: "insufficient_quota",
		},
		{
			name: "structured type",
			line: `data: {"type":"error","error":{"type":"credit_balance_exhausted","message":"credito esaurito"}}`,
			want: "credit_balance_exhausted",
		},
		{
			name: "autoclaw points code",
			line: `data: {"choices":[],"error":{"code":"insufficient_points","message":"Insufficient points"}}`,
			want: "insufficient_points",
		},
		{
			name: "numeric code is a rate window, not a budget",
			line: `data: {"error":{"code":429,"message":"rate limited"}}`,
			want: "",
		},
		{
			name: "code quoted only in prose is not structured",
			line: `data: {"error":{"code":502,"message":"insufficient_quota: exceeded your current quota"}}`,
			want: "",
		},
		{
			name: "plain content frame",
			line: `data: {"choices":[{"delta":{"content":"hi"}}]}`,
			want: "",
		},
		{
			name: "done sentinel",
			line: "data: [DONE]",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InbandBillingQuotaCode([]byte(tc.line)); got != tc.want {
				t.Errorf("InbandBillingQuotaCode(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}
