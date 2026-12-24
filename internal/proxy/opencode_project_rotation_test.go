package proxy

import (
	"testing"
)

// A session with no rotation registered resolves to no project, so header
// building falls back to the installation project.
func TestOpenCodeProjectForSessionUnregistered(t *testing.T) {
	if got := OpenCodeProjectForSession(GenerateOpenCodeSessionID()); got != "" {
		t.Errorf("unregistered session project = %q, want empty", got)
	}
	if got := OpenCodeProjectForSession(""); got != "" {
		t.Errorf("empty session project = %q, want empty", got)
	}
}

// Rotation mints a fresh 40-hex project for the fresh session, drops the
// failed session's entry, and sticks: later lookups for the fresh session
// resolve to the same project, an unrelated session is unaffected, and a
// second rotation onto the same fresh session (lost race) keeps it.
func TestRotateOpenCodeProjectForSession(t *testing.T) {
	failed := GenerateOpenCodeSessionID()
	fresh := GenerateOpenCodeSessionID()
	other := GenerateOpenCodeSessionID()
	base := OpenCodeProjectID()

	rotated := RotateOpenCodeProjectForSession(failed, fresh)
	if rotated == "" || rotated == base {
		t.Fatalf("rotated project = %q, want a fresh id distinct from the installation project %q", rotated, base)
	}
	if len(rotated) != 40 {
		t.Errorf("rotated project %q must keep the 40-hex sha1 shape, got length %d", rotated, len(rotated))
	}

	cases := []struct {
		name    string
		session string
		want    string
	}{
		{name: "fresh session resolves to the rotated project", session: fresh, want: rotated},
		{name: "failed session entry is dropped", session: failed, want: ""},
		{name: "unrelated session is unaffected", session: other, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OpenCodeProjectForSession(tc.session); got != tc.want {
				t.Errorf("OpenCodeProjectForSession(%q) = %q, want %q", tc.session, got, tc.want)
			}
		})
	}

	if again := RotateOpenCodeProjectForSession(failed, fresh); again != rotated {
		t.Errorf("re-rotating onto the same fresh session = %q, want the existing %q", again, rotated)
	}
}

// Header building prefers the rotated project for the session it is
// registered to, keeps the installation project otherwise, and an explicit
// caller pin still wins over the rotation.
func TestBuildOpenCodeHeadersRotatedProject(t *testing.T) {
	failed := GenerateOpenCodeSessionID()
	fresh := GenerateOpenCodeSessionID()
	base := OpenCodeProjectID()
	rotated := RotateOpenCodeProjectForSession(failed, fresh)

	cases := []struct {
		name      string
		raw       map[string]string
		sessionID string
		want      string
	}{
		{name: "rotated session uses the rotated project", sessionID: fresh, want: rotated},
		{name: "unrotated session uses the installation project", sessionID: GenerateOpenCodeSessionID(), want: base},
		{name: "failed session falls back to the installation project", sessionID: failed, want: base},
		{
			name:      "caller pin wins over the rotation",
			raw:       map[string]string{"x-opencode-project": "pinned-by-caller"},
			sessionID: fresh,
			want:      "pinned-by-caller",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildOpenCodeHeaders(tc.raw, tc.sessionID, true)["x-opencode-project"]
			if got != tc.want {
				t.Errorf("x-opencode-project = %q, want %q", got, tc.want)
			}
		})
	}
}

// The registry is bounded like the stable-session cache: registering more
// than the limit evicts the oldest entry instead of growing without bound.
func TestRotateOpenCodeProjectForSessionBounded(t *testing.T) {
	first := GenerateOpenCodeSessionID()
	RotateOpenCodeProjectForSession(first, first)
	for i := 0; i < openCodeRotatedProjectLimit+2; i++ {
		session := GenerateOpenCodeSessionID()
		RotateOpenCodeProjectForSession(session, session)
	}
	if got := OpenCodeProjectForSession(first); got != "" {
		t.Errorf("oldest rotated project %q must be evicted past the limit, got %q", first, got)
	}
	// The newest registration survives eviction.
	newest := GenerateOpenCodeSessionID()
	want := RotateOpenCodeProjectForSession(newest, newest)
	if got := OpenCodeProjectForSession(newest); got != want {
		t.Errorf("newest rotated project = %q, want %q", got, want)
	}
}
