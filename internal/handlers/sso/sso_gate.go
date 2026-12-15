package sso

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/db"
)

// SSOLastTestOKKey is the settings key that records the last configuration
// each SSO test endpoint proved. It is server-managed: the dashboard client
// can neither write it (protectedSettingKeys) nor read it back (the settings
// responses strip it), so a test pass cannot be forged through the API.
const SSOLastTestOKKey = "ssoLastTestOk"

// defaultSAMLIssuer is the SP entity ID the SAML test endpoint answers with
// when the operator left samlIssuer blank. The fingerprint uses the resolved
// value, so the test endpoint and the gate always hash the same bytes.
const defaultSAMLIssuer = "urn:9router:sp"

// isSSOOnlyMode reports whether an authMode rejects password login. Those
// are the modes where a broken IdP configuration locks the operator out,
// so the gate applies; "password" and an unset mode never do.
func isSSOOnlyMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "sso", "saml", "oidc":
		return true
	}
	return false
}

// idpSettingKeys are the fields whose value decides whether SSO login works
// at all. Editing one while the instance is already SSO-only can lock out
// password login exactly like a blind mode switch can, so the gate fires on
// their presence too (9router-pro v0.5.109-pro.16).
var idpSettingKeys = []string{
	"samlEntryPoint", "samlIssuer", "samlCert",
	"oidcIssuerUrl", "oidcClientId", "oidcClientSecret",
	"ssoType",
}

// NeedsSSOGate reports whether a settings payload must pass CheckSSOOnlyGate
// before it is written: the operator switching to an SSO-only mode, or
// editing an IdP field of an instance that is already SSO-only.
func NeedsSSOGate(updates map[string]any) bool {
	if mode, _ := updates["authMode"].(string); isSSOOnlyMode(mode) {
		return true
	}
	for _, key := range idpSettingKeys {
		if _, ok := updates[key]; ok {
			return true
		}
	}
	return false
}

// settingString reads a string setting, tolerating a stored non-string.
func settingString(settings map[string]any, key string) string {
	v, _ := settings[key].(string)
	return v
}

// ssoTypeFor resolves the active SSO flavor from merged settings, the same
// way the login gate does: an explicit ssoType wins, the legacy saml authMode
// implies saml, and everything else reads as oidc.
func ssoTypeFor(merged map[string]any) string {
	if v := strings.ToLower(strings.TrimSpace(settingString(merged, "ssoType"))); v == "saml" || v == "oidc" {
		return v
	}
	if mode := settingString(merged, "authMode"); strings.EqualFold(strings.TrimSpace(mode), "saml") {
		return "saml"
	}
	return "oidc"
}

// requiredSSOFields names the still-blank required fields for the flavor.
func requiredSSOFields(merged map[string]any, ssoType string) []string {
	keys := []string{"oidcIssuerUrl", "oidcClientId", "oidcClientSecret"}
	if ssoType == "saml" {
		keys = []string{"samlEntryPoint", "samlIssuer", "samlCert"}
	}
	var missing []string
	for _, key := range keys {
		if strings.TrimSpace(settingString(merged, key)) == "" {
			missing = append(missing, key)
		}
	}
	return missing
}

// fingerprint is SHA-256 over the normalized field values. The client secret
// itself is never stored — only this hash — so a settings dump cannot replay
// a test pass onto a different configuration.
func fingerprint(parts ...string) string {
	normalized := make([]string, 0, len(parts))
	for _, part := range parts {
		normalized = append(normalized, strings.TrimSpace(part))
	}
	sum := sha256.Sum256([]byte(strings.Join(normalized, "\n")))
	return hex.EncodeToString(sum[:])
}

// fingerprintOIDC hashes the exact OIDC configuration a test proved.
func fingerprintOIDC(issuerURL, clientID, clientSecret string) string {
	return fingerprint("oidc", issuerURL, clientID, clientSecret)
}

// fingerprintSAML hashes the exact SAML configuration a test proved.
func fingerprintSAML(entryPoint, issuer, cert string) string {
	return fingerprint("saml", entryPoint, issuer, cert)
}

// fingerprintForSettings hashes the merged settings for the flavor, using
// the same defaults the test endpoints resolve, so a recorded pass matches
// the configuration the gate is being asked about.
func fingerprintForSettings(merged map[string]any, ssoType string) string {
	if ssoType == "saml" {
		issuer := strings.TrimSpace(settingString(merged, "samlIssuer"))
		if issuer == "" {
			issuer = defaultSAMLIssuer
		}
		return fingerprintSAML(settingString(merged, "samlEntryPoint"), issuer, settingString(merged, "samlCert"))
	}
	return fingerprintOIDC(settingString(merged, "oidcIssuerUrl"), settingString(merged, "oidcClientId"), settingString(merged, "oidcClientSecret"))
}

// recordedFingerprint reads the pass the test endpoints recorded for the
// flavor, or "" when none exists.
func recordedFingerprint(merged map[string]any, ssoType string) string {
	last, _ := merged[SSOLastTestOKKey].(map[string]any)
	entry, _ := last[ssoType].(map[string]any)
	recorded, _ := entry["fingerprint"].(string)
	return recorded
}

// CheckSSOOnlyGate returns an error when the merged settings describe an
// SSO-only instance whose IdP configuration is incomplete or has not passed a
// connection test. It is the gate the Pro dashboard runs on every settings
// save that can reach SSO-only (opt44, extended to IdP-field changes by
// opt46 / 9router-pro v0.5.109-pro.16): a configuration nobody proved working
// must not be allowed to disable password login, because the operator who
// saves it may be locking themselves out.
//
// A merged mode that still allows password login passes by construction,
// which is why gating on IdP-field presence alone is safe.
func CheckSSOOnlyGate(merged map[string]any) error {
	if !isSSOOnlyMode(settingString(merged, "authMode")) {
		return nil
	}
	ssoType := ssoTypeFor(merged)
	if missing := requiredSSOFields(merged, ssoType); len(missing) > 0 {
		return fmt.Errorf("SSO configuration is incomplete (%s). Fill in the missing fields and test the connection first, or keep password login to avoid a lockout", strings.Join(missing, ", "))
	}
	if recorded := recordedFingerprint(merged, ssoType); recorded == "" || recorded != fingerprintForSettings(merged, ssoType) {
		return fmt.Errorf("this SSO configuration has not passed a connection test. Test the connection first, or keep password login to avoid a lockout")
	}
	return nil
}

// recordSSOTestOK stores the fingerprint of a configuration the matching
// test endpoint just proved, next to the previous flavor's pass so enabling
// one flavor does not erase the other's.
func recordSSOTestOK(repo *db.Repo, ssoType, fingerprint string) error {
	raw, err := repo.GetSettingsRaw()
	if err != nil || raw == nil {
		raw = map[string]any{}
	}
	last, _ := raw[SSOLastTestOKKey].(map[string]any)
	if last == nil {
		last = map[string]any{}
	}
	next := make(map[string]any, len(last))
	for key, value := range last {
		next[key] = value
	}
	next[ssoType] = map[string]any{
		"fingerprint": fingerprint,
		"testedAt":    time.Now().UTC().Format(time.RFC3339),
	}
	if err := repo.UpdateSettingsRaw(map[string]any{SSOLastTestOKKey: next}); err != nil {
		return err
	}
	return nil
}
