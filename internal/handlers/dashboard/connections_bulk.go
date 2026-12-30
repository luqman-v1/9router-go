package dashboard

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

const maxBulkConnections = 100

// Only the fields emitted by the bulk API-key planner are accepted. In
// particular this is not an edit, an arbitrary data import, or a key check.
type bulkConnection struct {
	Provider             string `json:"provider"`
	AuthType             string `json:"authType"`
	Name                 string `json:"name"`
	APIKey               string `json:"apiKey"`
	Priority             *int   `json:"priority"`
	TestStatus           string `json:"testStatus"`
	IgnoreRateLimit      bool   `json:"ignoreRateLimit"`
	ProviderSpecificData *struct {
		AccountID string `json:"accountId"`
	} `json:"providerSpecificData"`
}

type bulkResult struct {
	Success bool   `json:"success"`
	ID      string `json:"id,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (h *DashboardHandler) HandleBulkCreateConnections(w http.ResponseWriter, r *http.Request) {
	defer func() { _ = r.Body.Close() }()
	var input struct {
		Connections []jsontext.Value `json:"connections"`
	}
	limited := http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(limited)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		handlerutil.WriteJSONError(w, http.StatusRequestEntityTooLarge, "connection batch too large")
		return
	}
	if err != nil || json.Unmarshal(body, &input, json.RejectUnknownMembers(true)) != nil || len(input.Connections) == 0 || len(input.Connections) > maxBulkConnections {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "expected 1 to 100 connections")
		return
	}
	results := make([]bulkResult, len(input.Connections))
	entries := make([]bulkConnection, len(results))
	requested := make(map[string]bool)
	for i, raw := range input.Connections {
		entry := &entries[i]
		if err := json.Unmarshal(raw, entry, json.RejectUnknownMembers(true)); err != nil || !entry.valid() {
			results[i].Error = "Invalid API key connection"
			continue
		}
		requested[entry.Provider] = true
	}
	if len(requested) > 0 {
		for alias, canonical := range providers.ProviderAliasMap {
			if requested[canonical] {
				requested[alias] = true
			}
		}
		err = h.Repo.WithConnectionImport(r.Context(), func(batch *db.ConnectionImport) error {
			return insertBulkConnections(r.Context(), batch, slices.Collect(maps.Keys(requested)), entries, results)
		})
		if err != nil {
			for i, result := range results {
				if result.Error == "" {
					results[i] = bulkResult{Error: "Failed to save connection"}
				}
			}
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
}

// Providers whose add form collects more than a name and a key. Their rows
// would lose that data here, so they stay on the single-create route.
var bulkFormProviders = map[string]bool{"azure": true, "opendesign": true, "ollama-local": true, "mistral": true}

func (entry bulkConnection) valid() bool {
	meta := providers.ProviderRegistry[entry.Provider]
	if (entry.AuthType != "" && entry.AuthType != "apikey") || meta.AuthType != "apikey" || meta.Category == providers.CategoryWebCookie ||
		meta.Hidden || meta.NoAuth || len(meta.AuthModes) > 0 || len(meta.Regions) > 0 || meta.CredentialForm != "" || meta.APIKeyOptionalWith != "" || bulkFormProviders[entry.Provider] {
		return false
	}
	if (entry.TestStatus != "" && entry.TestStatus != "unknown") || strings.TrimSpace(entry.Name) == "" || strings.TrimSpace(entry.APIKey) == "" {
		return false
	}
	if entry.Provider == "cloudflare-ai" {
		return entry.ProviderSpecificData != nil && strings.TrimSpace(entry.ProviderSpecificData.AccountID) != ""
	}
	return entry.ProviderSpecificData == nil
}

type bulkMatch struct {
	provider, kind, account, value string
}

func bulkMatches(provider, authType, name string, data map[string]any) [3]bulkMatch {
	canonical := providers.ResolveAlias(provider)
	var matches [3]bulkMatch
	if authType == "apikey" {
		matches[0] = bulkMatch{provider: canonical, kind: "name", value: strings.ToLower(name)}
	}
	var account string
	if canonical == "cloudflare-ai" {
		psd, _ := data["providerSpecificData"].(map[string]any)
		account, _ = psd["accountId"].(string)
		account = strings.TrimSpace(account)
	}
	if key, _ := data["apiKey"].(string); key != "" {
		matches[1] = bulkMatch{provider: canonical, kind: "apiKey", account: account, value: key}
	}
	if identity := IdentityOf(provider, data); identity.Kind != "" {
		matches[2] = bulkMatch{provider: canonical, kind: identity.Kind, account: account, value: identity.Value}
	}
	return matches
}

func insertBulkConnections(ctx context.Context, batch *db.ConnectionImport, providerIDs []string, entries []bulkConnection, results []bulkResult) error {
	seen := make(map[bulkMatch]bool)
	maxPriority := make(map[string]int)
	record := func(provider, authType, name string, priority int, data map[string]any) {
		maxPriority[provider] = max(priority, maxPriority[provider])
		for _, match := range bulkMatches(provider, authType, name, data) {
			if match.value != "" {
				seen[match] = true
			}
		}
	}
	if err := batch.Existing(ctx, providerIDs, record); err != nil {
		return err
	}
	for i, entry := range entries {
		if results[i].Error != "" {
			continue
		}
		data := map[string]any{"apiKey": entry.APIKey, "testStatus": "unknown"}
		if entry.IgnoreRateLimit {
			data["ignoreRateLimit"] = true
		}
		if psd := entry.ProviderSpecificData; psd != nil {
			data["providerSpecificData"] = map[string]any{"accountId": strings.TrimSpace(psd.AccountID)}
		}
		matches := bulkMatches(entry.Provider, "apikey", entry.Name, data)
		if seen[matches[0]] || seen[matches[1]] || seen[matches[2]] {
			results[i].Error = "Connection already exists"
			continue
		}
		priority := maxPriority[entry.Provider] + 1
		if entry.Priority != nil {
			priority = *entry.Priority
		}
		id := uuid.NewString()
		encoded, err := json.Marshal(data)
		if err != nil || batch.InsertAPIKey(ctx, id, entry.Provider, entry.Name, priority, string(encoded)) != nil {
			results[i].Error = "Failed to save connection"
			continue
		}
		record(entry.Provider, "apikey", entry.Name, priority, data)
		results[i] = bulkResult{ID: id, Success: true}
	}
	return nil
}
