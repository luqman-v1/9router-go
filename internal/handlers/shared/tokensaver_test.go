package shared

import (
	"testing"

	"9router/proxy/internal/db"
)

func TestNewTokenSaverConfig(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if c.RTKEnabled() || c.CavemanEnabled() || c.PonytailEnabled() {
		t.Error("expected all false")
	}
	c2 := NewTokenSaverConfig(true, true, true)
	if !c2.RTKEnabled() || !c2.CavemanEnabled() || !c2.PonytailEnabled() {
		t.Error("expected all true")
	}
	c3 := NewTokenSaverConfig(true, false, true)
	if !c3.RTKEnabled() {
		t.Error("expected RTK true")
	}
	if c3.CavemanEnabled() {
		t.Error("expected Caveman false")
	}
	if !c3.PonytailEnabled() {
		t.Error("expected Ponytail true")
	}
}

func TestSetRTK(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if c.RTKEnabled() {
		t.Error("expected initial false")
	}
	c.SetRTK(true)
	if !c.RTKEnabled() {
		t.Error("expected true after SetRTK(true)")
	}
	c.SetRTK(false)
	if c.RTKEnabled() {
		t.Error("expected false after SetRTK(false)")
	}
}

func TestSetCaveman(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	c.SetCaveman(true)
	if !c.CavemanEnabled() {
		t.Error("expected true after SetCaveman(true)")
	}
	c.SetCaveman(false)
	if c.CavemanEnabled() {
		t.Error("expected false after SetCaveman(false)")
	}
}

func TestSetPonytail(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	c.SetPonytail(true)
	if !c.PonytailEnabled() {
		t.Error("expected true after SetPonytail(true)")
	}
	c.SetPonytail(false)
	if c.PonytailEnabled() {
		t.Error("expected false after SetPonytail(false)")
	}
}

func TestSetADHD(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if c.ADHDEnabled() {
		t.Error("expected initial ADHD false")
	}
	if c.ADHDLevel() != "full" {
		t.Errorf("expected default ADHD level 'full', got %s", c.ADHDLevel())
	}
	c.SetADHD(true)
	if !c.ADHDEnabled() {
		t.Error("expected true after SetADHD(true)")
	}
	if c.ADHDLevel() != "full" {
		t.Errorf("expected ADHD level 'full', got %s", c.ADHDLevel())
	}
	c.SetADHD(true, "lite")
	if c.ADHDLevel() != "lite" {
		t.Errorf("expected ADHD level 'lite', got %s", c.ADHDLevel())
	}
	c.SetADHD(false)
	if c.ADHDEnabled() {
		t.Error("expected false after SetADHD(false)")
	}
	// Level remains lite even when disabled
	if c.ADHDLevel() != "lite" {
		t.Errorf("expected ADHD level 'lite', got %s", c.ADHDLevel())
	}
}

func TestSnapshot(t *testing.T) {
	c := NewTokenSaverConfig(true, false, true)
	rtk, caveman, ponytail := c.Snapshot()
	if rtk != true {
		t.Errorf("expected rtk=true, got %v", rtk)
	}
	if caveman != false {
		t.Errorf("expected caveman=false, got %v", caveman)
	}
	if ponytail != true {
		t.Errorf("expected ponytail=true, got %v", ponytail)
	}
}

func TestSetAll(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	c.SetAll(true, true, false)
	rtk, caveman, ponytail := c.Snapshot()
	if rtk != true || caveman != true || ponytail != false {
		t.Errorf("SetAll mismatch: got (%v,%v,%v), want (true,true,false)", rtk, caveman, ponytail)
	}
}

func TestInjectionGuardToggle(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if !c.InjectionGuardEnabled() {
		t.Error("injection guard must be enabled by default")
	}
	c.SetInjectionGuard(false)
	if c.InjectionGuardEnabled() {
		t.Error("expected guard disabled after SetInjectionGuard(false)")
	}
	c.SetInjectionGuard(true)
	if !c.InjectionGuardEnabled() {
		t.Error("expected guard re-enabled after SetInjectionGuard(true)")
	}
}

