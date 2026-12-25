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

const defaultSAMLIssuer = "urn:9router:sp"

func isSSOOnlyMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "sso", "saml", "oidc":
		return true
	}
	return false
}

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

func settingString(settings map[string]any, key string) string {
	v, _ := settings[key].(string)
	return v
}

func ssoTypeFor(merged map[string]any) string {
	if v := strings.ToLower(strings.TrimSpace(settingString(merged, "ssoType"))); v == "saml" || v == "oidc" {
		return v
	}
	if mode := settingString(merged, "authMode"); strings.EqualFold(strings.TrimSpace(mode), "saml") {
		return "saml"
	}
	return "oidc"
}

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

func fingerprint(parts ...string) string {
	normalized := make([]string, 0, len(parts))
	for _, part := range parts {
		normalized = append(normalized, strings.TrimSpace(part))
	}
	sum := sha256.Sum256([]byte(strings.Join(normalized, "\n")))
	return hex.EncodeToString(sum[:])
}

func fingerprintOIDC(issuerURL, clientID, clientSecret string) string {
	return fingerprint("oidc", issuerURL, clientID, clientSecret)
}

func fingerprintSAML(entryPoint, issuer, cert string) string {
	return fingerprint("saml", entryPoint, issuer, cert)
}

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
