package keyedhash

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"sync"

	"9router/proxy/internal/config"
)

// installKey is the per-install HMAC key: the persisted JWT secret, so a
// digest that is stored or compared across a restart stays the same on the
// same install and is still keyed by a secret an attacker with the value
// does not have.
var installKey = sync.OnceValue(func() []byte {
	if secret := config.LoadConfig().JWTSecret; secret != "" {
		return []byte(secret)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
})

// NewHash returns an HMAC-SHA256 hash keyed with the install key, for
// derivations that write incrementally.
func NewHash() hash.Hash { return hmac.New(sha256.New, installKey()) }

// StableSum returns HMAC-SHA256(installKey, parts...).
func StableSum(parts ...[]byte) []byte {
	mac := NewHash()
	for _, p := range parts {
		_, _ = mac.Write(p)
	}
	return mac.Sum(nil)
}

// StableHex returns StableSum(parts...) as lowercase hex.
func StableHex(parts ...[]byte) string { return hex.EncodeToString(StableSum(parts...)) }
