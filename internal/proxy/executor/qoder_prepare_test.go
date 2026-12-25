package executor

import (
	"context"
	"strings"
	"testing"
)

func TestQoderPrepareCredential_PATFetchesMissingUserID(t *testing.T) {
	var urls []string
	do := func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		urls = append(urls, rawURL)
		if strings.Contains(rawURL, "jobToken/exchange") {
			return 200, []byte(`{"token":"jt-job"}`), nil
		}
		return 200, []byte(`{"id":"user-1"}`), nil
	}
	creds, err := qoderPrepareCredential(context.Background(), QoderCosyCreds{AuthToken: "pt-secret"}, do, QoderRegionIntl)
	if err != nil {
		t.Fatalf("prepare PAT: %v", err)
	}
	if creds.UserID != "user-1" || creds.AuthToken != "jt-job" {
		t.Fatalf("creds = %+v, want user-1/jt-job", creds)
	}
	if len(urls) != 2 {
		t.Fatalf("expected exchange + userinfo, got %v", urls)
	}
}

func TestQoderPrepareCredential_DeviceTokenWithoutUserIDRejected(t *testing.T) {
	called := false
	do := func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		called = true
		return 200, nil, nil
	}
	_, err := qoderPrepareCredential(context.Background(), QoderCosyCreds{AuthToken: "dt-device"}, do, QoderRegionIntl)
	if err == nil {
		t.Fatal("expected missing userId error")
	}
	if called {
		t.Fatal("device token must be rejected before exchange")
	}
}
