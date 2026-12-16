package db

import "testing"

func TestApplySystemPromptPresets(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantConfig bool
		wantActive string
		wantPrefix string
		wantPairs  int
	}{
		{
			name:       "active preset drives the injected prefix",
			raw:        `{"systemPromptEnabled":true,"systemPromptPresets":{"active":"Default","presets":[{"name":"Default","system":"SYS","pairs":[{"user":"u","assistant":"a"}]}]}}`,
			wantConfig: true, wantActive: "Default", wantPrefix: "SYS", wantPairs: 1,
		},
		{
			name:       "preset with pairs but no system text injects pairs only",
			raw:        `{"systemPromptPresets":{"active":"P","presets":[{"name":"P","system":"","pairs":[{"user":"u","assistant":"a"}]}]}}`,
			wantConfig: true, wantActive: "P", wantPrefix: "", wantPairs: 1,
		},
		{
			name:       "legacy prefix edit lands in the active preset",
			raw:        `{"systemPromptPrefix":"EDITED","systemPromptPresets":{"active":"Default","presets":[{"name":"Default","system":"SYS"}]}}`,
			wantConfig: true, wantActive: "Default", wantPrefix: "EDITED", wantPairs: 0,
		},
		{
			name:       "unknown active name keeps the legacy prefix",
			raw:        `{"systemPromptPrefix":"LEGACY","systemPromptPresets":{"active":"Nope","presets":[{"name":"Other","system":"SYS"}]}}`,
			wantConfig: true, wantActive: "Nope", wantPrefix: "LEGACY", wantPairs: -1,
		},
		{
			name:       "incomplete pair drops the preset",
			raw:        `{"systemPromptPresets":{"active":"Bad","presets":[{"name":"Bad","system":"SYS","pairs":[{"user":"u"}]}]}}`,
			wantConfig: false, wantPrefix: "",
		},
		{
			name:       "no presets key leaves the legacy fields alone",
			raw:        `{"systemPromptPrefix":"LEGACY"}`,
			wantConfig: false, wantPrefix: "LEGACY",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, ok := parseSettings(tt.raw)
			if !ok {
				t.Fatal("parseSettings rejected a readable blob")
			}
			if !tt.wantConfig {
				if s.SystemPromptPresets != nil {
					t.Fatalf("SystemPromptPresets = %+v, want nil", s.SystemPromptPresets)
				}
			} else {
				if s.SystemPromptPresets == nil {
					t.Fatal("SystemPromptPresets = nil, want a config")
				}
				if got := s.SystemPromptPresets.Active; got != tt.wantActive {
					t.Errorf("active = %q, want %q", got, tt.wantActive)
				}
				pairs := -1
				for _, p := range s.SystemPromptPresets.Presets {
					if p.Name == tt.wantActive {
						pairs = len(p.Pairs)
					}
				}
				if pairs != tt.wantPairs {
					t.Errorf("active preset pairs = %d, want %d", pairs, tt.wantPairs)
				}
			}
			if got := s.SystemPromptPrefix; got != tt.wantPrefix {
				t.Errorf("SystemPromptPrefix = %q, want %q", got, tt.wantPrefix)
			}
		})
	}
}
