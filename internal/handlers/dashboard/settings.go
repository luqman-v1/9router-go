package dashboard

import (
	"crypto/subtle"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/config"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/sso"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/resilience"
	"9router/proxy/internal/thinking"
)

// Dashboard client headers, matching the Next dashboard settings/database route.
const (
	cliTokenHeader  = "x-9r-cli-token"
	passwordHeader  = "x-9r-password"
	proxyDefaultURL = "https://google.com/"
	proxyMaxTimeout = 30 * time.Second
	proxyTimeout    = 8 * time.Second
	// defaultInitialPassword mirrors upstream DEFAULT_PASSWORD ("123456"):
	// accepted when no bcrypt hash is stored and INITIAL_PASSWORD is unset.
	defaultInitialPassword = "123456"
)

// protectedSettingKeys may never be written by the dashboard client — matches
// Next's PROTECTED_SETTING_KEYS (the hashed password lives in settings too).
// tokenVersion is the session revocation epoch: a client that could write it
// could resurrect every token a password change revoked, which is the one
// property the epoch exists to guarantee.
var protectedSettingKeys = []string{"password", "tokenVersion", "mitmSudoEncrypted", "ssoLastTestOk"}

// writePlainError answers with Next's flat { error: "message" } shape instead of
// the OpenAI-style envelope, because the dashboard UI reads data.error as text.
func writePlainError(w http.ResponseWriter, status int, message string) {
	handlerutil.WriteJSON(w, status, map[string]any{"error": message})
}

// secretSettingKeys are stripped from responses so credentials never leave the
// server (Next strips password + oidcClientSecret from GET /api/settings).
var secretSettingKeys = []string{"password", "oidcClientSecret", "webhookSecret"}

// HandleGetSettings handles GET /api/settings.
// Reads raw settings data map minus secret keys, mirroring the Next dashboard.
func (h *DashboardHandler) HandleGetSettings(w http.ResponseWriter, r *http.Request) {
	raw, err := h.Repo.GetSettingsRaw()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, sanitizeSettings(raw))
}

