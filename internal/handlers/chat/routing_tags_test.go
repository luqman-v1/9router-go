package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"

	"9router/proxy/internal/models"
)

// Tests for tag-based connection routing (issue #2677, upstream OmniRoute
// src/domain/tagRouter.ts). The end-to-end wire behaviour is pinned in
// routing_tags_handler_test.go, which only names pre-existing symbols and
// therefore also compiles (and fails) on a base tree.

func TestNormalizeRoutingTags(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  []string
	}{
		{"string with spaces and empties", "Eu, cheap,,  ", []string{"eu", "cheap"}},
		{"array drops non-strings", []any{"EU", 5, nil, " eu "}, []string{"eu"}},
		{"array dedupes in first-seen order", []any{"b", "a", "B", "a"}, []string{"b", "a"}},
		{"number is absent", 5.0, nil},
		{"object is absent", map[string]any{"a": 1}, nil},
		{"nil is absent", nil, nil},
		{"array of only non-strings", []any{1, 2}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRoutingTags(tc.value)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("normalizeRoutingTags(%#v) = %#v, want %#v", tc.value, got, tc.want)
			}
		})
	}
}

func TestNormalizeRoutingTagMatchMode(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{"all", "all", "all"},
		{"padded ALL", "  ALL ", "all"},
		{"any", "any", "any"},
		{"unknown word degrades to any", "every", "any"},
		{"number degrades to any", 5.0, "any"},
		{"nil degrades to any", nil, "any"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeRoutingTagMatchMode(tc.value); got != tc.want {
				t.Errorf("normalizeRoutingTagMatchMode(%#v) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func TestResolveRequestRoutingTags(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantTags []string
		wantMode string
	}{
		{"string tags, default mode", `{"metadata":{"tags":"Eu,cheap"}}`, []string{"eu", "cheap"}, "any"},
		{"array tags", `{"metadata":{"tags":["EU","cheap"]}}`, []string{"eu", "cheap"}, "any"},
		{"snake match mode", `{"metadata":{"tags":"eu","tag_match_mode":"all"}}`, []string{"eu"}, "all"},
		{"camel match mode", `{"metadata":{"tags":"eu","tagMatchMode":"ALL"}}`, []string{"eu"}, "all"},
		{"null snake falls back to camel", `{"metadata":{"tags":"eu","tag_match_mode":null,"tagMatchMode":"all"}}`, []string{"eu"}, "all"},
		{"non-string snake does not fall back", `{"metadata":{"tags":"eu","tag_match_mode":5,"tagMatchMode":"all"}}`, []string{"eu"}, "any"},
		{"metadata without tags", `{"metadata":{"user_id":"u1"}}`, nil, "any"},
		{"no metadata", `{"model":"m"}`, nil, "any"},
		{"non-object metadata", `{"metadata":"x"}`, nil, "any"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveRequestRoutingTags([]byte(tc.body))
			if !reflect.DeepEqual(got.tags, tc.wantTags) || got.matchMode != tc.wantMode {
				t.Errorf("resolveRequestRoutingTags(%s) = %#v, want tags %#v mode %q", tc.body, got, tc.wantTags, tc.wantMode)
			}
			if got.armed() != (len(tc.wantTags) > 0) {
				t.Errorf("armed() = %v for tags %#v", got.armed(), got.tags)
			}
		})
	}
}

func TestConnectionRoutingTags(t *testing.T) {
	cases := []struct {
		name string
		data string
		want []string
	}{
		{"tags in providerSpecificData", `{"apiKey":"k","providerSpecificData":{"tags":["EU","cheap"]}}`, []string{"eu", "cheap"}},
		{"no tags member", `{"apiKey":"k"}`, nil},
		{"no providerSpecificData", `{"apiKey":"k","tags":"eu"}`, nil},
		{"unparseable blob", `{not json`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &models.ProviderConnection{ID: "c1", Data: tc.data}
			got := connectionRoutingTags(conn)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("connectionRoutingTags(%s) = %#v, want %#v", tc.data, got, tc.want)
			}
		})
	}
	if got := connectionRoutingTags(nil); got != nil {
		t.Errorf("connectionRoutingTags(nil) = %#v, want nil", got)
	}
}

func TestMatchesRoutingTags(t *testing.T) {
	cases := []struct {
		name     string
		connTags []string
		reqTags  []string
		mode     string
		want     bool
	}{
		{"untagged request matches everything", []string{"eu"}, nil, "any", true},
		{"untagged connection excluded from tagged request", nil, []string{"eu"}, "any", false},
		{"any: one shared tag", []string{"us", "eu"}, []string{"eu", "jp"}, "any", true},
		{"any: no shared tag", []string{"us"}, []string{"eu", "jp"}, "any", false},
		{"all: connection covers the request", []string{"eu", "us", "cheap"}, []string{"eu", "cheap"}, "all", true},
		{"all: connection misses one tag", []string{"eu"}, []string{"eu", "cheap"}, "all", false},
		{"empty mode reads as any", []string{"eu"}, []string{"eu"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesRoutingTags(tc.connTags, tc.reqTags, tc.mode); got != tc.want {
				t.Errorf("matchesRoutingTags(%#v, %#v, %q) = %v, want %v", tc.connTags, tc.reqTags, tc.mode, got, tc.want)
			}
		})
	}
}

// seedTaggedConn inserts an active deepseek connection whose
// providerSpecificData carries tags.
func seedTaggedConn(t *testing.T, database *sql.DB, id string, tags []string) {
	t.Helper()
	data := map[string]any{
		"apiKey":               "key-" + id,
		"providerSpecificData": map[string]any{"tags": tags},
	}
	blob, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal tagged data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections
		(id, provider, authType, name, priority, isActive, data, createdAt, updatedAt)
		VALUES (?, 'deepseek', 'apikey', ?, 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		id, id, string(blob)); err != nil {
		t.Fatalf("seed tagged connection %s: %v", id, err)
	}
}

// A tagged request that no connection can satisfy is a real refusal: the
// filter must not silently broaden back to the whole pool. The fixture's
// untagged conn-1 is excluded too — a tagged request never matches an
// untagged connection.
func TestRoutingTagsRefuseWhenNoConnectionMatches(t *testing.T) {
	repo := newTestRepo(t)
	seedTaggedConn(t, repo.RawDB(), "conn-eu", []string{"eu"})

	h := &ChatHandler{Repo: repo}
	rt := resolveRequestRoutingTags([]byte(`{"metadata":{"tags":"jp","tag_match_mode":"all"}}`))
	ctx := withRoutingTags(context.Background(), rt)
	if _, _, err := h.GetBestConnectionWithContext(ctx, "deepseek", "", nil, "deepseek-chat"); err == nil {
		t.Fatalf("expected selection to refuse a request whose tags match no connection")
	}
}

// A request without metadata keeps every connection: the steer is inert and
// the default priority order decides, exactly as before this feature.
func TestRoutingTagsUntaggedRequestKeepsWholePool(t *testing.T) {
	repo := newTestRepo(t)
	seedTaggedConn(t, repo.RawDB(), "conn-eu", []string{"eu"})

	h := &ChatHandler{Repo: repo}
	if _, _, err := h.GetBestConnectionWithContext(context.Background(), "deepseek", "", nil, "deepseek-chat"); err != nil {
		t.Fatalf("an untagged request must keep every connection, got error: %v", err)
	}
}
