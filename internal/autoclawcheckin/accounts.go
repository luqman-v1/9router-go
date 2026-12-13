package autoclawcheckin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// RepoAccounts builds an account source from the stored provider connections.
// Only OAuth connections qualify: the gateway's AutoClaw login is OAuth-only,
// and the check-in needs its stored access token. Credentials stay in the
// database; only the bearer token and device id are copied into the request.
func RepoAccounts(repo *db.Repo) AccountSource {
	return func(ctx context.Context) ([]Account, error) {
		if repo == nil {
			return nil, nil
		}
		conns, err := repo.GetProviderConnections("autoclaw", true)
		if err != nil {
			return nil, fmt.Errorf("autoclawcheckin: list autoclaw: %w", err)
		}
		var out []Account
		for _, conn := range conns {
			if conn.AuthType != "oauth" {
				continue
			}
			a := AccountFromConnection("autoclaw", conn)
			if a.Token != "" && a.ID != "" {
				out = append(out, a)
			}
		}
		return out, nil
	}
}

// AccountFromConnection builds a check-in account from one stored connection.
// The device id prefers providerSpecificData (what the OAuth refresh reads)
// and falls back to the middle part of the refresh_token|device_id|app_key
// credential, mirroring the usage dispatch.
func AccountFromConnection(provider string, conn *models.ProviderConnection) Account {
	a := Account{Provider: provider, ID: conn.ID, Name: connectionName(conn)}
	var data map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		return a
	}
	a.Token, _ = data["accessToken"].(string)
	a.Token = strings.TrimSpace(a.Token)
	apiKey, _ := data["apiKey"].(string)
	parts := strings.SplitN(strings.TrimSpace(apiKey), "|", 3)
	if len(parts) > 1 {
		a.DeviceID = strings.TrimSpace(parts[1])
	}
	if len(parts) > 2 {
		a.AppKey = strings.TrimSpace(parts[2])
	}
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		for _, k := range []string{"deviceId", "device_id"} {
			if v, ok := psd[k].(string); ok && strings.TrimSpace(v) != "" {
				a.DeviceID = strings.TrimSpace(v)
				break
			}
		}
	}
	return a
}

func connectionName(conn *models.ProviderConnection) string {
	if conn.Name != nil && strings.TrimSpace(*conn.Name) != "" {
		return strings.TrimSpace(*conn.Name)
	}
	if conn.Email != nil && strings.TrimSpace(*conn.Email) != "" {
		return strings.TrimSpace(*conn.Email)
	}
	return conn.ID
}

// ConfigFromRepo reads the autoclawCheckin setting without caching it, so a
// dashboard toggle takes effect on the next tick.
func ConfigFromRepo(repo *db.Repo) func() Config {
	return func() Config {
		if repo == nil {
			return Config{}
		}
		raw, err := repo.GetSettingsRaw()
		if err != nil {
			return Config{}
		}
		enabled, _ := raw["autoclawCheckin"].(bool)
		return Config{Enabled: enabled}
	}
}
