package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
)

// deviceProviders lists providers supporting the device-code family.
// kimi-coding aliases to kimi (dual-auth merge, like upstream).
var deviceProviders = []string{
	"qoder", "qoder-cn", "qoder-team", "kilocode", "grok-cli", "github", "kiro", "kimi", "kimi-coding",
	"codebuddy-cn", "codebuddy-intl", "muse", "minimax-code", "minimax-code-global", "nous",
	"glm", "zcode", "workbuddy", "opendesign", "opencode-go", "opencode-zen",
}

func deviceSupported(p string) bool {
	for _, v := range deviceProviders {
		if v == p {
			return true
		}
	}
	return false
}

func deviceCanonical(p string) string {
	if p == "kimi-coding" {
		return "kimi"
	}
	return p
}

var awsRegionPattern = regexp.MustCompile(`^[a-z]{2}-[a-z]+-\d{1,2}$`)

// deviceClient is the HTTP client every device-code exchange uses.
//
// It wraps the environment transport in proxy.FallbackTransport for the same
// reason the chat path does (internal/proxy/fallback_transport.go): a sandbox
// or corporate HTTP(S)_PROXY refuses the CONNECT tunnel to provider hosts with
// 403 Forbidden, and Go renders that as `Get "https://…": Forbidden` — a
// transport error, not a status. A bare &http.Client{} has no direct-connection
// retry, so a Qoder login could open the login page and then fail every poll
// with exactly that message, leaving the modal stuck on "waiting".
var deviceClient = &http.Client{
	Transport: proxy.NewFallbackTransport(http.DefaultTransport),
	Timeout:   15 * time.Second,
}

func firstLine(s string, n int) string {
	if i := strings.Index(s, "\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > n {
		s = s[:n]
	}
	return s
}

func strVal(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// HandleDeviceStart begins a device-code flow.
// POST /api/oauth/device/start {"provider","region?","startUrl?","authMethod?"}
func (h *OAuthHandler) HandleDeviceStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider   string `json:"provider"`
		Region     string `json:"region"`
		StartURL   string `json:"startUrl"`
		AuthMethod string `json:"authMethod"`
	}
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	provider := deviceCanonical(body.Provider)
	if !deviceSupported(body.Provider) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "unsupported provider for device flow")
		return
	}
	out, err := deviceStart(r.Context(), provider, body.Region, body.StartURL, body.AuthMethod)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	out["provider"] = body.Provider
	handlerutil.WriteJSON(w, http.StatusOK, out)
}

func deviceStart(ctx context.Context, provider, region, startURL, authMethod string) (map[string]any, error) {
	switch provider {
	case "qoder", "qoder-cn", "qoder-team":
		return qoderStart(ctx, provider)
	case "kilocode":
		return kilocodeStart(ctx)
	case "grok-cli":
		return grokcliStart(ctx)
	case "github":
		return githubStart(ctx)
	case "kiro":
		return kiroStart(ctx, region, startURL, authMethod)
	case "kimi":
		return kimiStart(ctx)
	case "codebuddy-cn", "codebuddy-intl":
		return codebuddyStart(ctx, provider)
	case "workbuddy":
		return workbuddyStart(ctx)
	case "muse":
		return museStart(ctx)
	case "minimax-code", "minimax-code-global":
		return minimaxCodeStart(ctx, provider)
	case "nous":
		return nousStart(ctx)
	case "glm":
		return glmStart(ctx)
	case "zcode":
		return zcodeStartContext(ctx, provider)
	case "opendesign":
		return openDesignStart(ctx)
	case "opencode-go", "opencode-zen":
		return opencodeConsoleStart(ctx)
	default:
		return nil, fmt.Errorf("unsupported provider")
	}
}

// HandleDevicePoll polls once; frontend repeats until authorized.
// POST /api/oauth/device/poll {"provider","device_code","session"?}
func (h *OAuthHandler) HandleDevicePoll(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider   string         `json:"provider"`
		DeviceCode string         `json:"device_code"`
		Devicecode string         `json:"deviceCode"`
		Session    map[string]any `json:"session"`
	}
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	if !deviceSupported(body.Provider) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "unsupported provider for device flow")
		return
	}
	code := body.DeviceCode
	if code == "" {
		code = body.Devicecode
	}
	if code == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing device_code")
		return
	}
	if body.Session == nil {
		body.Session = map[string]any{}
	}
	tokens, status, errMsg := devicePoll(r.Context(), deviceCanonical(body.Provider), code, body.Session)
	if errMsg != "" {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": status, "error": errMsg, "provider": body.Provider})
		return
	}
	if status != "authorized" || strings.TrimSpace(tokens.access) == "" {
		resp := map[string]any{"status": "pending", "provider": body.Provider}
		if tokens.interval > 0 {
			resp["interval"] = tokens.interval
		}
		handlerutil.WriteJSON(w, http.StatusOK, resp)
		return
	}
	conn := h.saveDeviceConnection(r.Context(), deviceCanonical(body.Provider), tokens)
	// Fill the live model catalog while the fresh credential is in hand, so
	// the first chat request after login resolves from a warm snapshot.
	refreshQoderCatalogAfterDeviceLogin(r.Context(), deviceCanonical(body.Provider), tokens)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "authorized", "id": conn.id, "connectionId": conn.id,
		"provider": body.Provider, "name": conn.name, "email": conn.email,
	})
}

type deviceTokens struct {
	access, refresh, email, name string
	expiresIn                    int
	interval                     int
	extra                        map[string]any
}

