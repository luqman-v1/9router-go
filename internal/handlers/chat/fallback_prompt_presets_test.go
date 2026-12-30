package chat

import (
	"context"
	json "encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

func TestApplyTokenSavers_CustomPromptPresets(t *testing.T) {
	pairs := []db.SystemPromptPair{{User: "EX USER", Assistant: "EX ASSISTANT"}}
	tests := []struct {
		name  string
		pairs []db.SystemPromptPair
		want  []string
	}{
		{
			name:  "preset pairs lead the conversation",
			pairs: pairs,
			want:  []string{"system", "user", "assistant", "user"},
		},
		{
			name:  "preset without pairs keeps the legacy shape",
			pairs: nil,
			want:  []string{"system", "user"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, cleanup := setupHandlerForForward(t)
			defer cleanup()
			h.TokenSaver.UpdateFromSettings(&db.SettingsData{
				SystemPromptEnabled: true,
				SystemPromptPrefix:  "SYS",
				SystemPromptPresets: &db.SystemPromptPresetConfig{
					Active:  "Default",
					Presets: []db.SystemPromptPreset{{Name: "Default", System: "SYS", Pairs: tt.pairs}},
				},
			})
			body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
			got, _, _, _, _ := h.applyTokenSavers(context.Background(), body, false, "", "", "")
			if roles := laneRoles(t, got); !slices.Equal(roles, tt.want) {
				t.Errorf("lane roles = %v, want %v\ngot body: %s", roles, tt.want, got)
			}
			if tt.pairs == nil {
				if strings.Contains(string(got), "EX USER") {
					t.Errorf("a preset without pairs must not prepend example turns\ngot body: %s", got)
				}
				return
			}
			s := string(got)
			if i, j := strings.Index(s, "EX USER"), strings.Index(s, `"hi"`); i < 0 || i > j {
				t.Errorf("example turns must lead the original messages\ngot body: %s", got)
			}
		})
	}
}

func laneRoles(t *testing.T, body []byte) []string {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	arr, _ := req["messages"].([]any)
	var roles []string
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		roles = append(roles, role)
	}
	return roles
}
