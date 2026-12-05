package media

import (
	"strings"
	"testing"
)

// TestSpecStreamSearchParamsIsTheQueryStringSpecStreamReads pins the GET shape:
// SpecStream takes q and num from the query string and no body at all, so the
// lane must produce a URL and drop the body, or upstream sees an empty request.
func TestSpecStreamSearchParamsIsTheQueryStringSpecStreamReads(t *testing.T) {
	body := []byte(`{"query":"golang generics","max_results":7}`)
	got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", body)
	if err != nil {
		t.Fatalf("specstreamSearchParams: %v", err)
	}
	for _, want := range []string{
		"https://api.specstream.ai/v1/web-search?",
		"q=golang+generics",
		"num=7",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("url %q does not carry %q", got, want)
		}
	}
	// No body parameter may leak into the query string.
	for _, unwanted := range []string{"max_results=", "query=", "prompt=", "country=", "language="} {
		if strings.Contains(got, unwanted) {
			t.Errorf("url %q leaked the gateway's own member %q", got, unwanted)
		}
	}
}

func TestSpecStreamSearchParamsDefaults(t *testing.T) {
	got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(`{"query":"x"}`))
	if err != nil {
		t.Fatalf("default num: %v", err)
	}
	if !strings.Contains(got, "num=5") {
		t.Errorf("num defaulted to %q, want 5", got)
	}
	if !strings.Contains(got, "q=x") {
		t.Errorf("query not carried: %q", got)
	}
	if strings.Contains(got, "speed=") {
		t.Errorf("speed was forwarded when the body carried none: %q", got)
	}
}

// TestSpecStreamSearchParamsCapsNum pins the cap the search lanes share: a
// caller asking for more than the provider accepts is refused here rather than
// earning an upstream 4xx.
func TestSpecStreamSearchParamsCapsNum(t *testing.T) {
	got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(`{"query":"x","max_results":500}`))
	if err != nil {
		t.Fatalf("cap: %v", err)
	}
	if !strings.Contains(got, "num=20") {
		t.Errorf("num capped to %q, want 20", got)
	}
}

// TestSpecStreamSearchParamsForwardsSpeed pins SpecStream's own knob, which the
// other lanes do not have.
func TestSpecStreamSearchParamsForwardsSpeed(t *testing.T) {
	got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(`{"query":"x","speed":"fast"}`))
	if err != nil {
		t.Fatalf("speed: %v", err)
	}
	if !strings.Contains(got, "speed=fast") {
		t.Errorf("speed not forwarded: %q", got)
	}
}

// TestSpecStreamSearchParamsFallsBackToPrompt pins the same fallback the other
// lanes use: a caller that spells the intent prompt rather than query still
// gets a search.
func TestSpecStreamSearchParamsFallsBackToPrompt(t *testing.T) {
	got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(`{"prompt":"hello there"}`))
	if err != nil {
		t.Fatalf("prompt fallback: %v", err)
	}
	if !strings.Contains(got, "q=hello+there") {
		t.Errorf("prompt was not used as the query: %q", got)
	}
}

// TestSpecStreamSearchParamsRefusesAnUnusableQuery pins the 400 the other lanes
// raise, so a control-character query is refused here with the same status
// instead of reaching SpecStream.
func TestSpecStreamSearchParamsRefusesAnUnusableQuery(t *testing.T) {
	if _, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(`{"query":"\u0001"}`)); err == nil {
		t.Error("a control-character query was accepted")
	}
	if _, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search", []byte(`{}`)); err == nil {
		t.Error("a body with no query was accepted")
	}
}

// TestSpecStreamSearchParamsKeepsTheExistingQuery pins that a base URL already
// carrying parameters does not lose them.
func TestSpecStreamSearchParamsKeepsTheExistingQuery(t *testing.T) {
	got, err := specstreamSearchParams("https://api.specstream.ai/v1/web-search?tenant=t1", []byte(`{"query":"x"}`))
	if err != nil {
		t.Fatalf("existing query: %v", err)
	}
	if !strings.Contains(got, "tenant=t1") || !strings.Contains(got, "q=x") {
		t.Errorf("the existing parameters were dropped: %q", got)
	}
}
