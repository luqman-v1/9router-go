package dashboard

import (
	"context"
	"strings"
	"testing"
)

func TestFetchKadoUsage_NoQuotaAPI(t *testing.T) {
	res, ok := fetchProviderUsage(context.Background(), "kado", map[string]any{"apiKey": "kado_test"})
	if !ok {
		t.Fatal("fetchProviderUsage must handle kado")
	}
	if res.message == "" || !strings.Contains(res.message, "kado.so/dashboard/usage") {
		t.Errorf("kado usage must point at the dashboard, got message=%q quotas=%v", res.message, res.quotas)
	}
	if len(res.quotas) != 0 {
		t.Errorf("kado publishes no quota rows, got %v", res.quotas)
	}
}