// HandleUpdateSettings handles PUT/PATCH /api/settings.
// Password changes are hashed here so the plaintext never reaches storage.
func (h *DashboardHandler) HandleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var updates map[string]any
	if err := json.Unmarshal(body, &updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if updates == nil {
		updates = map[string]any{}
	}

	// A protected key is refused before anything is applied. Rejecting it after
	// the password block (where it used to sit) meant a payload carrying both
	// newPassword and tokenVersion changed the password, revoked every session,
	// and only then answered 400 — a failed request with a lasting effect.
	for _, key := range protectedSettingKeys {
		if _, ok := updates[key]; ok {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "setting "+key+" is read-only")
			return
		}
	}

	// The session lifetime is a closed set the dropdown owns; reject an unknown
	// value before it is stored and later read back as a blank select.
	if raw, ok := updates["sessionTimeout"]; ok {
		value, _ := raw.(string)
		if _, valid := auth.SessionTTLValue(value); !valid {
			handlerutil.WriteJSONError(w, http.StatusBadRequest,
				"sessionTimeout must be one of 15m, 1h, 24h, 7d, never")
			return
		}
	}
	_, sessionTimeoutChanged := updates["sessionTimeout"]

	// Password change carries current/new instead of a direct `password` write.
	if _, wantsPasswordChange := updates["newPassword"]; wantsPasswordChange {
		newPassword, _ := updates["newPassword"].(string)
		currentPassword, _ := updates["currentPassword"].(string)
		delete(updates, "currentPassword")
		delete(updates, "newPassword")
		if newPassword == "" {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "newPassword is required")
			return
		}
		// Read the caller's identity BEFORE the change. The change bumps the
		// epoch, which invalidates the very token this claim set comes from, so
		// reading it afterwards would always come back empty and turn an SSO
		// operator into a "Password user".
		extra := auth.SessionClaims{}
		if claims := auth.SessionClaimSet(r); claims != nil {
			extra = *claims
		}
		if err := h.changeDashboardPassword(currentPassword, newPassword); err != nil {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, err.Error())
			return
		}
		// The change revoked every session, the caller's included: re-issue the
		// cookie so the operator who made the change stays signed in. A save that
		// also changes sessionTimeout stamps the new lifetime immediately.
		ttl := auth.SessionTTL(h.Repo)
		if v, ok := updates["sessionTimeout"].(string); ok {
			ttl = auth.SessionTTLFromSettings(map[string]any{"sessionTimeout": v})
		}
		if token, signErr := auth.SignWith(auth.Secret(), time.Now(), extra, ttl); signErr == nil {
			auth.SetCookie(w, r, token, ttl)
		}
	} else {
		delete(updates, "currentPassword")
		delete(updates, "newPassword")
	}

	if err := validateProviderThinking(updates["providerThinking"]); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	normalizeProviderThinking(updates)

	if err := validateHookSettings(updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := validateNumericSettings(updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Feature Visibility stores sidebar ids, so the payload is normalized here:
	// the sidebar must never receive an id it cannot address (navvisibility.go).
	applyNavVisibilityUpdate(updates)
	// Display currency stores a code plus a rate table, so the payload is
	// normalized here: a cost surface must never read a NaN rate (currency.go).
	applyDisplayCurrencyUpdate(updates)
	// The Codex tier list is ranked against a fixed label set, so it is
	// normalized here: an unknown label would otherwise sit in the stored
	// list forever, ranking nothing and never being cleaned up.
	applyCodexPlanOrderUpdate(updates)

	// Auto-ping schedules are merged against the stored value rather than
	// written through: a client that sends only `connections` would otherwise
	// delete every schedule, and one that sends only `schedules` would wipe
	// every switch. Refused here, before the write, so a bad payload leaves
	// the settings row untouched.
	if err := h.mergeAutoPingSchedules(updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// White-label branding is rendered by the sidebar, so the stored shape is
	// normalized here the same way the sidebar ids are (whitelabel.go).
	applyWhitelabelUpdate(updates)
	// Clearing appLogoUrl removes the uploaded file with it. The previous value
	// is read before the write so the path is known, and the file is removed
	// only after the write succeeds: a failed write must leave the stored logo
	// and its file in agreement, not one pointing at a deleted asset.
	// A blank secret in the payload means "not present here", not "clear
	// it": the SSO form sends oidcClientSecret only when the operator typed
	// a new value, and a client that sends "" must not wipe the stored
	// secret and silently break OIDC (issue #1749). UpdateSettingsRaw merges
	// key by key, so the blank key has to be dropped before the write. The
	// import path guards the same keys the same way (importDatabase).
	// `password` is in secretSettingKeys too, but the protected-key check
	// above already rejects any payload carrying it, so in practice this
	// loop only ever drops a blank oidcClientSecret.
	for _, key := range secretSettingKeys {
		if s, ok := updates[key].(string); ok && strings.TrimSpace(s) == "" {
			delete(updates, key)
		}
	}
	// SSO-only gate (9router-pro v0.5.109-pro.16): an SSO-only mode or any
	// IdP-field change must describe a configuration that passed a
	// connection test, because the write can disable password login and lock
	// the operator out. The gate reads the merged result — the stored value
	// stands in for a field the payload omits (a blank oidcClientSecret was
	// just dropped above), so a save that keeps the stored secret still
	// matches the fingerprint the test recorded.
	if sso.NeedsSSOGate(updates) {
		current, err := h.Repo.GetSettingsRaw()
		if err != nil || current == nil {
			current = map[string]any{}
		}
		merged := make(map[string]any, len(current)+len(updates))
		for key, value := range current {
			merged[key] = value
		}
		for key, value := range updates {
			merged[key] = value
		}
		if err := sso.CheckSSOOnlyGate(merged); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	previousLogo, clearLogo := logoClearedByUpdate(h, updates)
	if err := h.Repo.UpdateSettingsRaw(updates); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if clearLogo {
		removeUploadedLogo(previousLogo)
	}

	// Re-read the lifetime after the write so the operator's own cookie adopts
	// "never" (or a shorter timeout) now, not at the next login. A password
	// change already re-issued above; its epoch bump nulls these claims, so the
	// cookie is not written twice.
	if sessionTimeoutChanged {
		if claims := auth.SessionClaimSet(r); claims != nil {
			ttl := auth.SessionTTL(h.Repo)
			if token, signErr := auth.SignWith(auth.Secret(), time.Now(), *claims, ttl); signErr == nil {
				auth.SetCookie(w, r, token, ttl)
			}
		}
	}

	if h.TokenSaver != nil {
		if s, err := h.Repo.GetSettings(); err == nil && s != nil {
			h.TokenSaver.UpdateFromSettings(s)
		}
	}
	// The stream-recovery switches ride the same settings row (issue #2713):
	// applied live so the next request honours the toggle without a restart.
	if s, err := h.Repo.GetSettings(); err == nil && s != nil {
		resilience.UpdateStreamRecoverySettings(s.StreamRecoveryEnabled, s.StreamLengthContinuationEnabled)
	}
	// The operator price overlay rides the settings row, so a pricing write
	// replaces the layer cost accounting and /v1/models resolve against.
	if s, err := h.Repo.GetSettings(); err == nil && s != nil {
		pricing.SetUserPricingOverrides(s.UserModelPricing)
	}

	updated, err := h.Repo.GetSettingsRaw()
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, sanitizeSettings(updated))
}

// changeDashboardPassword verifies currentPassword against the stored hash (or
// accepts an empty value on first-time set, plus the well-known "123456" the
// way Next's PATCH /api/settings does) and stores a bcrypt hash of the new
// one.
func (h *DashboardHandler) changeDashboardPassword(currentPassword, newPassword string) error {
	raw, err := h.Repo.GetSettingsRaw()
	if err != nil || raw == nil {
		raw = map[string]any{}
	}
	hash, _ := raw["password"].(string)
	if hash != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(currentPassword)); err != nil {
			return errors.New("Invalid current password")
		}
	} else {
		initial := config.LoadConfig().InitialPassword
		if initial == "" {
			initial = defaultInitialPassword
		}
		if currentPassword != "" && currentPassword != initial && currentPassword != defaultInitialPassword {
			return errors.New("Invalid current password")
		}
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	// The epoch rides in the same write as the password: a stored password the
	// tokens still match, with an epoch that says otherwise, is the one state
	// that must never be observable.
	next := auth.SessionTokenVersion(raw) + 1
	if err := h.Repo.UpdateSettingsRaw(map[string]any{
		"password":     string(hashed),
		"tokenVersion": next,
	}); err != nil {
		return err
	}
	auth.SetSessionEpoch(next, auth.PasswordFingerprint(string(hashed)))
	return nil
}

// verifyDashboardPassword mirrors Next's verifyDashboardPassword: a stored
// bcrypt hash wins, otherwise INITIAL_PASSWORD wins, otherwise the well-known
// "123456" default (upstream DEFAULT_PASSWORD) is accepted.
func (h *DashboardHandler) verifyDashboardPassword(password string) bool {
	if password == "" {
		return false
	}
	if raw, err := h.Repo.GetSettingsRaw(); err == nil {
		if hash, _ := raw["password"].(string); hash != "" {
			return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
		}
	}
	initial := config.LoadConfig().InitialPassword
	if initial == "" {
		initial = defaultInitialPassword
	}
	return subtle.ConstantTimeCompare([]byte(initial), []byte(password)) == 1
}

// trustedRequest reports whether the caller is a local CLI client, which the
// Next dashboard trusts without re-prompting for the password. The header
// value is checked against the derived machine token — never trusted by
// presence — so remote callers cannot bypass with an arbitrary value.
func trustedRequest(r *http.Request) bool {
	return auth.ValidCLIToken(r.Header.Get(cliTokenHeader))
}

// exportAuthorized gates the backup download. A dashboard session is enough on
// its own, matching every other dashboard read; the re-typed password header and
// the local CLI token remain valid ways in for a caller that is not carrying a
// session, and an instance with no password set at all has nothing to protect.
func (h *DashboardHandler) exportAuthorized(r *http.Request) bool {
	if trustedRequest(r) {
		return true
	}
	if h.verifyDashboardPassword(r.Header.Get(passwordHeader)) {
		return true
	}
	return auth.SessionValid(r) || !auth.RequireLogin(h.Repo)
}

// sanitizeSettings copies settings and drops secrets, exposing `hasPassword`
// the way the Next dashboard does.
// validateProviderThinking rejects a per-provider reasoning override whose
// mode is outside the allowed vocabulary. The mode reaches reasoning_effort on
// the wire, and a provider answers an unknown effort with a 400 — so a mode
// that cannot be honoured is refused at the boundary instead.
func validateProviderThinking(v any) error {
	if v == nil {
		return nil
	}
	pt, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("providerThinking must be an object")
	}
	for provider, entry := range pt {
		vm, ok := entry.(map[string]any)
		if !ok {
			return fmt.Errorf("providerThinking[%s] must be an object", provider)
		}
		mode, _ := vm["mode"].(string)
		if _, valid := thinking.NormalizeProviderThinkingMode(mode); !valid {
			return fmt.Errorf("providerThinking[%s].mode must be one of %s", provider, strings.Join(thinking.ProviderThinkingModes, ", "))
		}
	}
	return nil
}

