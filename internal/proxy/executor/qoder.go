package executor

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"encoding/pem"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/providers"
)

const qoderRSAPublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

func parseQoderPublicKey() (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(qoderRSAPublicKeyPEM))
	if block == nil {
		return nil, fmt.Errorf("invalid PEM block")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("not RSA public key")
	}
	return rsaPub, nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padding := blockSize - (len(data) % blockSize)
	padText := bytes.Repeat([]byte{byte(padding)}, padding)
	return append(data, padText...)
}

func aesEncryptCBCBase64(plaintext []byte, key []byte) (string, error) {
	if len(key) != 16 {
		return "", fmt.Errorf("aes key must be 16 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	mode := cipher.NewCBCEncrypter(block, key)
	mode.CryptBlocks(ciphertext, padded)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func rsaEncryptBase64(data []byte) (string, error) {
	pub, err := parseQoderPublicKey()
	if err != nil {
		return "", err
	}
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, pub, data)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

func md5Hex(data []byte) string {
	h := md5.Sum(data)
	return hex.EncodeToString(h[:])
}

// qoderCosySigPath mirrors upstream shared/qoder/cosy.js computeSigPath: the
// request pathname with the leading "/algo" stripped.
func qoderCosySigPath(requestURL string) string {
	u, err := url.Parse(requestURL)
	if err != nil {
		return requestURL
	}
	pathname := u.Path
	if pathname == "" {
		pathname = requestURL
	}
	return strings.TrimPrefix(pathname, "/algo")
}

// QoderCosyCreds carries the identity a COSY signature is bound to. Mirrors
// upstream's `creds` argument (open-sse/shared/qoder/cosy.js buildCosyHeaders).
// UserID and MachineID come from the connection's providerSpecificData, not
// from the request: Qoder rejects a signature made with any other account.
type QoderCosyCreds struct {
	UserID    string
	AuthToken string
	Name      string
	Email     string
	MachineID string
}

// BuildQoderCosyHeaders signs a Qoder request for any COSY path (chat and the
// model list share the scheme). Exported for the dashboard key-validate probe.
func BuildQoderCosyHeaders(body []byte, requestURL string, creds QoderCosyCreds, signatureBody ...[]byte) (map[string]string, error) {
	return buildQoderCosyHeaders(body, requestURL, creds, signatureBody...)
}

func buildQoderCosyHeaders(body []byte, requestURL string, creds QoderCosyCreds, signatureBody ...[]byte) (map[string]string, error) {
	// Upstream throws on a missing user id or token rather than inventing one:
	// a signature over a made-up account is rejected with
	// 403 {"code":"105","message":"Login expired"}, which reads as an expired
	// login instead of the real problem (a connection that never stored its
	// userId). Failing here names it.
	if creds.UserID == "" {
		return nil, fmt.Errorf("qoder: COSY signing needs the account user id — re-authorize this connection")
	}
	if creds.AuthToken == "" {
		return nil, fmt.Errorf("qoder: COSY signing needs an auth token")
	}
	userID, token := creds.UserID, creds.AuthToken

	aesKeyStr := uuid.New().String()[:16]
	aesKey := []byte(aesKeyStr)

	userInfoJSON, err := json.Marshal(map[string]string{
		"uid":                  userID,
		"security_oauth_token": token,
		"name":                 creds.Name,
		"aid":                  "",
		"email":                creds.Email,
	})
	if err != nil {
		return nil, err
	}

	infoB64, err := aesEncryptCBCBase64(userInfoJSON, aesKey)
	if err != nil {
		return nil, err
	}

	cosyKeyB64, err := rsaEncryptBase64(aesKey)
	if err != nil {
		return nil, err
	}

	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	reqID := uuid.New().String()

	payloadJSON, _ := json.Marshal(map[string]string{
		"version":     "v1",
		"requestId":   reqID,
		"info":        infoB64,
		"cosyVersion": providers.QoderCLIVersion(),
		"ideVersion":  "",
	})
	payloadB64 := base64.StdEncoding.EncodeToString(payloadJSON)

	signatureBytes := body
	if len(signatureBody) > 0 && len(signatureBody[0]) > 0 {
		signatureBytes = signatureBody[0]
	}
	sigPath := qoderCosySigPath(requestURL)
	sigInput := fmt.Sprintf("%s\n%s\n%s\n%s\n%s", payloadB64, cosyKeyB64, timestamp, string(signatureBytes), sigPath)
	sig := md5Hex([]byte(sigInput))

	// Upstream persists the machine UUID on the connection so every request
	// from one auth presents the same machine (cosy.js generateMachineId).
	// Connections that predate machine-id persistence (PAT connections) have
	// none stored: a random uuid per request makes each call look like a
	// brand-new device, and a new device rejoins the back of the model queue.
	// A stable derivation from the user id keeps the queue position instead.
	machineID := creds.MachineID
	if machineID == "" {
		machineID = QoderDeriveMachineID(creds.UserID)
	}
	bodyHash := md5Hex(body)
	bodyLength := fmt.Sprintf("%d", len(body))

	headers := map[string]string{
		"Authorization":          "Bearer COSY." + payloadB64 + "." + sig,
		"Cosy-Key":               cosyKeyB64,
		"Cosy-User":              userID,
		"Cosy-Date":              timestamp,
		"Cosy-Version":           providers.QoderCLIVersion(),
		"Cosy-Machineid":         machineID,
		"Cosy-Machinetoken":      machineID,
		"Cosy-Machinetype":       "5",
		"Cosy-Machineos":         "x86_64_windows",
		"Cosy-Clienttype":        "5",
		"Cosy-Clientip":          "127.0.0.1",
		"Cosy-Bodyhash":          bodyHash,
		"Cosy-Bodylength":        bodyLength,
		"Cosy-Sigpath":           sigPath,
		"Cosy-Data-Policy":       "disagree",
		"Cosy-Organization-Id":   "",
		"Cosy-Organization-Tags": "",
		"Login-Version":          "v2",
		"X-Request-Id":           reqID,
	}

	return headers, nil
}

// qoderCosyCreds reads the signing identity off the connection's
// providerSpecificData. Upstream does the same (qoderModels.js
// cosyCredsFromConnection), and the userId is not optional: it is the account
// the signature is verified against, so a connection without one cannot sign
// a usable request.
func qoderCosyCreds(psd map[string]any, token string) QoderCosyCreds {
	creds := QoderCosyCreds{AuthToken: token}
	if psd == nil {
		return creds
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := psd[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	creds.UserID = pick("userId", "user_id", "id")
	creds.MachineID = pick("machineId", "machine_id")
	creds.Name = pick("name", "displayName")
	creds.Email = pick("email")
	return creds
}
