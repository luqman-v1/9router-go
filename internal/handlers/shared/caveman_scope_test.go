package shared

import (
	"testing"

	"9router/proxy/internal/db"
)

func TestCavemanScopedPrecedence(t *testing.T) {
	s := &db.SettingsData{
		CavemanEnabled: true,
		CavemanLevel:   "full",
		CavemanScopes: map[string]db.CavemanScope{
			"key:abc":  {Enabled: boolPtr(true), Level: "lite"},
			"gpt-4o":   {Enabled: boolPtr(true), Level: "ultra"},
			"claude-*": {Level: "lite"},
		},
	}
	c := NewTokenSaverConfig(false, false, false)
	c.UpdateFromSettings(s)

	// model scope wins over key scope
	if enabled, level := c.CavemanScoped("abc", "gpt-4o"); !enabled || level != "ultra" {
		t.Errorf("model scope should win: got enabled=%v level=%q", enabled, level)
	}
	// key scope wins over global
	if enabled, _ := c.CavemanScoped("abc", "claude-3"); !enabled {
		t.Error("key scope should win over global: expected enabled")
	}
	// global applies when neither scope matches
	if enabled, level := c.CavemanScoped("zzz", "gemini-2.0"); !enabled || level != "full" {
		t.Errorf("global should apply when no scope matches: got enabled=%v level=%q", enabled, level)
	}
	// a wildcard model scope sets only the level, leaving the switch global
	if enabled, level := c.CavemanScoped("zzz", "claude-sonnet-4"); !enabled || level != "lite" {
		t.Errorf("wildcard level: got enabled=%v level=%q", enabled, level)
	}
	// an unset switch in the model scope inherits the key scope's switch
	if enabled, level := c.CavemanScoped("abc", "claude-sonnet-4"); !enabled || level != "lite" {
		t.Errorf("wildcard level with key switch: got enabled=%v level=%q", enabled, level)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestCavemanScopedEmptyMapKeepsGlobal(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	c.SetCaveman(true, "lite")
	if enabled, level := c.CavemanScoped("abc", "gpt-4o"); !enabled || level != "lite" {
		t.Errorf("no scopes: got enabled=%v level=%q", enabled, level)
	}
}