// TestClaudeCacheTTL_DefaultsTo5m pins the request-path read: an unset or
// unknown value must come back as the 5-minute window, never as an empty marker.
func TestClaudeCacheTTL_DefaultsTo5m(t *testing.T) {
	c := &TokenSaverConfig{}
	if got := c.ClaudeCacheTTL(); got != "5m" {
		t.Errorf("zero config: got %q, want 5m", got)
	}
	c.UpdateFromSettings(&db.SettingsData{ClaudeCacheTTL: "1h"})
	if got := c.ClaudeCacheTTL(); got != "1h" {
		t.Errorf("after 1h: got %q, want 1h", got)
	}
	c.UpdateFromSettings(&db.SettingsData{ClaudeCacheTTL: "bogus"})
	if got := c.ClaudeCacheTTL(); got != "5m" {
		t.Errorf("unknown value: got %q, want 5m", got)
	}
}

// TestDedupToggle pins the default and the settings round-trip: the stage
// rewrites request content, so it must start off and follow the stored row.
func TestDedupToggle(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if c.DedupEnabled() {
		t.Error("tool dedup must default to off")
	}
	c.SetDedup(true)
	if !c.DedupEnabled() {
		t.Error("expected true after SetDedup(true)")
	}
	c.SetDedup(false)
	if c.DedupEnabled() {
		t.Error("expected false after SetDedup(false)")
	}
	c.UpdateFromSettings(&db.SettingsData{ToolDedupEnabled: true})
	if !c.DedupEnabled() {
		t.Error("UpdateFromSettings must read toolDedupEnabled")
	}
	c.UpdateFromSettings(&db.SettingsData{})
	if c.DedupEnabled() {
		t.Error("UpdateFromSettings with the field absent must turn it off")
	}
}

// TestCompactToggle pins the default and the settings round-trip for the
// context-compaction stage. The stage shipped without a switch once; a saver
// with no reachable setting is a saver that never runs.
func TestCompactToggle(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if c.CompactEnabled() {
		t.Error("context compaction must default to off")
	}
	c.SetCompact(true)
	if !c.CompactEnabled() {
		t.Error("expected true after SetCompact(true)")
	}
	c.SetCompact(false)
	if c.CompactEnabled() {
		t.Error("expected false after SetCompact(false)")
	}
	c.UpdateFromSettings(&db.SettingsData{CompactEnabled: true})
	if !c.CompactEnabled() {
		t.Error("UpdateFromSettings must read compactEnabled")
	}
	c.UpdateFromSettings(&db.SettingsData{})
	if c.CompactEnabled() {
		t.Error("UpdateFromSettings with the field absent must turn it off")
	}
}

// TestPromptCacheToggleIndependentOfSemantic pins the reachability fix: the
// exact-match cache has its own switch and no longer rides on the semantic
// one, in either direction.
func TestPromptCacheToggleIndependentOfSemantic(t *testing.T) {
	c := NewTokenSaverConfig(false, false, false)
	if c.PromptCacheEnabled() {
		t.Error("the exact-match cache must default to off")
	}
	c.UpdateFromSettings(&db.SettingsData{PromptCacheEnabled: true})
	if !c.PromptCacheEnabled() {
		t.Error("UpdateFromSettings must read promptCacheEnabled")
	}
	if c.SemanticCacheEnabled() {
		t.Error("arming the exact cache must not arm the semantic one")
	}
	// The reverse direction: semantic on, exact off. UpdateFromSettings is a
	// full-state refresh, the same contract every other flag has — the two
	// are independent columns, not one shared switch.
	c.UpdateFromSettings(&db.SettingsData{SemanticCacheEnabled: true})
	if !c.SemanticCacheEnabled() || c.PromptCacheEnabled() {
		t.Error("the semantic flag must not carry the exact flag with it")
	}
	c.UpdateFromSettings(&db.SettingsData{SemanticCacheEnabled: true, PromptCacheEnabled: true})
	if !c.SemanticCacheEnabled() || !c.PromptCacheEnabled() {
		t.Error("both flags must be settable together")
	}
	c.SetPromptCache(false)
	if c.PromptCacheEnabled() {
		t.Error("expected false after SetPromptCache(false)")
	}
}
