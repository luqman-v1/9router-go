package oauth

import (
	"encoding/base64"
	"strings"

	json "encoding/json/v2"
)

type codexAccountClaims struct {
	Email     string
	AccountID string
	PlanType  string
}

const codexAuthClaimKey = "https://api.openai.com/auth"

// codexAccountInfo decodes the Codex id_token and extracts the account email,
// ChatGPT account id and plan type.
//
// The account id is not cosmetic: the codex responses endpoint rejects
// requests that do not carry it in the chatgpt-account-id header, so a
// connection stored without it authorizes but cannot complete a single call.
// Ported from upstream extractCodexAccountInfo (src/lib/oauth/providerHelpers.js).
func codexAccountInfo(idToken string) codexAccountClaims {
	payload, ok := decodeJWTClaims(idToken)
	if !ok {
		return codexAccountClaims{}
	}
	auth, _ := payload[codexAuthClaimKey].(map[string]any)
	return codexAccountClaims{
		Email:     stringClaim(payload, "email"),
		AccountID: firstNonEmpty(stringClaim(auth, "chatgpt_account_id"), stringClaim(payload, "account_id")),
		PlanType:  firstNonEmpty(stringClaim(auth, "chatgpt_plan_type"), stringClaim(payload, "plan_type")),
	}
}

func decodeJWTClaims(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 || parts[1] == "" {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, false
	}
	claims := map[string]any{}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, false
	}
	return claims, true
}

func stringClaim(claims map[string]any, key string) string {
	if claims == nil {
		return ""
	}
	v, _ := claims[key].(string)
	return v
}
