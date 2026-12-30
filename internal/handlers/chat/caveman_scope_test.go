package chat

import (
	"context"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
)

// A model scope that switches Caveman off must beat the global switch, and a
// model scope that switches it on must beat a key scope that switched it off.
func TestApplyTokenSavers_CavemanScoped(t *testing.T) {
	cavemanMark := "terse caveman"
	body := []byte(`{"messages":[{"role":"system","content":"base"},{"role":"user","content":"hi"}]}`)

	settings := func(scopes map[string]db.CavemanScope, global bool) *db.SettingsData {
		return &db.SettingsData{CavemanEnabled: global, CavemanScopes: scopes}
	}
	cfg := func(s *db.SettingsData) *shared.TokenSaverConfig {
		ts := shared.NewTokenSaverConfig(false, s.CavemanEnabled, false)
		ts.UpdateFromSettings(s)
		return ts
	}
	enabled := true
	disabled := false

	cases := []struct {
		name     string
		settings *db.SettingsData
		keyID    string
		model    string
		want     bool
	}{
		{
			name:     "global on, no scopes",
			settings: settings(nil, true),
			want:     true,
		},
		{
			name:     "model scope off beats global on",
			settings: settings(map[string]db.CavemanScope{"gpt-4o": {Enabled: &disabled}}, true),
			model:    "gpt-4o",
			want:     false,
		},
		{
			name:     "key scope off beats global on",
			settings: settings(map[string]db.CavemanScope{"key:k1": {Enabled: &disabled}}, true),
			keyID:    "k1",
			want:     false,
		},
		{
			name:     "model scope on beats key scope off",
			settings: settings(map[string]db.CavemanScope{"key:k1": {Enabled: &disabled}, "gpt-4o": {Enabled: &enabled}}, true),
			keyID:    "k1",
			model:    "gpt-4o",
			want:     true,
		},
		{
			name:     "other model keeps global on",
			settings: settings(map[string]db.CavemanScope{"gpt-4o": {Enabled: &disabled}}, true),
			model:    "gpt-4o-mini",
			want:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, cleanup := setupHandlerForForward(t)
			defer cleanup()
			h.TokenSaver = cfg(tc.settings)

			got, _, _, _, _ := h.applyTokenSavers(context.Background(), body, false, "", tc.model, tc.keyID)
			if has := strings.Contains(string(got), cavemanMark); has != tc.want {
				t.Errorf("caveman prompt injected=%v, want %v (body=%s)", has, tc.want, got)
			}
		})
	}
}
