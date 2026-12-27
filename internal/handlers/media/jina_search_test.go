package media

import (
	"strings"
	"testing"
)

// TestJinaSearchParams pins upstream decolua/9router@132c3b417: the jina
// search lane is a GET with the query URL-escaped into the path, num
// defaulted to 5 and capped at 20, one site= parameter per included domain,
// type=news for news searches, and gl lowercased.
func TestJinaSearchParams(t *testing.T) {
	url, err := jinaSearchParams("https://s.jina.ai", []byte(`{"query":"go release notes","max_results":3,"domain_filter":["golang.org","go.dev"],"country":"US","language":"en"}`))
	if err != nil {
		t.Fatalf("jinaSearchParams: %v", err)
	}
	if !strings.HasPrefix(url, "https://s.jina.ai/go%20release%20notes") {
		t.Errorf("query not escaped into the path: %s", url)
	}
	for _, want := range []string{"num=3", "site=golang.org", "site=go.dev", "gl=us", "hl=en"} {
		if !strings.Contains(url, want) {
			t.Errorf("missing %s in %s", want, url)
		}
	}
	if strings.Contains(url, "type=news") {
		t.Errorf("web search must not set type=news: %s", url)
	}

	newsURL, err := jinaSearchParams("https://s.jina.ai", []byte(`{"query":"q","search_type":"news"}`))
	if err != nil {
		t.Fatalf("jinaSearchParams news: %v", err)
	}
	if !strings.Contains(newsURL, "type=news") {
		t.Errorf("news search missing type=news: %s", newsURL)
	}
	if !strings.Contains(newsURL, "num=5") {
		t.Errorf("default num=5 missing: %s", newsURL)
	}

	cappedURL, err := jinaSearchParams("https://s.jina.ai", []byte(`{"query":"q","max_results":500}`))
	if err != nil {
		t.Fatalf("jinaSearchParams cap: %v", err)
	}
	if !strings.Contains(cappedURL, "num=20") {
		t.Errorf("num not capped at 20: %s", cappedURL)
	}

	if _, err := jinaSearchParams("https://s.jina.ai", []byte(`{"max_results":5}`)); err == nil {
		t.Error("missing query accepted")
	}
	// The auth key is a header set by the forward path, never a URL parameter.
	if strings.Contains(strings.ToLower(url), "authorization") {
		t.Errorf("key material in URL: %s", url)
	}
}
