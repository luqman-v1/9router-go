package proxy

import (
	"net/http/httptest"
	"testing"
)

// A banner pattern whose opening is missing from bannerLeadIns commits the
// first fragment as an answer before the next frame can complete the fault.
func TestIsBannerSuspectHoldsUncoveredBannerOpenings(t *testing.T) {
	for _, prefix := range []string{
		"Request refused",
		"capacity exceeded",
		"capacity exhausted",
		"authentication required",
		"authorization required",
		"safety denied",
		"gateway error",
		"model deprecated",
		"model retired",
	} {
		if !IsBannerSuspect(prefix) {
			t.Errorf("IsBannerSuspect(%q) = false, want a held-open prefix", prefix)
		}
	}
}

// The split "Request refused: quota exhausted" banner must fail at Finish so
// the combo can fall through, not commit half an upstream error as the answer.
func TestStreamContentPeekerFailsSplitRequestRefusedBanner(t *testing.T) {
	rec := httptest.NewRecorder()
	p := NewStreamContentPeeker(rec)

	frames := []string{
		`data: {"choices":[{"delta":{"content":"Request refused"}}]}

`,
		`data: {"choices":[{"delta":{"content":": quota exhausted"}}]}

`,
		`data: [DONE]

`,
	}
	for _, frame := range frames {
		if _, err := p.Write([]byte(frame)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}

	if err := p.Finish(); err == nil {
		t.Fatal("a split fault banner must fail at Finish so the caller can retry")
	}
	if rec.Body.Len() != 0 {
		t.Errorf("nothing may be committed for a banner turn, wrote %q", rec.Body.String())
	}
}
