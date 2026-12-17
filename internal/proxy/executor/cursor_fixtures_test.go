package executor

// Byte-exact fixtures produced by upstream code at commit
// 0518d09cb91816afb82149ea0deecdc464f8203a (open-sse/executors/cursor.js,
// utils/cursorProtobuf.js, utils/cursorChecksum.js, utils/cursorSession.js):
// every base64 blob in testdata/cursor_upstream_fixtures.json is that
// commit's own output, so the Go lane's parity is proven against the
// upstream algorithm, not against itself. The uuid sequence and clock were
// pinned when the fixtures were generated, so the bytes are stable.
//
// The fixtures live in a data file because base64 blobs carrying
// JWT-shaped segments do not survive a credential-redacting file channel.

import (
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

type cursorFixtures struct {
	Checksum              string `json:"checksum"`
	MachineID             string `json:"machineId"`
	NowMs                 int64  `json:"nowMs"`
	HashedPlain           string `json:"hashedPlain"`
	HashedSalted          string `json:"hashedSalted"`
	SessionID             string `json:"sessionId"`
	SessionIDFromPrefixed string `json:"sessionIdFromPrefixed"`
	SafeStorage           struct {
		Plaintext string `json:"plaintext"`
		Password  string `json:"password"`
		Wrapped   string `json:"wrapped"`
		Decrypted string `json:"decrypted"`
	} `json:"safeStorage"`
	Headers      map[string]string `json:"headers"`
	HeadersInput struct {
		Token     string `json:"token"`
		MachineID string `json:"machineId"`
		GhostMode bool   `json:"ghostMode"`
	} `json:"headersInput"`
	ChatBody       string `json:"chatBody"`
	ToolResultBody string `json:"toolResultBody"`
	AgentFrame     string `json:"agentFrame"`
	Frames         struct {
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
		ToolCall string `json:"toolCall"`
		TextGzip string `json:"textGzip"`
	} `json:"frames"`
	TrailerAuth string `json:"trailerAuth"`
}

func loadCursorFixtures(t *testing.T) cursorFixtures {
	t.Helper()
	raw, err := os.ReadFile("testdata/cursor_upstream_fixtures.json")
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var f cursorFixtures
	if err := jsonv2.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse fixtures: %v", err)
	}
	return f
}

// cursorPinFixtureClock pins the lane clock to the fixture generation time.
func cursorPinFixtureClock(t *testing.T, ms int64) {
	t.Helper()
	cursorLaneTime = func() time.Time { return time.UnixMilli(ms) }
	t.Cleanup(func() { cursorLaneTime = time.Now })
}

// cursorPinFixtureUUIDs pins the uuid source to the fixture sequence.
func cursorPinFixtureUUIDs(t *testing.T) {
	t.Helper()
	seq := []string{
		"11111111-1111-4111-8111-111111111111",
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
		"44444444-4444-4444-8444-444444444444",
		"55555555-5555-4555-8555-555555555555",
		"66666666-6666-4666-8666-666666666666",
		"77777777-7777-4777-8777-777777777777",
		"88888888-8888-4888-8888-888888888888",
	}
	idx := 0
	cursorNewUUID = func() string {
		v := seq[idx%len(seq)]
		idx++
		return v
	}
	t.Cleanup(func() { cursorNewUUID = uuid.NewString })
}
func fixtureClockNow(ms int64) time.Time { return time.UnixMilli(ms) }

func cursorFixtureB64(t *testing.T, b64 string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("fixture base64: %v", err)
	}
	return b
}
