package dashboard

import (
	"fmt"
	"slices"
	"testing"

	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"

	"9router/proxy/internal/db"
)

// seedPaginationPool writes one pool row directly so createdAt is explicit:
// ListProxyPools orders by createdAt DESC, and second-granularity inserts
// within one test tie, which would make the page contents a coin flip.
func seedPaginationPool(t *testing.T, repo *db.Repo, id, name, createdAt string) {
	t.Helper()
	data := `{"name":"` + name + `","proxyUrl":"http://127.0.0.1:7890","type":"http"}`
	if _, err := repo.RawDB().Exec(
		`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt) VALUES (?, 1, 'unknown', ?, ?, ?)`,
		id, data, createdAt, createdAt,
	); err != nil {
		t.Fatalf("seed pool %s: %v", id, err)
	}
}

func TestGetProxyPoolsPaginationAndNameSearch(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create proxyPools table: %v", err)
	}

	// Created oldest-first so the default DESC listing is pp-12 ... pp-1.
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("pp-%d", i)
		seedPaginationPool(t, repo, id, id, fmt.Sprintf("2026-01-%02dT00:00:00Z", i))
	}

	router := setupTestRouter(repo)
	get := func(query string) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/proxy-pools"+query, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/proxy-pools%s: status %d: %s", query, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode GET /api/proxy-pools%s: %v", query, err)
		}
		return out
	}
	listed := func(out map[string]any) []string {
		raw, _ := out["proxyPools"].([]any)
		ids := make([]string, 0, len(raw))
		for _, v := range raw {
			m, _ := v.(map[string]any)
			id, _ := m["id"].(string)
			ids = append(ids, id)
		}
		return ids
	}

	// Backward compatibility: no params returns every pool and keeps the
	// old response shape (no pagination block).
	plain := get("")
	if got := listed(plain); len(got) != 12 {
		t.Errorf("unpaged list returned %d pools, want 12", len(got))
	}
	if _, ok := plain["pagination"]; ok {
		t.Error("unpaged response must not carry a pagination block")
	}

	// page=2&pageSize=10: the tail page of the DESC listing.
	p2 := get("?page=2&pageSize=10")
	if got, want := listed(p2), []string{"pp-2", "pp-1"}; !slices.Equal(got, want) {
		t.Errorf("page=2&pageSize=10 returned %v, want %v", got, want)
	}
	if pg, _ := p2["pagination"].(map[string]any); pg == nil {
		t.Error("paged response must carry a pagination block")
	} else if pg["page"] != float64(2) || pg["pageSize"] != float64(10) ||
		pg["total"] != float64(12) || pg["totalPages"] != float64(2) {
		t.Errorf("pagination block = %v, want page=2 pageSize=10 total=12 totalPages=2", pg)
	}

	// Past-the-end page: empty list, totals still describe the whole set.
	past := get("?page=9&pageSize=10")
	if got := listed(past); len(got) != 0 {
		t.Errorf("past-the-end page returned %v, want empty", got)
	}
	if pg, _ := past["pagination"].(map[string]any); pg == nil || pg["total"] != float64(12) {
		t.Errorf("past-the-end pagination = %v, want total=12", pg["total"])
	}

	// Name search is a case-insensitive substring match, applied before
	// paging so totals describe the filtered set.
	hit := get("?name=PP-3")
	if got, want := listed(hit), []string{"pp-3"}; !slices.Equal(got, want) {
		t.Errorf("name=PP-3 returned %v, want %v", got, want)
	}
	all := get("?name=pp-")
	if got := listed(all); len(got) != 12 {
		t.Errorf("name=pp- returned %d pools, want 12", len(got))
	}
	miss := get("?name=nope")
	if got := listed(miss); len(got) != 0 {
		t.Errorf("name=nope returned %v, want empty", got)
	}

	// pageSize outside the offered set falls back to 20, not to an error.
	fallback := get("?pageSize=25")
	if pg, _ := fallback["pagination"].(map[string]any); pg == nil || pg["pageSize"] != float64(20) {
		t.Errorf("pageSize=25 pagination = %v, want pageSize=20", pg["pageSize"])
	}

	// A malformed page reads as page 1 rather than 400ing the list.
	bad := get("?page=abc&pageSize=10")
	want := []string{"pp-12", "pp-11", "pp-10", "pp-9", "pp-8", "pp-7", "pp-6", "pp-5", "pp-4", "pp-3"}
	if got := listed(bad); !slices.Equal(got, want) {
		t.Errorf("page=abc returned %v, want %v", got, want)
	}

	// includeUsage keeps decorating a paged list.
	usage := get("?includeUsage=true&page=1&pageSize=10")
	raw, _ := usage["proxyPools"].([]any)
	if len(raw) != 10 {
		t.Fatalf("includeUsage paged list returned %d pools, want 10", len(raw))
	}
	for _, v := range raw {
		m, _ := v.(map[string]any)
		if _, ok := m["boundConnectionCount"]; !ok {
			t.Error("includeUsage page must still carry boundConnectionCount")
		}
	}
}
