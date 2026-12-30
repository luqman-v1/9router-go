package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func resetQoderLive(url string) {
	qoderLiveMu.Lock()
	qoderLiveVersion, qoderNextCheck, qoderNPMURL = "", time.Time{}, url
	qoderLiveMu.Unlock()
}

func TestRefreshQoderCLIVersion(t *testing.T) {
	t.Setenv("QODER_CLI_VERSION", "")
	t.Cleanup(func() { resetQoderLive(qoderCLINPMURL) })
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{"newer adopted", 200, `{"version":"99.1.2"}`, "99.1.2", false},
		{"older ignored", 200, `{"version":"0.0.1"}`, QoderCLIVersionDefault, false},
		{"prerelease rejected", 200, `{"version":"99.1.2-beta.1"}`, QoderCLIVersionDefault, true},
		{"http error", 500, ``, QoderCLIVersionDefault, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			resetQoderLive(srv.URL)
			err := RefreshQoderCLIVersion(context.Background())
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got := QoderCLIVersion(); got != tt.want {
				t.Errorf("version = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRefreshQoderCLIVersionKeepsCachedValue(t *testing.T) {
	t.Setenv("QODER_CLI_VERSION", "")
	t.Cleanup(func() { resetQoderLive(qoderCLINPMURL) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"1.3.0"}`))
	}))
	resetQoderLive(srv.URL)
	if err := RefreshQoderCLIVersion(context.Background()); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	srv.Close()
	// Still inside the TTL: no lookup, so the closed server cannot downgrade it.
	if err := RefreshQoderCLIVersion(context.Background()); err != nil {
		t.Fatalf("cached refresh: %v", err)
	}
	if got := QoderCLIVersion(); got != "1.3.0" {
		t.Errorf("version = %q, want 1.3.0", got)
	}
}

func TestQoderCLIVersionEnvPin(t *testing.T) {
	t.Setenv("QODER_CLI_VERSION", "9.9.9")
	if got := QoderCLIVersion(); got != "9.9.9" {
		t.Errorf("pinned version = %q, want 9.9.9", got)
	}
	if got := QoderUserAgent(); got != "qodercli/9.9.9" {
		t.Errorf("User-Agent = %q, want qodercli/9.9.9", got)
	}
}
