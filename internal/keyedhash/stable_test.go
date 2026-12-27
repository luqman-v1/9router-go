package keyedhash

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestStableSumIsKeyedAndDeterministic(t *testing.T) {
	a, b := StableHex([]byte("abc")), StableHex([]byte("abc"))
	if a != b {
		t.Fatal("StableHex is not deterministic within a process")
	}
	if got := StableHex([]byte("ab"), []byte("c")); got != StableHex([]byte("abc")) {
		t.Fatal("parts are not concatenated")
	}
	bare := sha256.Sum256([]byte("abc"))
	if StableHex([]byte("abc")) == hex.EncodeToString(bare[:]) {
		t.Fatal("StableHex equals the unkeyed SHA-256 of the input")
	}
}
