// Package codexplan resolves the ChatGPT plan tier a Codex connection is
// seated on, for both the request path and the dashboard.
//
// The tier is stored twice: `providerSpecificData.chatgptPlanType` is written
// at OAuth/import time (and refreshed from live usage by the dashboard's plan
// sync), while the access token itself carries a `chatgpt_plan_type` claim.
// The stored value goes stale the moment an account changes tier, so the claim
// wins and the stored value is the fallback.
//
// This package is the single resolver. It used to live as a package-private
// helper in internal/handlers/media (image generation only); chat rotation
// needs the same answer, so the resolver moved here and both callers read it.
//
// It deliberately depends on nothing but the standard library: internal/db
// parses the settings row and needs IsRankableTier, and internal/db cannot
// import a package that reaches back into it. Callers pass the two fields the
// resolver reads (the credential and the stored providerSpecificData) instead
// of a connection struct.
package codexplan

import (
	"encoding/base64"
	"strings"

	json "encoding/json/v2"
)

// authClaimKey is the namespaced claim block OpenAI puts the ChatGPT account
// metadata in. The claims live there rather than at the JWT root; root-level
// account_id/plan_type are kept as the legacy fallback by the OAuth importer.
const authClaimKey = "https://api.openai.com/auth"

// StoredKey is the providerSpecificData field the dashboard's plan sync writes.
const StoredKey = "chatgptPlanType"

// KnownTiers is the closed set of tiers a live usage read may write. It matches
// validCodexPlans in the dashboard's plan sync: a tier outside it is never
// written onto a connection.
var KnownTiers = []string{"free", "plus", "pro", "team", "enterprise", "edu"}

// IsKnownTier reports whether label is one of KnownTiers, case-insensitively.
func IsKnownTier(label string) bool {
	label = strings.ToLower(strings.TrimSpace(label))
	for _, t := range KnownTiers {
		if t == label {
			return true
		}
	}
	return false
}

// IsRankableTier reports whether the operator may list label in the plan order.
// It is KnownTiers plus "go", which is stored-data-only: a real plan some
// accounts carry, never inferred from a model id, quota window or token count.
func IsRankableTier(label string) bool {
	return IsKnownTier(label) || strings.EqualFold(strings.TrimSpace(label), "go")
}

// Type resolves the ChatGPT plan for a connection at request time: token
// claims first (the stored chatgptPlanType is only written at OAuth or import
// time and goes stale on plan changes), then the stored value. Mirrors
// upstream resolveChatgptPlanType minus the id_token leg, which no Go
// connection record carries.
//
// An empty result means the plan is unknown, which every caller treats as
// "unranked", never as a tier.
func Type(credential string, psd map[string]any) string {
	if plan := claim(credential, "chatgpt_plan_type"); plan != "" {
		return plan
	}
	if plan, ok := psd[StoredKey].(string); ok {
		return strings.TrimSpace(plan)
	}
	return ""
}

// AccountID resolves the ChatGPT workspace id the connection is bound to, the
// same claim-first rule Type uses. A token minted for another workspace must
// not be allowed to place a connection, so ordering compares this against the
// id the row was created with.
func AccountID(credential string, psd map[string]any) string {
	if id := claim(credential, "chatgpt_account_id"); id != "" {
		return id
	}
	for _, key := range []string{"chatgptAccountId", "chatgpt_account_id"} {
		if id, ok := psd[key].(string); ok {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// claim reads one string field out of the token's namespaced auth block.
// Signature verification is the token endpoint's job; these claims are routing
// metadata read off TLS-delivered tokens, never an authorization check.
func claim(credential, key string) string {
	auth := AuthClaims(credential)
	if auth == nil {
		return ""
	}
	v, _ := auth[key].(string)
	return strings.TrimSpace(v)
}

// AuthClaims base64url-decodes a Codex token's JWT payload and returns the
// namespaced ChatGPT auth claim block (empty map when the token carries none).
func AuthClaims(credential string) map[string]any {
	parts := strings.Split(strings.TrimSpace(credential), ".")
	if len(parts) < 2 || parts[1] == "" {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	claims := map[string]any{}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil
	}
	auth, _ := claims[authClaimKey].(map[string]any)
	if auth == nil {
		return map[string]any{}
	}
	return auth
}
