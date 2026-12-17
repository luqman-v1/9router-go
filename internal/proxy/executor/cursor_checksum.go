package executor

// Cursor auth headers and the x-cursor-checksum Jyh cipher
// (port of open-sse/utils/cursorChecksum.js at upstream decolua/9router
// 0518d09cb91816afb82149ea0deecdc464f8203a).

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/proxy/cursorsession"
)

// cursorNewUUID is the lane's uuid source. Tests pin it to the fixture
// sequence so request bytes match the upstream-generated fixtures.
var cursorNewUUID = uuid.NewString

// cursorClientVersion / cursorClientCommit are the IDE client identity the
// Cursor API expects on the Connect lanes.
const (
	cursorClientVersion = "3.12.17"
	cursorClientCommit  = "0fb762053c34788bb7760d5673f8a6d4c8589d50"
)

// cursorHashed64Hex is upstream generateHashed64Hex: sha256(input+salt) hex.
func cursorHashed64Hex(input, salt string) string {
	sum := sha256.Sum256([]byte(input + salt))
	return hex.EncodeToString(sum[:])
}

// cursorDNSNamespace is the DNS namespace UUID uuidv5 uses upstream
// (uuidv5.DNS), big-endian as RFC 4122 spells it.
var cursorDNSNamespace = []byte{
	0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1,
	0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
}

// cursorSessionID is upstream generateSessionId: uuidv5 of the token in the
// DNS namespace.
func cursorSessionID(authToken string) string {
	h := sha1.New()
	_, _ = h.Write(cursorDNSNamespace)
	_, _ = h.Write([]byte(authToken))
	sum := h.Sum(nil)
	sum[6] = (sum[6] & 0x0f) | 0x50 // version 5
	sum[8] = (sum[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// cursorChecksum is upstream generateCursorChecksum: the Jyh-cipher
// obfuscation of a 6-byte timestamp, URL-safe base64 without padding,
// suffixed with the machine id. The timestamp is
// floor(now.UnixMilli()/1e6), so a fixed now pins a fixed checksum.
//
// The byte extraction reproduces JavaScript's `>>` semantics exactly:
// ToInt32(value) then a shift count taken mod 32, which is what upstream's
// byte array really contains (the high "bytes" of a 6-byte big-endian
// timestamp are the wrapped low bytes, not zeros).
func cursorChecksum(machineID string, now time.Time) string {
	timestamp := now.UnixMilli() / 1e6
	v := int32(timestamp)
	shifted := func(n int) byte { return byte(uint32(v) >> (uint(n) % 32)) }
	b := []byte{
		shifted(40), shifted(32), shifted(24),
		shifted(16), shifted(8), byte(v),
	}
	t := 165
	for i := range b {
		b[i] = byte((int(b[i])^t)+i) & 0xFF
		t = int(b[i])
	}
	return cursorBase64URLNoPad(b) + machineID
}

const cursorBase64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

func cursorBase64URLNoPad(b []byte) string {
	var out strings.Builder
	for i := 0; i < len(b); i += 3 {
		a := int(b[i])
		var c int
		if i+1 < len(b) {
			c = int(b[i+1])
		}
		var d int
		if i+2 < len(b) {
			d = int(b[i+2])
		}
		out.WriteByte(cursorBase64Alphabet[a>>2])
		out.WriteByte(cursorBase64Alphabet[((a&3)<<4)|(c>>4)])
		if i+1 < len(b) {
			out.WriteByte(cursorBase64Alphabet[((c&15)<<2)|(d>>6)])
		}
		if i+2 < len(b) {
			out.WriteByte(cursorBase64Alphabet[d&63])
		}
	}
	return out.String()
}

// cursorCleanToken strips the "userid::" prefix a stored Cursor session can
// carry (upstream buildCursorHeaders).
func cursorCleanToken(accessToken string) string {
	if i := strings.Index(accessToken, "::"); i >= 0 {
		return accessToken[i+2:]
	}
	return accessToken
}

// cursorTimezone reports the client timezone header value: the TZ
// environment when the host sets one, UTC otherwise (upstream reads
// Intl resolved timezone).
func cursorTimezone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	return "UTC"
}

// cursorBuildHeaders assembles the Connect RPC headers the Cursor lanes
// send (upstream buildCursorHeaders). A token still wrapped in the
// safe-storage envelope is refused rather than shipped as a bearer.
func cursorBuildHeaders(accessToken, machineID string, ghostMode bool, now time.Time) (http.Header, error) {
	if cursorsession.IsEncryptedSecret(accessToken) {
		return nil, cursorsession.ErrEncryptedToken
	}
	clean := cursorCleanToken(accessToken)
	if machineID == "" {
		machineID = cursorHashed64Hex(clean, "machineId")
	}
	h := http.Header{}
	h.Set("authorization", "Bearer "+clean)
	h.Set("connect-accept-encoding", "gzip")
	h.Set("connect-protocol-version", "1")
	h.Set("content-type", "application/connect+proto")
	h.Set("user-agent", "connect-es/1.6.1")
	h.Set("x-amzn-trace-id", "Root="+cursorNewUUID())
	h.Set("x-client-key", cursorHashed64Hex(clean, ""))
	h.Set("x-cursor-checksum", cursorChecksum(machineID, now))
	h.Set("x-cursor-client-version", cursorClientVersion)
	h.Set("x-cursor-client-commit", cursorClientCommit)
	h.Set("x-cursor-client-type", "ide")
	h.Set("x-cursor-client-os", cursorGOOS())
	h.Set("x-cursor-client-arch", cursorGOARCH())
	h.Set("x-cursor-client-device-type", "desktop")
	h.Set("x-cursor-config-version", cursorNewUUID())
	h.Set("x-cursor-timezone", cursorTimezone())
	if ghostMode {
		h.Set("x-ghost-mode", "true")
	} else {
		h.Set("x-ghost-mode", "false")
	}
	h.Set("x-request-id", cursorNewUUID())
	h.Set("x-session-id", cursorSessionID(clean))
	return h, nil
}

// cursorGhostMode reads the connection's ghost-mode flag (default on, like
// upstream providerSpecificData.ghostMode !== false).
func cursorGhostMode(connData map[string]any) bool {
	if connData == nil {
		return true
	}
	v, ok := connData["ghostMode"]
	if !ok {
		return true
	}
	b, ok := v.(bool)
	if !ok {
		return true
	}
	return b
}
