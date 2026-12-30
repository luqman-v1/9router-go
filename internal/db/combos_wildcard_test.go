package db

import (
	"context"
	"testing"
)

// TestSplitWildcardMember pins the member spellings that count as routing
// wildcards and the near-misses that stay literal entries.
func TestSplitWildcardMember(t *testing.T) {
	cases := []struct {
		entry        string
		wantProvider string
		wantWildcard bool
	}{
		{entry: "*", wantProvider: "", wantWildcard: true},
		{entry: " * ", wantProvider: "", wantWildcard: true},
		{entry: "zai/*", wantProvider: "zai", wantWildcard: true},
		{entry: " zai/* ", wantProvider: "zai", wantWildcard: true},
		{entry: "zai/glm-9", wantWildcard: false},
		{entry: "zai/", wantWildcard: false},
		{entry: "a/b/*", wantWildcard: false},
		{entry: "", wantWildcard: false},
	}
	for _, tc := range cases {
		provider, wildcard := SplitWildcardMember(tc.entry)
		if wildcard != tc.wantWildcard || provider != tc.wantProvider {
			t.Fatalf("SplitWildcardMember(%q) = (%q, %v), want (%q, %v)", tc.entry, provider, wildcard, tc.wantProvider, tc.wantWildcard)
		}
	}
}

// TestComboWildcardMembers proves the repo read collects the wildcard members
// across combos, dedupes them, and orders provider-scoped entries before the
// bare "*" so the cheaper, more specific scan runs first.
func TestComboWildcardMembers(t *testing.T) {
	sqlDB, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(sqlDB)

	if err := repo.CreateCombo("a", "a", "chat", `["zai/*", "zai/glm-9", "*"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateCombo("b", "b", "chat", `["zai/*", "groq/*"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateCombo("plain", "plain", "chat", `["zai/glm-9"]`, "fallback", ""); err != nil {
		t.Fatal(err)
	}

	members, err := repo.ComboWildcardMembers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"groq/*", "zai/*", "*"}
	if len(members) != len(want) {
		t.Fatalf("ComboWildcardMembers = %v, want %v", members, want)
	}
	for i := range want {
		if members[i] != want[i] {
			t.Fatalf("ComboWildcardMembers = %v, want %v", members, want)
		}
	}
}
