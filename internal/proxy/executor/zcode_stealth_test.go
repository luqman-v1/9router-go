package executor

import (
	"slices"
	"testing"

	"9router/proxy/internal/providers"
)

func TestZcodeUsesStealth(t *testing.T) {
	tests := []struct {
		name string
		cfg  *providers.ProviderConfig
		want bool
	}{
		{"plan gateway https", &providers.ProviderConfig{BaseURL: "https://zcode.z.ai/api/v1/zcode-plan/anthropic/v1/messages"}, true},
		{"local mock http", &providers.ProviderConfig{BaseURL: "http://127.0.0.1:18099/messages"}, false},
		{"relay owns the dial", &providers.ProviderConfig{BaseURL: "https://zcode.z.ai/api/v1/zcode-plan/anthropic/v1/messages", RelayURL: "https://relay.example.com"}, false},
		{"nil config", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := zcodeUsesStealth(tt.cfg); got != tt.want {
				t.Errorf("zcodeUsesStealth(%+v) = %v, want %v", tt.cfg, got, tt.want)
			}
		})
	}
}

func TestZcodeWireHeaderOrderIsFetchSortedWithRuntimeTail(t *testing.T) {
	headers := map[string]string{
		"X-ZCode-Agent":       "glm",
		"user-agent":          "ZCode/4.2.1",
		"Authorization":       "Bearer x",
		"anthropic-beta":      "b",
		"Content-Length":      "42",
		"x-zcode-app-version": "4.2.1",
	}
	got := zcodeWireHeaderOrder(headers)
	wantTail := []string{"host", "connection", "accept-encoding", "content-length"}
	if len(got) < len(wantTail) || !slices.Equal(got[len(got)-len(wantTail):], wantTail) {
		t.Fatalf("order = %v, want runtime tail %v last", got, wantTail)
	}
	head := got[:len(got)-len(wantTail)]
	if !slices.IsSorted(head) {
		t.Errorf("user headers not sorted by lower-cased name: %v", head)
	}
	seen := map[string]bool{}
	for _, name := range got {
		if seen[name] {
			t.Errorf("duplicate header %q in order %v", name, got)
		}
		seen[name] = true
	}
}

func TestGetZcodeStealthClientBuilds(t *testing.T) {
	client, err := getZcodeStealthClient(nil)
	if err != nil {
		t.Fatalf("getZcodeStealthClient(nil) error = %v", err)
	}
	if client == nil || client.client == nil {
		t.Fatal("stealth client was not constructed")
	}
}
