package executor

import (
	"testing"
)

func TestStripCodexUnsupportedPatterns(t *testing.T) {
	unicodePattern := `^(?!__.*__$)[^\p{Cc}\p{Cf}\p{Zl}\p{Zp}]{1,200}$`
	validPattern := `^[a-z][a-z0-9_-]{0,31}$`

	source := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"validField": map[string]any{
				"type":    "string",
				"pattern": validPattern,
			},
			"invalidField": map[string]any{
				"type":    "string",
				"pattern": unicodePattern,
			},
			"nested": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"deepInvalid": map[string]any{
						"type":    "string",
						"pattern": unicodePattern,
					},
				},
			},
		},
	}

	cleaned := StripCodexUnsupportedPatterns(source)

	props := cleaned["properties"].(map[string]any)
	vf := props["validField"].(map[string]any)
	if vf["pattern"] != validPattern {
		t.Errorf("expected valid pattern preserved, got %v", vf["pattern"])
	}

	invf := props["invalidField"].(map[string]any)
	if _, ok := invf["pattern"]; ok {
		t.Errorf("expected invalidField pattern stripped, got %v", invf["pattern"])
	}

	nested := props["nested"].(map[string]any)
	nestedProps := nested["properties"].(map[string]any)
	deepInv := nestedProps["deepInvalid"].(map[string]any)
	if _, ok := deepInv["pattern"]; ok {
		t.Errorf("expected deepInvalid pattern stripped, got %v", deepInv["pattern"])
	}
}

// TestStripCodexUnsupportedPatterns_Lookaround pins the second upstream
// strip: Codex's schema engine rejects lookahead/lookbehind patterns with a
// 400 on every account (decolua/9router@1eca47b4, upstream #6040), while
// escaped literals and character classes that merely contain the syntax stay.
func TestStripCodexUnsupportedPatterns_Lookaround(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		wantGap bool // true = stripped
	}{
		{"lookahead", `^(?=ab)[a-z]+$`, true},
		{"negative lookahead", `^(?!__)[a-z]+$`, true},
		{"lookbehind", `^(?<=a)[a-z]+$`, true},
		{"negative lookbehind", `^(?<!a)[a-z]+$`, true},
		{"escaped literal opener kept", `^\(?=literal$`, false},
		{"character class kept", `^[(?=!<]+$`, false},
		{"plain pattern kept", `^[a-z][a-z0-9_-]{0,31}$`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleaned := StripCodexUnsupportedPatterns(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"f": map[string]any{"type": "string", "pattern": tc.pattern},
				},
			})
			f := cleaned["properties"].(map[string]any)["f"].(map[string]any)
			_, present := f["pattern"]
			if tc.wantGap && present {
				t.Errorf("pattern %q must be stripped, got %v", tc.pattern, f["pattern"])
			}
			if !tc.wantGap && !present {
				t.Errorf("pattern %q must be preserved", tc.pattern)
			}
		})
	}
}
