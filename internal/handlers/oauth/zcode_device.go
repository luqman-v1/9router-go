package oauth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"
)

func zcodeUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func zcodeOAuthOrigin() string {
	if v := strings.TrimSpace(os.Getenv("ZCODE_OAUTH_ORIGIN")); v != "" {
		return v
	}
	return "https://zcode.z.ai"
}

const zcodeLoginAppVersion = "4.2.1"

func zcodeLoginHeaders() map[string]string {
	return map[string]string{
		"User-Agent":          "ZCode/" + zcodeLoginAppVersion,
		"X-ZCode-App-Version": zcodeLoginAppVersion,
		"X-Title":             "Z Code@electron",
		"HTTP-Referer":        zcodeOAuthOrigin(),
		"X-Release-Channel":   "production",
		"X-Platform":          zcodeLoginPlatform(),
		"X-Os-Category":       zcodeLoginOSCategory(),
	}
}

func zcodeLoginPlatform() string {
	platform := runtime.GOOS
	if platform == "windows" {
		platform = "win32"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "ia32"
	}
	return platform + "-" + arch
}

func zcodeLoginOSCategory() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

func applyZcodeLoginHeaders(req *http.Request) {
	// Direct map assignment keeps the client's header casing on the wire;
	// Header.Set would canonicalize to Go's MIME form.
	for k, v := range zcodeLoginHeaders() {
		req.Header[k] = []string{v}
	}
}