func devicePoll(ctx context.Context, provider, code string, session map[string]any) (deviceTokens, string, string) {
	var t deviceTokens
	var err error
	switch provider {
	case "qoder", "qoder-cn", "qoder-team":
		t, err = qoderPoll(ctx, provider, session, code)
	case "kilocode":
		t, err = kilocodePoll(ctx, code)
	case "grok-cli":
		t, err = grokcliPoll(ctx, code)
	case "github":
		t, err = githubPoll(ctx, code)
	case "kiro":
		t, err = kiroPoll(ctx, session, code)
	case "kimi":
		t, err = kimiPoll(ctx, session, code)
	case "codebuddy-cn", "codebuddy-intl":
		t, err = codebuddyPoll(ctx, provider, code)
	case "workbuddy":
		t, err = workbuddyPoll(ctx, code)
	case "muse":
		t, err = musePoll(ctx, code)
	case "minimax-code", "minimax-code-global":
		t, err = minimaxCodePoll(ctx, provider, code, session)
	case "nous":
		t, err = nousPoll(ctx, code)
	case "glm":
		t, err = glmPoll(ctx, session, code)
	case "zcode":
		t, err = zcodePollContext(ctx, provider, code, session)
	case "opendesign":
		t, err = openDesignPoll(ctx, session, code)
	case "opencode-go", "opencode-zen":
		t, err = opencodeConsolePoll(ctx, code)
	default:
		return t, "error", "unsupported provider"
	}
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "authorization_pending") || strings.Contains(msg, "slow_down") || strings.Contains(msg, "pending") {
			return t, "pending", ""
		}
		return t, "error", msg
	}
	if t.access == "" {
		return t, "pending", ""
	}
	return t, "authorized", ""
}

type savedConn struct{ id, name, email string }

func (h *OAuthHandler) saveDeviceConnection(ctx context.Context, provider string, t deviceTokens) savedConn {
	if strings.TrimSpace(t.access) == "" {
		return savedConn{}
	}
	// A PAT login never passes through qoderPoll, so the Teams organization
	// suffix is applied here too — the row must not collide with the personal
	// qoder-cn account either way.
	applyQoderTeamIdentity(provider, &t)
	email := t.email
	if email == "" {
		email = extractEmailFromJWT(t.access)
	}
	name := connectionDisplayName(provider, t.name, email, map[string]string{
		"qoder": "Qoder", "qoder-cn": "Qoder CN", "qoder-team": "Qoder Teams", "kilocode": "KiloCode", "grok-cli": "Grok CLI",
		"github": "GitHub", "kiro": "Kiro", "kimi": "Kimi", "muse": "Muse",
		"codebuddy-cn": "CodeBuddy", "codebuddy-intl": "CodeBuddy", "workbuddy": "WorkBuddy",
		"zcode":      "ZCode",
		"opendesign": "OpenDesign",
		"nous":       "Nous Research", "glm": "Zai GLM Coding",
		"opencode-go": "OpenCode Go", "opencode-zen": "OpenCode Zen",
	}[provider])
	id := provider + "-" + shortHash(t.access)
	dataMap := map[string]any{"apiKey": t.access, "accessToken": t.access}
	if t.refresh != "" {
		dataMap["refreshToken"] = t.refresh
	}
	if email != "" {
		dataMap["email"] = email
	}
	psd := map[string]any{"authMethod": "device"}
	for k, v := range t.extra {
		psd[k] = v
	}
	if ak, ok := t.extra["apiKey"].(string); ok && ak != "" {
		dataMap["apiKey"] = ak
	}
	delete(psd, "apiKey")
	// A re-login mints a new plan JWT, so hashing the credential would create a
	// second active row for the same z.ai account — and the new token bumps
	// token_version, killing the old row that rotation would still dial. Anchor
	// the connection on the account instead and keep the identity the gateway
	// already knows: a device that changes on every re-login is exactly what the
	// identity gate flags.
	if provider == "zcode" && h.Repo != nil && h.Repo.RawDB() != nil {
		if prevID, prevPSD := zcodeExistingIdentity(ctx, h.Repo.RawDB(), email); prevID != "" {
			id = prevID
			for _, key := range []string{"deviceId", "sessionSeed", "accountUUID"} {
				if v, ok := prevPSD[key].(string); ok && v != "" {
					psd[key] = v
				}
			}
		}
	}
	dataMap["providerSpecificData"] = psd
	if t.expiresIn > 0 {
		dataMap["expiresAt"] = time.Now().Add(time.Duration(t.expiresIn) * time.Second).UTC().Format(time.RFC3339)
	} else {
		// Upstream persists expiresAt=null when the token endpoint omits
		// expiry; keep the same shape so readers can tell "unknown" apart
		// from a stale timestamp.
		dataMap["expiresAt"] = nil
	}
	if h.Repo != nil {
		if provider == "muse" {
			now := currentTimestamp()
			// isActive is BOOLEAN on PostgreSQL, so the flags ride as bound
			// bools rather than the SQLite 0/1 literals (SQLSTATE 42804/42883
			// on PG otherwise).
			_, _ = h.Repo.RawDB().Exec(
				"UPDATE providerConnections SET isActive = ?, updatedAt = ? WHERE provider = ? AND id != ? AND isActive = ?",
				false, now, provider, id, true)
		}
		raw, _ := json.Marshal(dataMap)
		existing, _ := h.Repo.GetProviderConnectionByID(id)
		if existing != nil {
			_ = h.Repo.ReplaceProviderConnectionPayload(ctx, id, name, string(raw))
		} else {
			priority := h.Repo.ResolveDefaultPriority(ctx, provider)
			_ = h.Repo.CreateProviderConnectionFull(ctx, id, provider, "oauth", name, &priority, string(raw))
		}
	}
	return savedConn{id, name, email}
}
