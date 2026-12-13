package chat

import (
	json "encoding/json/v2"
	"slices"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// codexAccountServesModel reports whether a codex connection can serve model.
//
// Upstream skips a codex account whose providerSpecificData.enabledModels is a
// non-empty array that does not contain the requested model
// (src/sse/services/auth.js:86-89). The account is subscribed to a subset of
// the catalog, and the ones it is not are rejected by OpenAI with a 400 — so
// this is the one provider the pin gates, never a model-name guess about any
// other provider (AGENTS.md §3.B).
//
// enabledModels is read from providerSpecificData first and from the
// top-level field second, exactly like the /v1/models build
// (models_list.go buildModelsList), because both writers are in the wild.
// An empty or absent list leaves the account unrestricted, and an absent model
// (model == "") skips the check as upstream does.
func codexAccountServesModel(conn *models.ProviderConnection, model string) bool {
	if conn == nil || conn.Provider != "codex" || model == "" {
		return true
	}
	enabled := parseConnectionModelData(conn).EnabledModels()
	if len(enabled) == 0 {
		return true
	}
	return slices.Contains(enabled, model)
}

// filterConnectionsByEnabledModels drops the codex accounts that cannot serve
// the requested model, keeping every other provider's rows untouched.
func filterConnectionsByEnabledModels(provider string, conns []*models.ProviderConnection, model string) []*models.ProviderConnection {
	if provider != "codex" || model == "" {
		return conns
	}
	kept := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if codexAccountServesModel(c, model) {
			kept = append(kept, c)
		}
	}
	return kept
}

// filterAzureDeploymentPools routes a request for a pooled Azure deployment to
// the connection that owns it (upstream auth.js getProviderCredentials,
// commit 0641ab75): a pool-mode connection is skipped unless its pool contains
// the model, and a legacy fixed-deployment connection is skipped when some
// pool owns the model and its fixed deployment is not the model itself. A
// request for a model no pool declares keeps every connection, so an
// unlisted model still falls through to the legacy deployment.
func filterAzureDeploymentPools(provider string, conns []*models.ProviderConnection, model string) []*models.ProviderConnection {
	if provider != "azure" || model == "" {
		return conns
	}
	psdOf := func(c *models.ProviderConnection) map[string]any {
		if c == nil {
			return nil
		}
		var data shared.ConnectionData
		if c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &data)
		}
		return data.ProviderSpecificData
	}
	poolOwnsModel := false
	for _, c := range conns {
		if slices.Contains(providers.GetAzureDeploymentPool(psdOf(c)), model) {
			poolOwnsModel = true
			break
		}
	}
	if !poolOwnsModel {
		return conns
	}
	kept := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		data := psdOf(c)
		mode, _ := data["deploymentMode"].(string)
		if mode == "pool" {
			if slices.Contains(providers.GetAzureDeploymentPool(data), model) {
				kept = append(kept, c)
			}
			continue
		}
		deployment, _ := data["deployment"].(string)
		if deployment == model {
			kept = append(kept, c)
		}
	}
	return kept
}

// filterExpiredQoderConnections drops qoder/qoder-cn/qoder-team connections
// whose persisted token expiry has passed. Qoder device tokens carry no
// refresh grant, so an expired credential is terminal and must not be selected
// for a request. Rows with no expiry (legacy logins) are kept; every other
// provider is untouched.
func filterExpiredQoderConnections(provider string, conns []*models.ProviderConnection) []*models.ProviderConnection {
	if provider != "qoder" && provider != "qoder-cn" && provider != "qoder-team" {
		return conns
	}
	kept := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(c.Data), &data); err != nil {
			// Unreadable blob: keep the row rather than drop it on a parse error.
			kept = append(kept, c)
			continue
		}
		if oc := providers.ParseOAuthConnection(data); oc != nil && oc.IsExpired() {
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// filterConnectionsForServiceKind keeps only connections whose media capability allows serviceKind.
func filterConnectionsForServiceKind(conns []*models.ProviderConnection, serviceKind string) []*models.ProviderConnection {
	if serviceKind == "" {
		return conns
	}
	out := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if c != nil && c.IsMediaActive(serviceKind) {
			out = append(out, c)
		}
	}
	return out
}

func filterConnectionsForModel(provider string, connections []*models.ProviderConnection, model string, settings *db.SettingsData) []*models.ProviderConnection {
	if settings == nil || settings.ProviderStrategies == nil || model == "" {
		return connections
	}
	strat, ok := settings.ProviderStrategies[provider]
	if !ok || !strat.StrictModelAssignment {
		return connections
	}

	var filtered []*models.ProviderConnection
	for _, c := range connections {
		if c == nil {
			continue
		}
		if extractAssignedModel(c.Data) == model {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

// canonicalLockModel normalizes model names for providers sharing a backend
// quota/capacity pool (such as Antigravity gemini-3.8-flash-low/high -> gemini-3.8-flash-tiered).
func canonicalLockModel(provider, model string) string {
	if model == "" {
		return ""
	}
	if provider == "antigravity" {
		return translator.NormalizeAntigravityModel(model)
	}
	return model
}