func zcodeStartContext(ctx context.Context, provider string) (map[string]any, error) {
	origin := zcodeOAuthOrigin()
	// 32 random bytes hex-encoded (64 chars) — same shape as the bridge's
	// crypto.randomBytes(32).toString('hex'); the gateway rejects shorter
	// tokens with invalid_flow.
	pollBytes := make([]byte, 32)
	if _, err := rand.Read(pollBytes); err != nil {
		return nil, fmt.Errorf("poll token entropy: %w", err)
	}
	pollToken := hex.EncodeToString(pollBytes)

	payload, _ := json.Marshal(map[string]any{"provider": "zai"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/v1/oauth/cli/init",
		strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+pollToken)
	applyZcodeLoginHeaders(req)

	resp, err := deviceClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ZCode device init failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var out struct {
		Data *struct {
			FlowID       string  `json:"flow_id"`
			AuthorizeURL string  `json:"authorize_url"`
			ExpiresAt    float64 `json:"expires_at"`
			IntervalSec  float64 `json:"poll_interval_sec"`
			PollToken    string  `json:"poll_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Data == nil || resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ZCode device init failed (HTTP %d): %s", resp.StatusCode, firstN(string(raw), 200))
	}
	d := out.Data
	if d.FlowID == "" || d.AuthorizeURL == "" {
		return nil, fmt.Errorf("ZCode device init: missing flow_id or authorize_url in response")
	}

	returnedPollToken := d.PollToken
	if returnedPollToken == "" {
		returnedPollToken = pollToken
	}
	intervalSec := int(d.IntervalSec)
	if intervalSec < 2 {
		intervalSec = 2
	}
	expiresIn := 300 // default 5 min
	if d.ExpiresAt > 0 {
		remaining := int(d.ExpiresAt - float64(time.Now().Unix()))
		if remaining > 0 {
			expiresIn = remaining
		}
	}

	// Standard device-flow shape the frontend (ProviderDetailView) expects.
	// device_code = flowId (opaque polling key)
	// user_code = "" (ZCode has no short user-typeable code)
	// verification_uri_complete = the full authorize URL the user opens
	return map[string]any{
		"device_code":               d.FlowID,
		"user_code":                 "",
		"verification_uri":          d.AuthorizeURL,
		"verification_uri_complete": d.AuthorizeURL,
		"expires_in":                expiresIn,
		"interval":                  intervalSec,
		"session": map[string]any{
			"pollToken": returnedPollToken,
			"provider":  provider,
		},
	}, nil
}

func zcodePollContext(ctx context.Context, provider, flowID string, session map[string]any) (deviceTokens, error) {
	var t deviceTokens
	pollToken, _ := session["pollToken"].(string)
	if pollToken == "" {
		return t, fmt.Errorf("missing pollToken in session")
	}

	origin := zcodeOAuthOrigin()
	pollURL := origin + "/api/v1/oauth/cli/poll/" + flowID

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return t, fmt.Errorf("build poll request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+pollToken)
	applyZcodeLoginHeaders(req)

	resp, err := deviceClient.Do(req)
	if err != nil {
		return t, fmt.Errorf("poll request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var out struct {
		Data *struct {
			Status string         `json:"status"`
			Token  string         `json:"token"`
			User   map[string]any `json:"user"`
			Zai    *struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
			} `json:"zai"`
			Bigmodel *struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
			} `json:"bigmodel"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Data == nil {
		return t, fmt.Errorf("poll response parse failed: %s", firstN(string(raw), 200))
	}

	d := out.Data
	switch d.Status {
	case "failed", "expired":
		return t, fmt.Errorf("zcode flow %s", d.Status)
	case "ready":
		// fall through
	default:
		// pending — return empty tokens, caller treats empty access as pending
		return t, nil
	}

	jwt := strings.TrimSpace(d.Token)
	if jwt == "" {
		return t, fmt.Errorf("zcode: ready but no plan JWT in response")
	}

	var refreshToken string
	if d.Zai != nil {
		refreshToken = d.Zai.RefreshToken
	} else if d.Bigmodel != nil {
		refreshToken = d.Bigmodel.RefreshToken
	}

	var email, accountUUID string
	if d.User != nil {
		email, _ = d.User["email"].(string)
		accountUUID, _ = d.User["user_id"].(string)
	}

	// The plan lane fingerprints the caller, so the identity has to survive the
	// login: a device id that changes per request (or a session seed shared by
	// every account) is what the gateway answers with 3012. The standalone
	// bridge seeds both per account in its store; carry them on the connection.
	deviceID := zcodeUUID()
	sessionSeed := zcodeUUID()
	t.extra = map[string]any{
		"deviceId":    deviceID,
		"sessionSeed": sessionSeed,
	}
	if accountUUID != "" {
		t.extra["accountUUID"] = accountUUID
	}

	// access = plan JWT (executor reads this as Bearer token)
	t.access = jwt
	t.refresh = refreshToken
	t.email = email
	// no expiresIn: the plan JWT carries no exp claim; a revoked
	// token_version is what ends its life, and that surfaces as a 401.
	return t, nil
}

func zcodeExistingIdentity(ctx context.Context, db *sql.DB, email string) (string, map[string]any) {
	email = strings.TrimSpace(email)
	if db == nil || email == "" {
		return "", nil
	}
	// isActive is BOOLEAN on PostgreSQL: bind the flag rather than the SQLite
	// 1 literal, which has no boolean = integer operator there.
	rows, err := db.QueryContext(ctx,
		"SELECT id, data FROM providerConnections WHERE provider = 'zcode' AND isActive = ? ORDER BY updatedAt DESC",
		true)
	if err != nil {
		return "", nil
	}
	defer func() { _ = rows.Close() }()
	var bestID string
	var bestPSD map[string]any
	for rows.Next() {
		var id, data string
		if rows.Scan(&id, &data) != nil {
			continue
		}
		var parsed struct {
			Email string         `json:"email"`
			PSD   map[string]any `json:"providerSpecificData"`
		}
		if json.Unmarshal([]byte(data), &parsed) != nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(parsed.Email), email) {
			continue
		}
		bestID = id
		bestPSD = parsed.PSD
		break
	}
	if err := rows.Err(); err != nil {
		return "", nil
	}
	return bestID, bestPSD
}