// validateHookSettings refuses an operator hook list the runner cannot
// honour (issue #2715). A hook without a URL could only ever fail its dial,
// and a timeout stored as a string would silently read as the default while
// the settings page showed what was typed — so both are refused here, before
// anything is stored.
func validateHookSettings(updates map[string]any) error {
	for _, key := range []string{"preCallHooks", "postCallHooks"} {
		v, ok := updates[key]
		if !ok || v == nil {
			continue
		}
		items, ok := v.([]any)
		if !ok {
			return fmt.Errorf("setting %s must be an array", key)
		}
		for i, item := range items {
			entry, ok := item.(map[string]any)
			if !ok {
				return fmt.Errorf("%s[%d] must be an object", key, i)
			}
			if url, _ := entry["url"].(string); strings.TrimSpace(url) == "" {
				return fmt.Errorf("%s[%d].url is required", key, i)
			}
			switch entry["timeoutMs"].(type) {
			case nil, float64:
			default:
				return fmt.Errorf("%s[%d].timeoutMs must be a number", key, i)
			}
			switch entry["blocking"].(type) {
			case nil, bool:
			default:
				return fmt.Errorf("%s[%d].blocking must be a boolean", key, i)
			}
		}
	}
	return nil
}

// numericSettingKeys are the settings the dashboard writes as numbers.
//
// A value of another type is refused at the boundary: the reader coerces
// anything that is not a positive number to zero, and zero is "no limit" on
// the rate limiter. A quota written as a string would therefore read back as
// unlimited while the rate limiter stays on.
var numericSettingKeys = []string{
	"defaultRpm", "defaultTpm", "defaultConcurrency", "rateWindowSeconds",
	"perIpRpm", "perIpRph", "perIpRpd", "perIpConcurrency",
	"retentionDays", "maxRequestRecords", "usageHistoryRetentionDays",
	"traceTailSampleRate", "traceTailSlowMs",
	"rtkMaxLines", "rtkMaxChars", "headroomTimeoutMs",
	"semanticCacheTTL", "semanticCacheMaxEntries",
	"stickyRoundRobinLimit", "comboStickyRoundRobinLimit",
	"comboMemberAttemptCap",
	// db owns the key name; the validator is the third reader, not a fourth
	// literal.
	db.TotalRequestTimeoutSetting,
}

