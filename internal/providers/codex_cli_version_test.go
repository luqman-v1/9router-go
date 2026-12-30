package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func resetCodexLive(url string) {
	codexLiveMu.Lock()
	codexLiveVersion, codexNextCheck, codexNPMURL = "", time.Time{}, url
	codexLiveMu.Unlock()
}

func TestRefreshCodexCLIVersion(t *testing.T) {
	t.Cleanup(func() { resetCodexLive(codexCLINPMURL) })
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{"newer adopted", 200, `{"version":"99.1.2"}`, "99.1.2", false},
		{"older ignored", 200, `{"version":"0.0.1"}`, CodexCLIVersion, false},
		{"prerelease rejected", 200, `{"version":"99.1.2-beta.1"}`, CodexCLIVersion, true},
		{"http error", 500, ``, CodexCLIVersion, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			resetCodexLive(srv.URL)
			err := RefreshCodexCLIVersion(context.Background())
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got := LiveCodexCLIVersion(); got != tt.want {
				t.Errorf("version = %q, want %q", got, tt.want)
			}
		})
	}
}
