// Package keyedhash derives opaque in-process keys with HMAC-SHA256 under a
// random per-process key, so a map key built from a credential is not an
// unkeyed digest of it.
package keyedhash

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// processKey is the per-process HMAC key for in-memory lookup keys: every
// consumer holds its state only for the lifetime of this process.
var processKey = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
})

// Sum returns HMAC-SHA256(key, parts...) under the process-local key.
func Sum(parts ...[]byte) []byte {
	mac := hmac.New(sha256.New, processKey())
	for _, p := range parts {
		_, _ = mac.Write(p)
	}
	return mac.Sum(nil)
}

// Hex returns Sum(parts...) as lowercase hex.
func Hex(parts ...[]byte) string { return hex.EncodeToString(Sum(parts...)) }
