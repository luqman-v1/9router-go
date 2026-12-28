package keyedhash

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestSumIsStableInProcessAndNotTheBareDigest(t *testing.T) {
	a := Sum([]byte("key"))
	if hex.EncodeToString(a) != Hex([]byte("key")) {
		t.Fatal("Sum and Hex disagree")
	}
	if len(a) != sha256.Size {
		t.Fatalf("digest length = %d, want %d", len(a), sha256.Size)
	}
	bare := sha256.Sum256([]byte("key"))
	if string(a) == string(bare[:]) {
		t.Fatal("Sum equals the unkeyed SHA-256 of the input")
	}
	joined := Sum([]byte("ke"), []byte("y"))
	if string(joined) != string(a) {
		t.Fatal("parts are not concatenated")
	}
}
