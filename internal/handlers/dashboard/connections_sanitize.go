package dashboard

import (
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// maskConnectionName mirrors upstream maskName: long token-like names are truncated.
func maskConnectionName(name string) string {
	if handlerutil.RuneCount(name) > 16 && longTokenPattern.MatchString(name) {
		return handlerutil.RunePrefix(name, 8) + "***"
	}
	return name
}

// maskConnectionSecret renders a stored credential as a non-reversible hint for
// the edit-connection form (issue #154): enough to confirm *which* key is on
// file, never enough to replay it. Same shape as maskClientKey, which the
// dashboard already uses for client API keys.
//
// The mask keeps the credential's exact length. Collapsing the middle to a
// single ellipsis told the reader two things it had no business knowing: that
// the secret was longer than twelve characters, and roughly how much longer. A
// mask whose length tracks the thing it hides is not a mask — it is a length
// oracle.
func maskConnectionSecret(secret string) string {
	n := handlerutil.RuneCount(secret)
	if n <= 12 {
		return "***"
	}
	const prefix = 6
	const suffix = 4
	return handlerutil.RunePrefix(secret, prefix) +
		strings.Repeat("•", n-prefix-suffix) +
		handlerutil.RuneSuffix(secret, suffix)
}

// connectionSecretHint returns the credential a connection actually
// authenticates with, in the precedence the runtime uses: the OAuth access
// token first (falling back to the mirrored apiKey), then the plain apiKey.
func connectionSecretHint(data map[string]any) string {
	for _, field := range []string{"accessToken", "apiKey"} {
		if v, ok := data[field].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// sanitizeProviderConnection mirrors upstream sanitize(): only safe fields,
// secrets in data JSON never leave the server.
func sanitizeProviderConnection(c *models.ProviderConnection) map[string]any {
	safe := map[string]any{
		"id": c.ID, "provider": c.Provider, "authType": c.AuthType,
		"isActive": c.IsActive, "createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	}
	if c.Name != nil {
		safe["name"] = maskConnectionName(*c.Name)
	}
	if c.Email != nil {
		safe["email"] = *c.Email
	}
	if c.Priority != nil {
		safe["priority"] = *c.Priority
	}
	if strings.TrimSpace(c.Data) == "" {
		return safe
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(c.Data), &data); err != nil || data == nil {
		return safe
	}

	// Issue #154: the edit-connection form needs to show which credential is on
	// file so a blank field can mean "keep the current one". accessToken wins
	// where present, because that is the credential an OAuth connection
	// actually sends and usage_credentials.go falls back only the other way.
	// Only the mask leaves the server — the raw secret stays dropped.
	if secret := connectionSecretHint(data); secret != "" {
		safe["apiKeyMasked"] = maskConnectionSecret(secret)
	}
	for _, f := range []string{
		"displayName", "defaultModel", "testStatus", "lastError", "lastErrorAt",
		"errorCode", "expiresAt", "lastUsedAt", "consecutiveUseCount",
		"globalPriority", "plan", "message",
		// Operational (non-secret) state the dashboard renders: cooldown
		// badges (⏱), quota/rate-limit panels, model assignment. Secret
		// keys (apiKey/accessToken/refreshToken/authToken/...) stay dropped.
		"backoffLevel", "rateLimitedUntil", "rateLimit", "rateLimitsByModel",
		"ignoreRateLimit",
		"freebuffModel", "assignedModel", "freebucks", "allowPrivateNetworking",
	} {
		if v, ok := data[f]; ok && v != nil {
			if f == "lastError" {
				if m, isMap := v.(map[string]any); isMap {
					if msg, ok := m["message"].(string); ok && msg != "" {
						safe[f] = msg
					} else if errText, ok := m["error"].(string); ok && errText != "" {
						safe[f] = errText
					} else if b, err := json.Marshal(m); err == nil {
						safe[f] = string(b)
					} else {
						safe[f] = fmt.Sprintf("%v", v)
					}
					if mdl, ok := m["model"].(string); ok && mdl != "" {
						safe["lastErrorModel"] = mdl
					}
					if src, ok := m["source"].(string); ok && src != "" {
						safe["lastErrorSource"] = src
					}
				} else if s, isStr := v.(string); isStr {
					safe[f] = s
				} else {
					safe[f] = fmt.Sprintf("%v", v)
				}
			} else {
				safe[f] = v
			}
		}
	}
	for k, v := range data {
		if strings.HasPrefix(k, "modelLock_") && v != nil {
			safe[k] = v
		}
	}
	// Credential expiration registry (issue #2679). Where the registry has a
	// tracked date it wins over the data blob's expiresAt: the blob's is the
	// OAuth access token's own short TTL that the refresh loop renews, while
	// the registry date is what the summary alerts on.
	if c.ExpiresAt != nil && *c.ExpiresAt != "" {
		safe["expiresAt"] = *c.ExpiresAt
	}
	if c.ExpiryType != "" {
		safe["expiryType"] = c.ExpiryType
	}
	if c.AlertDays != nil {
		safe["alertDays"] = *c.AlertDays
	}
	if c.LastChecked != nil && *c.LastChecked != "" {
		safe["lastChecked"] = *c.LastChecked
	}
	if c.Note != nil && *c.Note != "" {
		safe["note"] = *c.Note
	}
	safe["expiryStatus"] = db.ConnectionExpiryStatus(c.ExpiresAt, c.AlertDays, time.Now().UTC())
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		out := map[string]any{}
		for _, f := range []string{
			"baseUrl", "azureEndpoint", "deployment", "apiVersion", "accountId",
			// Vertex: which path version the connection targets (v1 or v1beta1).
			// Not secret, and without it the edit form reopens with the
			// version blanked, so the operator cannot tell which is set.
			"vertexApiVersion",
			"region", "projectId", "resourceUrl", "proxyPoolId",
			"connectionProxyEnabled", "connectionProxyUrl", "connectionNoProxy",
			"githubLogin", "githubName", "githubEmail", "githubUserId",
			"username", "firstName", "lastName", "authMethod", "authKind",
			"profileArn", "accessKeyId", "profile",
			"disabledKinds", "mediaEnabled", "isMediaActive",
			// The edit form's per-account model allowlist. Model ids are not
			// secret, and without them the Codex model-scope editor reopens with
			// every box unchecked even though the pin was saved.
			"enabledModels",
			// Codex: the resolved ChatGPT plan the row shows as a badge and
			// the router ranks rotation on. A tier label is not a secret, and
			// without it the row could not say which seat it is.
			"chatgptPlanType",
		} {
			if v, ok := psd[f]; ok && v != nil {
				out[f] = v
			}
		}
		if len(out) > 0 {
			safe["providerSpecificData"] = out
		}
	}
	safe["mediaEnabled"] = models.IsConnectionMediaActive(c.Data)
	safe["isMediaActive"] = models.IsConnectionMediaActive(c.Data)
	// Effective status: the toggle being on is not evidence the account
	// works. Derived from testStatus + live cooldown + stored lastError with
	// the same vocabulary the request path uses, so the dashboard stops
	// counting a credit-exhausted account as connected.
	testStatus, _ := safe["testStatus"].(string)
	lastError, _ := safe["lastError"].(string)
	cooldown := providers.HasActiveCooldown(c.Data)
	effective := providers.EffectiveStatusWithError(c.IsActive, testStatus, cooldown, lastError)
	safe["effectiveStatus"] = effective
	safe["isEffectivelyActive"] = providers.IsEffectivelyActiveWithError(c.IsActive, testStatus, cooldown, lastError)
	safe["statusVariant"] = providers.StatusVariant(c.IsActive, effective)
	return safe
}
