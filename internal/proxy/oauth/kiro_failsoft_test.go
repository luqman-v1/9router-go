package oauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// statusTransport answers every request with the given status/body; err
// non-nil simulates the transport failure itself (a dropped packet, a DNS
// timeout), which is what fail-soft exists for.
type statusTransport struct {
	status int
	body   string
	err    error
	calls  int
}

func (tr *statusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.calls++
	if tr.err != nil {
		return nil, tr.err
	}
	return &http.Response{
		StatusCode: tr.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(tr.body)),
		Request:    req,
	}, nil
}

// Upstream decolua/9router#df51ed77 catches network and parse errors in
// refreshKiroToken: they say nothing about the grant, so the current token
// rides on and the next request refreshes again. Before, the connection was
// reported as a hard refresh failure.
func TestKiroRefreshFailsSoftOnTransportAndParseErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		err    error
	}{
		{"transport failure", 0, "", errors.New("dial tcp: lookup oidc.us-east-1.amazonaws.com: i/o timeout")},
		{"unparsable 200 body", http.StatusOK, "not json at all", nil},
	} {
		t.Run("aws/"+tc.name, func(t *testing.T) {
			tr := &statusTransport{status: tc.status, body: tc.body, err: tc.err}
			got, err := refreshKiroAWS(context.Background(), &http.Client{Transport: tr},
				"rt-secret", "current-access-token", "cid-secret", "cs-secret", "us-east-1")
			if err != nil {
				t.Fatalf("fail-soft case returned an error: %v", err)
			}
			if got == nil || got.AccessToken != "current-access-token" {
				t.Fatalf("token = %+v, want the current access token", got)
			}
			if got.RefreshToken != "" {
				t.Errorf("carried a refresh token the upstream never sent: %q", got.RefreshToken)
			}
		})
		t.Run("social/"+tc.name, func(t *testing.T) {
			tr := &statusTransport{status: tc.status, body: tc.body, err: tc.err}
			got, err := refreshKiroSocial(context.Background(), &http.Client{Transport: tr},
				"rt-secret", "current-access-token")
			if err != nil {
				t.Fatalf("fail-soft case returned an error: %v", err)
			}
			if got == nil || got.AccessToken != "current-access-token" {
				t.Fatalf("token = %+v, want the current access token", got)
			}
		})
	}
}

// A non-200 IS the upstream's verdict on the grant and must stay a hard error:
// fail-soft there would retry a dead refresh token forever. The OAuthRefreshError
// shape is what parkRejectedOAuthAccount / IsRefreshGrantDead read.
func TestKiroRefreshStaysHardOnHTTPVerdicts(t *testing.T) {
	tr := &statusTransport{status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`}
	_, err := refreshKiroAWS(context.Background(), &http.Client{Transport: tr},
		"rt-secret", "current-access-token", "cid-secret", "cs-secret", "us-east-1")
	if err == nil {
		t.Fatal("a 400 invalid_grant must stay a hard error")
	}
	var refreshErr *providers.OAuthRefreshError
	if !errors.As(err, &refreshErr) {
		t.Fatalf("error = %v, want a *providers.OAuthRefreshError", err)
	}
	if !providers.IsRefreshGrantDead(err) {
		t.Error("an invalid_grant 400 must still read as a dead grant")
	}
}
