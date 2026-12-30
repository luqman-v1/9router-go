package chat

import (
	json "encoding/json/v2"
	"testing"

	"9router/proxy/internal/providers"
)

// TestProbeOAuthConnectionMatchesTheGeneralPath is the pin for the probe: for
// every shape a stored connection blob can hold, reading it through the probe
// must give the same answer the general map decode gave, because the probe
// replaced that decode on the request path.
//
// Where the probe cannot read a shape it returns ok=false and the caller falls
// back to the map decode, so this checks the composition: the probe where it
// succeeds, the map where it does not, and never a different answer.
func TestProbeOAuthConnectionMatchesTheGeneralPath(t *testing.T) {
	shapes := []struct {
		name string
		raw  string
	}{
		{"the usual shape", `{"provider":"gemini","accessToken":"at-1","refreshToken":"rt-1","expiresAt":"2030-01-01T00:00:00Z","projectId":"p-1"}`},
		{"missing members", `{"provider":"gemini"}`},
		{"empty blob", `{}`},
		{"null members", `{"accessToken":null,"refreshToken":null,"expiresAt":null,"projectId":null}`},
		{"empty strings", `{"accessToken":"","refreshToken":"","expiresAt":"","projectId":""}`},
		{"apiKey present and used", `{"accessToken":"at-1","apiKey":"sk-live"}`},
		{"apiKey present but empty", `{"accessToken":"at-1","apiKey":""}`},
		{"apiKey absent", `{"accessToken":"at-1"}`},
		{"the whole blob, with members the probe ignores", `{"provider":"gemini","authType":"oauth","baseUrl":"https://example.invalid","quota":{"daily":1000},"catalog":[{"id":"m1"},{"id":"m2"}],"accessToken":"at-1","refreshToken":"rt-1"}`},
		// A member the probe expects to be a string holding something else: the
		// probe must refuse this so the general path, which reads "" for it,
		// still runs.
		{"accessToken is a number", `{"accessToken":123,"refreshToken":"rt-1"}`},
		{"projectId is an object", `{"projectId":{"id":"p"},"accessToken":"at-1"}`},
		{"expiresAt is a bool", `{"expiresAt":true,"accessToken":"at-1"}`},
		{"apiKey is a number", `{"apiKey":7,"accessToken":"at-1"}`},
		{"malformed json", `{"accessToken":`},
		{"not json at all", `this is not json`},
		{"json null", `null`},
		{"json array", `[]`},
		{"json string", `"hello"`},
	}

	for _, tt := range shapes {
		t.Run(tt.name, func(t *testing.T) {
			probe, ok := probeOAuthConnection(tt.raw)

			var connMap map[string]any
			mapErr := json.Unmarshal([]byte(tt.raw), &connMap)
			general := providers.ParseOAuthConnection(connMap)

			if !ok {
				// The probe refused, so the caller runs the general decode —
				// the code that handled this shape before, byte for byte.
				// Nothing to compare: the answer is the general path's own.
				// This branch is what makes the change safe rather than merely
				// faster, and every shape that lands here is unchanged.
				return
			}

			if mapErr != nil || general == nil {
				t.Fatalf("probe read a blob the general path does not: probe=%+v mapErr=%v", probe, mapErr)
			}
			if probe.AccessToken != general.AccessToken ||
				probe.RefreshToken != general.RefreshToken ||
				probe.ExpiresAt != general.ExpiresAt ||
				probe.ProjectID != general.ProjectID {
				t.Fatalf("the four OAuth members differ:\n probe   %+v\n general %+v", probe, general)
			}
		})
	}
}

// TestProbeOAuthConnectionTellsAbsentAPIKeyFromEmpty pins the presence
// distinction the iFlow/Kiro check depends on: a stored apiKey of "" is present,
// and an absent one is not, and the two must not be conflated.
func TestProbeOAuthConnectionTellsAbsentAPIKeyFromEmpty(t *testing.T) {
	absent, ok := probeOAuthConnection(`{"accessToken":"at"}`)
	if !ok || absent.APIKey != nil {
		t.Fatalf("an absent apiKey read as %v (ok=%v), want nil", absent.APIKey, ok)
	}
	present, ok := probeOAuthConnection(`{"accessToken":"at","apiKey":""}`)
	if !ok || present.APIKey == nil || *present.APIKey != "" {
		t.Fatalf("an empty apiKey read as %v (ok=%v), want a pointer to \"\"", present.APIKey, ok)
	}
	set, ok := probeOAuthConnection(`{"accessToken":"at","apiKey":"sk-live"}`)
	if !ok || set.APIKey == nil || *set.APIKey != "sk-live" {
		t.Fatalf("a set apiKey read as %v (ok=%v), want sk-live", set.APIKey, ok)
	}
}

// TestProbeOAuthConnectionReadsTheStoredMemberNames pins the exact member names,
// including projectId's lowercase p, against what the general path reads.
func TestProbeOAuthConnectionReadsTheStoredMemberNames(t *testing.T) {
	raw := `{"accessToken":"at","refreshToken":"rt","expiresAt":"2030-01-01T00:00:00Z","projectId":"p"}`
	probe, ok := probeOAuthConnection(raw)
	if !ok {
		t.Fatal("the probe refused a well-formed blob")
	}
	want := &providers.OAuthConnectionData{
		AccessToken: "at", RefreshToken: "rt",
		ExpiresAt: "2030-01-01T00:00:00Z", ProjectID: "p",
	}
	got := probe.oauthConnectionData()
	if got.AccessToken != want.AccessToken || got.RefreshToken != want.RefreshToken ||
		got.ExpiresAt != want.ExpiresAt || got.ProjectID != want.ProjectID {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
