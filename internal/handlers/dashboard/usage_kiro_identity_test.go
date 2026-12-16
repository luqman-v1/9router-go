package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"9router/proxy/internal/proxy/kiroidentity"
)

// kiroUsageRedirect sends any request the fixed Kiro hosts to the test server,
// so the fetcher's own headers reach a handler that can read them.
type kiroUsageRedirect struct{ target string }

func (t *kiroUsageRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	u, err := url.Parse(t.target)
	if err != nil {
		return nil, err
	}
	r.URL.Scheme = u.Scheme
	r.URL.Host = u.Host
	return http.DefaultTransport.RoundTrip(r)
}

// Kiro's client-version gate answers "This version of Kiro is no longer
// supported" to a stale identity, so every usage attempt must present the
// shared identity the refresh path sends (upstream decolua/9router@ada236da).
// The machine id stays a sha256 of the account seed, so no raw credential
// reaches a header.
func TestFetchKiroUsageSendsSharedIDEIdentity(t *testing.T) {
	type seenHeaders struct {
		method string
		ua     string
		amzUA  string
	}
	var seen []seenHeaders
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, seenHeaders{r.Method, r.Header.Get("User-Agent"), r.Header.Get("x-amz-user-agent")})
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	prevClient := usageHTTPClient
	usageHTTPClient = &http.Client{Transport: &kiroUsageRedirect{target: srv.URL}}
	t.Cleanup(func() { usageHTTPClient = prevClient })

	const (
		accessToken = "token-kiro"
		clientID    = "cid-1"
	)
	psd := map[string]any{"authMethod": "builder-id", "clientId": clientID}
	fetchKiroUsage(context.Background(), accessToken, psd)

	if len(seen) < 2 {
		t.Fatalf("expected the GET and POST attempts to run, got %d requests: %+v", len(seen), seen)
	}

	wantUA, wantAmzUA := kiroidentity.Headers(clientID, "runtime")
	for _, got := range seen[:2] {
		if got.ua != wantUA {
			t.Errorf("%s User-Agent = %q, want shared runtime identity %q", got.method, got.ua, wantUA)
		}
		if got.amzUA != wantAmzUA {
			t.Errorf("%s x-amz-user-agent = %q, want %q", got.method, got.amzUA, wantAmzUA)
		}
		if !strings.Contains(got.ua, "api/codewhispererruntime#1.0.0 m/N,E KiroIDE-1.4.154-") {
			t.Errorf("%s User-Agent must name the runtime SDK client and KiroIDE-1.4.154, got %q", got.method, got.ua)
		}
		if !strings.HasSuffix(got.ua, kiroidentity.MachineID(clientID)) {
			t.Errorf("%s User-Agent must end in the sha256 machine id of the account seed, got %q", got.method, got.ua)
		}
		if strings.Contains(got.ua+got.amzUA, accessToken) {
			t.Errorf("%s identity headers leak the raw credential: %q / %q", got.method, got.ua, got.amzUA)
		}
	}
}
