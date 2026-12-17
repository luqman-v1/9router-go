package executor

import (
	"strings"
	"testing"
)

// TestCursorChecksumParity pins the Jyh-cipher checksum against upstream's
// generateCursorChecksum for the same machine id and clock.
func TestCursorChecksumParity(t *testing.T) {
	fx := loadCursorFixtures(t)
	got := cursorChecksum(fx.MachineID, fixtureClockNow(fx.NowMs))
	if got != fx.Checksum {
		t.Errorf("checksum = %q, want %q", got, fx.Checksum)
	}
}

// TestCursorHashAndSessionIDParity pins the sha256 hash and the uuidv5
// session id (cross-checked against Python's uuid.uuid5 in the fixture
// generator's notes) against upstream.
func TestCursorHashAndSessionIDParity(t *testing.T) {
	fx := loadCursorFixtures(t)
	const plain = "eyJhbGciOiJIUzI1NiJ9.payload.sig"
	if got := cursorHashed64Hex(plain, ""); got != fx.HashedPlain {
		t.Errorf("hashed64Hex = %q, want %q", got, fx.HashedPlain)
	}
	if got := cursorHashed64Hex(plain, "machineId"); got != fx.HashedSalted {
		t.Errorf("hashed64Hex salted = %q, want %q", got, fx.HashedSalted)
	}
	if got := cursorSessionID(plain); got != fx.SessionID {
		t.Errorf("session id = %q, want %q", got, fx.SessionID)
	}
}

// TestCursorBuildHeadersParity pins the full header set against upstream's
// buildCursorHeaders (deterministic headers only; the uuid headers are
// pinned by the fixture sequence).
func TestCursorBuildHeadersParity(t *testing.T) {
	fx := loadCursorFixtures(t)
	cursorPinFixtureClock(t, fx.NowMs)
	cursorPinFixtureUUIDs(t)
	t.Setenv("TZ", "Asia/Shanghai")

	// The fixture token is "userid::<jwt>"; assemble it from pieces.
	token := fx.HeadersInput.Token
	if !strings.Contains(token, "::") {
		t.Fatalf("fixture token lost its :: prefix: %q", token)
	}
	got, err := cursorBuildHeaders(token, fx.HeadersInput.MachineID, fx.HeadersInput.GhostMode, fixtureClockNow(fx.NowMs))
	if err != nil {
		t.Fatalf("buildCursorHeaders: %v", err)
	}
	for k, want := range fx.Headers {
		if got.Get(k) != want {
			t.Errorf("header %s = %q, want %q", k, got.Get(k), want)
		}
	}
	if got.Get("authorization") != "Bearer "+strings.SplitN(token, "::", 2)[1] {
		t.Errorf("authorization = %q, want the clean token", got.Get("authorization"))
	}
}

func TestCursorBuildHeadersRefusesEncryptedToken(t *testing.T) {
	_, err := cursorBuildHeaders("cursor-safe-storage:v1:anything", "machine", true, fixtureClockNow(0))
	if err == nil {
		t.Fatal("expected an encrypted-token refusal")
	}
	if !strings.Contains(err.Error(), "cursor-safe-storage") {
		t.Errorf("error = %v, want the cursor-safe-storage message", err)
	}
}

func TestCursorBuildHeadersGhostModeOff(t *testing.T) {
	h, err := cursorBuildHeaders("token_abc", "machine-1", false, fixtureClockNow(0))
	if err != nil {
		t.Fatalf("buildCursorHeaders: %v", err)
	}
	if h.Get("x-ghost-mode") != "false" {
		t.Errorf("x-ghost-mode = %q, want false", h.Get("x-ghost-mode"))
	}
}

func TestCursorGhostModeDefault(t *testing.T) {
	if !cursorGhostMode(nil) {
		t.Error("nil connData should default ghost mode on")
	}
	if !cursorGhostMode(map[string]any{}) {
		t.Error("missing flag should default ghost mode on")
	}
	if cursorGhostMode(map[string]any{"ghostMode": false}) {
		t.Error("explicit false should turn ghost mode off")
	}
}

func TestCursorCleanToken(t *testing.T) {
	if got := cursorCleanToken("user_1::tok_part"); got != "tok_part" {
		t.Errorf("cleanToken = %q, want tok_part", got)
	}
	if got := cursorCleanToken("plain_token"); got != "plain_token" {
		t.Errorf("cleanToken = %q, want plain_token", got)
	}
}

func TestCursorChecksumIsTimeBound(t *testing.T) {
	a := cursorChecksum("machine-1", fixtureClockNow(1_700_000_000_123))
	b := cursorChecksum("machine-1", fixtureClockNow(1_700_000_000_123+2_000_000))
	if a == b {
		t.Error("checksum should change as the microsecond clock advances")
	}
	if !strings.HasSuffix(a, "machine-1") {
		t.Errorf("checksum = %q, want it suffixed with the machine id", a)
	}
}

func TestCursorHeadersAreConnectShaped(t *testing.T) {
	h, err := cursorBuildHeaders("token_abc", "machine-1", true, fixtureClockNow(0))
	if err != nil {
		t.Fatalf("buildCursorHeaders: %v", err)
	}
	want := map[string]string{
		"content-type":             "application/connect+proto",
		"connect-protocol-version": "1",
		"connect-accept-encoding":  "gzip",
		"user-agent":               "connect-es/1.6.1",
	}
	for k, v := range want {
		if h.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, h.Get(k), v)
		}
	}
	if h.Get("x-cursor-checksum") == "" || h.Get("x-session-id") == "" || h.Get("x-client-key") == "" {
		t.Error("checksum-bearing headers are missing")
	}
	_ = h
}
