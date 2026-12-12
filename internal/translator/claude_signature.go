package translator

import (
	"encoding/base64"
	"strings"
)

const maxClaudeSignatureLen = 32 * 1024 * 1024
const claudeSignatureMarker = 0x12

func stripCachePrefix(rawSignature string) string {
	sig := strings.TrimSpace(rawSignature)
	if sig == "" {
		return ""
	}
	if idx := strings.Index(sig, "#"); idx >= 0 {
		return strings.TrimSpace(sig[idx+1:])
	}
	return sig
}

// normalizeClaudeSignatureForValidation trims and strips zero-width joiners
// that some clients inject into streamed signature deltas (upstream
// decolua/9router f62c8c04).
func normalizeClaudeSignatureForValidation(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case ' ', '\t', '\n', '\r', '\u200B', '\u200C', '\u200D', '\u2060', '\uFEFF':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HasClaudeSignaturePrefix reports whether a signature starts with a known
// Claude signature prefix ('E'/'R' envelope, or 'C' for the CAIS/CAQS envelope).
func HasClaudeSignaturePrefix(rawSignature string) bool {
	sig := stripCachePrefix(rawSignature)
	return len(sig) > 0 && (sig[0] == 'E' || sig[0] == 'R' || sig[0] == 'C')
}

// walkClaudeProtobuf walks a protobuf wire buffer calling visit for each field.
// Port of upstream walkProtobuf (open-sse/utils/claudeSignature.js, f62c8c04).
func walkClaudeProtobuf(buf []byte, visit func(fieldNum int, wireType int, value []byte) bool) bool {
	i := 0
	for i < len(buf) {
		tag, n := readClaudeVarint(buf[i:])
		if n <= 0 {
			return false
		}
		i += n
		fieldNum := int(tag >> 3)
		wireType := int(tag & 0x7)
		if fieldNum == 0 {
			return false
		}
		switch wireType {
		case 0: // varint
			_, n = readClaudeVarint(buf[i:])
			if n <= 0 {
				return false
			}
			i += n
			if !visit(fieldNum, wireType, nil) {
				return false
			}
		case 1: // 64-bit
			if i+8 > len(buf) {
				return false
			}
			if !visit(fieldNum, wireType, buf[i:i+8]) {
				return false
			}
			i += 8
		case 2: // length-delimited
			l, n := readClaudeVarint(buf[i:])
			if n <= 0 || i+n+int(l) > len(buf) {
				return false
			}
			i += n
			if !visit(fieldNum, wireType, buf[i:i+int(l)]) {
				return false
			}
			i += int(l)
		case 5: // 32-bit
			if i+4 > len(buf) {
				return false
			}
			if !visit(fieldNum, wireType, buf[i:i+4]) {
				return false
			}
			i += 4
		default:
			return false
		}
	}
	return true
}

func readClaudeVarint(buf []byte) (uint64, int) {
	var result uint64
	for i := 0; i < len(buf) && i < 10; i++ {
		b := buf[i]
		result |= uint64(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return result, i + 1
		}
	}
	return 0, -1
}

// inspectClaudeCaisPayload validates the CAIS envelope re-derived from
// CLIProxyAPI: outer protobuf field 1 = "claude.ai 2026-01-08" (or similar
// timestamped magic), field 2 = CAQS inner protobuf with field 1 = "CAQS".
// Port of upstream inspectClaudeCaisPayload (f62c8c04).
func inspectClaudeCaisPayload(decoded []byte) bool {
	if len(decoded) == 0 || decoded[0] != 0x0a {
		return false
	}
	magicOK := false
	caqsOK := false
	ok := walkClaudeProtobuf(decoded, func(fieldNum, wireType int, value []byte) bool {
		switch {
		case fieldNum == 1 && wireType == 2 && strings.HasPrefix(string(value), "claude.ai "):
			magicOK = true
		case fieldNum == 2 && wireType == 2:
			found := false
			walkClaudeProtobuf(value, func(innerNum, innerWire int, innerVal []byte) bool {
				if innerNum == 1 && innerWire == 2 && string(innerVal) == "CAQS" {
					found = true
				}
				return true
			})
			caqsOK = found
		}
		return true
	})
	return ok && magicOK && caqsOK
}

// IsValidClaudeSignature validates base64 layers and the Claude signature
// marker: 'E'/'R' envelopes (marker byte 0x12) and the 'C' CAIS/CAQS envelope.
// Port of upstream open-sse/utils/claudeSignature.js (decolua/9router f62c8c04).
func IsValidClaudeSignature(rawSignature string) bool {
	sig := normalizeClaudeSignatureForValidation(stripCachePrefix(rawSignature))
	if sig == "" || len(sig) > maxClaudeSignatureLen {
		return false
	}

	if sig[0] == 'C' {
		decoded, err := base64.StdEncoding.DecodeString(sig)
		if err != nil {
			return false
		}
		return inspectClaudeCaisPayload(decoded)
	}

	if sig[0] == 'E' {
		decoded, err := base64.StdEncoding.DecodeString(sig)
		if err != nil {
			return false
		}
		return len(decoded) > 0 && decoded[0] == claudeSignatureMarker
	}

	if sig[0] == 'R' {
		outer, err := base64.StdEncoding.DecodeString(sig)
		if err != nil || len(outer) == 0 || outer[0] != 0x45 { // 0x45 == 'E'
			return false
		}
		inner, err := base64.StdEncoding.DecodeString(string(outer))
		if err != nil {
			return false
		}
		return len(inner) > 0 && inner[0] == claudeSignatureMarker
	}

	return false
}