func validateNumericSettings(updates map[string]any) error {
	for _, key := range numericSettingKeys {
		v, ok := updates[key]
		if !ok || v == nil {
			continue
		}
		switch v.(type) {
		case float64, int, int64:
		default:
			return fmt.Errorf("setting %s must be a number", key)
		}
	}
	return nil
}

// normalizeProviderThinking rewrites the stored modes into the vocabulary the
// enforcement uses, so the dashboard echoes back the mode that is enforced
// rather than the spelling the operator typed.
func normalizeProviderThinking(updates map[string]any) {
	pt, ok := updates["providerThinking"].(map[string]any)
	if !ok {
		return
	}
	for _, entry := range pt {
		vm, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		mode, _ := vm["mode"].(string)
		if normalized, valid := thinking.NormalizeProviderThinkingMode(mode); valid {
			vm["mode"] = normalized
		}
	}
}

// sanitizeSettings copies settings and drops secrets, exposing `hasPassword`
// the way the Next dashboard does.
func sanitizeSettings(raw map[string]any) map[string]any {
	if raw == nil {
		raw = map[string]any{}
	}
	out := make(map[string]any, len(raw)+1)
	for k, v := range raw {
		out[k] = v
	}
	hasPassword := false
	if hash, ok := raw["password"].(string); ok && hash != "" {
		hasPassword = true
	}
	for _, key := range secretSettingKeys {
		delete(out, key)
	}
	// ssoLastTestOk is server-managed: the dashboard neither needs it nor may
	// read it back, so a client cannot learn (or replay) a recorded pass.
	delete(out, sso.SSOLastTestOKKey)
	sanitizeNavVisibility(out)
	sanitizeDisplayCurrency(out)
	sanitizeWhitelabel(out)
	out["hasPassword"] = hasPassword
	return out
}

// stripSecretSettings copies settings and drops every secret key, reusing
// secretSettingKeys so the list stays single-sourced. Unlike sanitizeSettings
// it adds no derived `hasPassword` field: the backup payload is read back by
// importDatabase, so it must carry stored settings only.
func stripSecretSettings(raw map[string]any) map[string]any {
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	for _, key := range secretSettingKeys {
		delete(out, key)
	}
	return out
}

// readSettingsSecrets returns the current value of every secret setting, read
// inside the caller's transaction before the settings row is wiped. Imports
// need it because a backup no longer carries these keys.
func readSettingsSecrets(tx *sql.Tx) (map[string]any, error) {
	var data string
	err := tx.QueryRow(`SELECT data FROM settings WHERE id = 1`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	raw := map[string]any{}
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return nil, err
	}
	secrets := make(map[string]any, len(secretSettingKeys))
	for _, key := range secretSettingKeys {
		if v, ok := raw[key]; ok && v != nil {
			secrets[key] = v
		}
	}
	return secrets, nil
}
