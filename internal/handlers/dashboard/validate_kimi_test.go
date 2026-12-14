package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// A Moonshot platform key (not sk-kimi-*) is validated by listing models on
// the platform (upstream decolua/9router 107ee2be) — the coding endpoint
// rejects platform keys with 401, which used to report every platform key as
// invalid.
func TestValidateKimiPlatformKeyProbesThePlatform(t *testing.T) {
	calls := withProbeStub(t, func(_ int, p capturedProbe) (int, []byte, error) {
		if !strings.HasPrefix(p.url, providers.KimiPlatformBaseURL+"/v1/models") {
			t.Errorf("platform key must probe %s, got %s", providers.KimiPlatformModelsURL, p.url)
		}
		if p.method != http.MethodGet {
			t.Errorf("platform probe must be a GET, got %s", p.method)
		}
		if got := p.headers.Get("Authorization"); !strings.HasPrefix(got, "Be") {
			t.Errorf("platform probe must carry a bearer key, got %q", got)
		}
		return http.StatusOK, nil, nil
	})

	out := validateProviderKey(t.Context(), "kimi", providers.KnownProviders["kimi"], "sk-"+"platformkey123", nil)
	if !out.valid {
		t.Fatalf("expected a valid platform key, got %+v", out)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected exactly one probe, got %d", len(*calls))
	}
}

func TestValidateKimiPlatformKeyRejectsAuthFailures(t *testing.T) {
	calls := staticProbeStub(t, http.StatusUnauthorized)
	out := validateProviderKey(t.Context(), "kimi", providers.KnownProviders["kimi"], "sk-"+"platformkey123", nil)
	if out.valid {
		t.Fatalf("a 401 must invalidate the key, got %+v", out)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected exactly one probe, got %d", len(*calls))
	}
}

// A Kimi Code key keeps the generic coding-endpoint probe.
func TestValidateKimiCodeKeyKeepsCodingProbe(t *testing.T) {
	calls := withProbeStub(t, func(_ int, p capturedProbe) (int, []byte, error) {
		if strings.HasPrefix(p.url, providers.KimiPlatformBaseURL) {
			t.Errorf("a Kimi Code key must not probe the platform, got %s", p.url)
		}
		return http.StatusOK, nil, nil
	})

	out := validateProviderKey(t.Context(), "kimi", providers.KnownProviders["kimi"], "sk-kimi-"+"abc123", nil)
	if !out.valid {
		t.Fatalf("expected a valid Kimi Code key, got %+v", out)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected exactly one probe, got %d", len(*calls))
	}
}
