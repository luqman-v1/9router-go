package browsercookies

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"crypto/sha256"
	"runtime"

	"golang.org/x/crypto/pbkdf2"
)

func decryptCookieBytes(buf, key256, key128 []byte) []byte {
	if len(buf) < 4 {
		return nil
	}
	prefix := string(buf[:3])
	if prefix != "v10" && prefix != "v11" {
		// A value that is not versioned is a DPAPI blob, which only
		// Windows can open and only under the user's own privilege.
		if plain, err := dpapiUnprotect(buf); err == nil && len(plain) > 0 {
			return plain
		}
		return nil
	}
	rest := buf[3:]

	if len(rest) >= 12+aes.BlockSize && len(key256) == 32 {
		if block, err := aes.NewCipher(key256); err == nil {
			if gcm, err := cipher.NewGCM(block); err == nil {
				nonce := rest[:12]
				ciphertext := rest[12:]
				if plain, err := gcm.Open(nil, nonce, ciphertext, nil); err == nil {
					return plain
				}
			}
		}
	}
	if len(rest) >= aes.BlockSize && len(rest)%aes.BlockSize == 0 && len(key128) == 16 {
		if block, err := aes.NewCipher(key128); err == nil {
			iv := bytes.Repeat([]byte{0x20}, aes.BlockSize)
			out := make([]byte, len(rest))
			cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, rest)
			if plain, ok := stripPadding(out); ok {
				return plain
			}
		}
	}
	return nil
}

func stripPadding(out []byte) ([]byte, bool) {
	if len(out) == 0 {
		return nil, false
	}
	pad := int(out[len(out)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(out) {
		return nil, false
	}
	for _, b := range out[len(out)-pad:] {
		if int(b) != pad {
			return nil, false
		}
	}
	return out[:len(out)-pad], true
}

func stripDomainPrefix(buf []byte, host string) []byte {
	if len(buf) >= sha256.Size {
		sum := sha256.Sum256([]byte(host))
		if bytes.Equal(buf[:sha256.Size], sum[:]) {
			return buf[sha256.Size:]
		}
	}
	return buf
}

func pbkdf2Key(password string, length int) []byte {
	return pbkdf2KeyRounds(password, length, 1)
}

func pbkdf2KeyRounds(password string, length, rounds int) []byte {
	return pbkdf2.Key([]byte(password), []byte("saltysalt"), rounds, length, sha1.New)
}

type keyCandidate struct {
	key256 []byte
	key128 []byte
}

func detectBestKey(ctx context.Context, rows []chromiumRow, dbPath string) (best256, best128 []byte, ok bool) {
	var candidates []keyCandidate
	localStateKeyFound := false
	for _, path := range findLocalStatePaths(dbPath) {
		key, ok := readLocalStateMasterKey(path)
		if !ok || len(key) != 32 {
			continue
		}
		candidates = append(candidates, keyCandidate{key256: key})
		localStateKeyFound = true
	}
	for _, password := range candidatePasswords(ctx, dbPath) {
		candidates = append(candidates, keyCandidate{
			key256: pbkdf2Key(password, 32),
			key128: pbkdf2Key(password, 16),
		})
		if runtime.GOOS == "darwin" && password != "" {
			candidates = append(candidates, keyCandidate{key128: pbkdf2KeyRounds(password, 16, 1003)})
		}
	}

	encrypted := 0
	for _, row := range rows {
		if len(row.encrypted) > 0 {
			encrypted++
		}
	}
	if encrypted == 0 {
		return nil, nil, true
	}

	bestScore := 0
	for _, candidate := range candidates {
		score := 0
		for _, row := range rows {
			if len(row.encrypted) == 0 {
				continue
			}
			if decryptCookieBytes(row.encrypted, candidate.key256, candidate.key128) != nil {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			best256 = candidate.key256
			best128 = candidate.key128
			ok = true
			if score == encrypted {
				break
			}
		}
	}
	if !ok && localStateKeyFound && len(candidates) > 0 {
		return candidates[0].key256, nil, true
	}
	return best256, best128, ok
}
