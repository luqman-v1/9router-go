package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"9router/proxy/internal/db"

	"github.com/go-chi/chi/v5"
)

func seedReorderPool(t *testing.T, repo *db.Repo) {
	t.Helper()
	for i, id := range []string{"a", "b", "c", "d"} {
		if err := repo.CreateProviderConnection(context.Background(), id, "prov", "apikey", id, `{"apiKey":"k-`+id+`"}`); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
		if err := repo.SetConnectionPriority(id, i+1); err != nil {
			t.Fatalf("priority %s: %v", id, err)
		}
	}
}

func reorderViaAPI(t *testing.T, repo *db.Repo, id, body string) int {
	t.Helper()
	r := chi.NewRouter()
	r.Post("/api/connections/{id}/reorder", NewDashboardHandler(repo).HandleReorderConnection)
	req := httptest.NewRequest(http.MethodPost, "/api/connections/"+id+"/reorder", strings.NewReader(body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

func reorderPoolOrder(t *testing.T, repo *db.Repo) []string {
	t.Helper()
	conns, err := repo.GetProviderConnections("prov", false)
	if err != nil {
		t.Fatalf("read pool: %v", err)
	}
	order := make([]string, 0, len(conns))
	for _, c := range conns {
		order = append(order, c.ID)
	}
	return order
}

func TestHandleReorderConnection_BetweenSwapsNamedRows(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedReorderPool(t, repo)

	// Pool a,b,c,d; the visible tab shows [a, c, d] with b hidden on Error.
	// The client names c as a's visible neighbour.
	if code := reorderViaAPI(t, repo, "a", `{"direction":"down","targetId":"c"}`); code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	order := reorderPoolOrder(t, repo)
	want := []string{"c", "b", "a", "d"}
	if !slices.Equal(order, want) {
		t.Errorf("pool order = %v, want %v", order, want)
	}
}

func TestHandleReorderConnection_BetweenRejectsBadTargets(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedReorderPool(t, repo)

	if code := reorderViaAPI(t, repo, "a", `{"direction":"down","targetId":"x"}`); code != http.StatusBadRequest {
		t.Errorf("foreign-provider target: expected 400, got %d", code)
	}
	if code := reorderViaAPI(t, repo, "a", `{"direction":"down","targetId":"ghost"}`); code != http.StatusBadRequest {
		t.Errorf("unknown target: expected 400, got %d", code)
	}
	if code := reorderViaAPI(t, repo, "a", `{"direction":"down","targetId":"a"}`); code != http.StatusInternalServerError {
		t.Errorf("target equals source: expected 500 from the db layer, got %d", code)
	}
}

// GHSA-56m7-5v55-3p4r: the reorder response must not carry the stored
// credential blob. Both forms (named target and direction fallback) are
// pinned: the pool fixture seeds Data with a recognisable apiKey per row.
func TestHandleReorderConnection_ResponseOmitsCredentials(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedReorderPool(t, repo)

	for name, body := range map[string]string{
		"named target": `{"direction":"down","targetId":"c"}`,
		"direction":    `{"direction":"down"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := chi.NewRouter()
			r.Post("/api/connections/{id}/reorder", NewDashboardHandler(repo).HandleReorderConnection)
			req := httptest.NewRequest(http.MethodPost, "/api/connections/a/reorder", strings.NewReader(body))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			out := rec.Body.String()
			for _, leaked := range []string{`"apiKey"`, "k-a", "k-b", `"data"`} {
				if strings.Contains(out, leaked) {
					t.Errorf("response leaks %s: %s", leaked, out)
				}
			}
			var decoded struct {
				Status string `json:"status"`
				ID     string `json:"id"`
				Conns  []struct {
					ID       string `json:"id"`
					Provider string `json:"provider"`
					Priority *int   `json:"priority"`
				} `json:"connections"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if decoded.Status != "ok" || decoded.ID != "a" || len(decoded.Conns) != 4 {
				t.Fatalf("unexpected response shape: %+v", decoded)
			}
			for _, c := range decoded.Conns {
				if c.Provider != "prov" || c.Priority == nil {
					t.Errorf("ref missing provider/priority: %+v", c)
				}
			}
		})
	}
}

func TestHandleReorderConnection_DirectionFallbackStillWorks(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedReorderPool(t, repo)

	if code := reorderViaAPI(t, repo, "a", `{"direction":"down"}`); code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	order := reorderPoolOrder(t, repo)
	want := []string{"b", "a", "c", "d"}
	if !slices.Equal(order, want) {
		t.Errorf("pool order = %v, want %v", order, want)
	}
}
