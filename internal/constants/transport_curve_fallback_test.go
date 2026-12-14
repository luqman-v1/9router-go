package constants

import (
	"crypto/tls"
	"testing"
)

// Upstream decolua/9router@bcab1426 replaced the fetch dispatcher's default
// curve list (X25519 alone) with X25519:P-256:P-384, overridable through
// NINEROUTER_TLS_ECDH_CURVE: the PQ-hybrid group Node 22 / OpenSSL 3.6 sends
// first is reset by some ISP DPI, classical groups pass, and the NIST fallback
// covers older servers. The outbound transport this fork builds is
// DefaultHTTPTransportConfig.NewTransport, so its CurvePreferences are the Go
// equivalent of upstream's TLS_ECDH_CURVE.
func TestNewTransportOffersClassicalCurveFallbacks(t *testing.T) {
	got := outboundCurvePreferences(t)
	want := []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}
	if !curveListsEqual(got, want) {
		t.Fatalf("CurvePreferences = %v, want %v", got, want)
	}
}

// The env override is upstream's escape hatch: an operator whose network path
// wants a different list sets NINEROUTER_TLS_ECDH_CURVE and gets exactly it.
func TestNewTransportCurveEnvOverride(t *testing.T) {
	t.Setenv("NINEROUTER_TLS_ECDH_CURVE", "P-256:X25519")
	got := outboundCurvePreferences(t)
	want := []tls.CurveID{tls.CurveP256, tls.X25519}
	if !curveListsEqual(got, want) {
		t.Fatalf("CurvePreferences = %v, want %v", got, want)
	}
}

// An empty or unusable override must not leave the transport with no usable
// curve at all: the default list stands.
func TestNewTransportCurveEnvInvalidKeepsDefault(t *testing.T) {
	for _, value := range []string{"", "  ", "nonsense"} {
		t.Run("NINEROUTER_TLS_ECDH_CURVE="+value, func(t *testing.T) {
			t.Setenv("NINEROUTER_TLS_ECDH_CURVE", value)
			got := outboundCurvePreferences(t)
			want := []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}
			if !curveListsEqual(got, want) {
				t.Fatalf("CurvePreferences = %v, want the default %v", got, want)
			}
		})
	}
}

// outboundCurvePreferences returns the curves the shared outbound transport
// offers, or nil when it carries no TLS config at all (Go's hybrid-first
// default is then in force).
func outboundCurvePreferences(t *testing.T) []tls.CurveID {
	t.Helper()
	tr := DefaultHTTPTransportConfig.NewTransport()
	if tr.TLSClientConfig == nil {
		return nil
	}
	return tr.TLSClientConfig.CurvePreferences
}

func curveListsEqual(got, want []tls.CurveID) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
