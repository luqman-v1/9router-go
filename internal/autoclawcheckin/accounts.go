package autoclawcheckin

import (
	"encoding/json"
	"strings"

	"9router/proxy/internal/models"
)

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
