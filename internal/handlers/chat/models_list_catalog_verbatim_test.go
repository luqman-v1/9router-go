package chat

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
)

// clearModelScopes empties the tables a /v1/models listing walks, so a test
// seeds exactly the connections and custom rows it names.
func clearModelScopes(t *testing.T, database *sql.DB) {
	t.Helper()
	for _, scope := range []string{"providerConnections", "disabledModels", "customModels", "modelAliases"} {
		if scope == "providerConnections" {
			if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
				t.Fatalf("clear connections: %v", err)
			}
			continue
		}
		if _, err := database.Exec(`DELETE FROM kv WHERE scope = ?`, scope); err != nil {
			t.Fatalf("clear %s: %v", scope, err)
		}
	}
}

func seedNvidiaConnection(t *testing.T, database *sql.DB, connData string) {
	t.Helper()
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		 ('conn-nvidia', 'nvidia', 'api-key', 'NVIDIA', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		connData,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

func listModels(t *testing.T, database *sql.DB) string {
	t.Helper()
	handler := NewChatHandler(db.NewRepo(database))
	w := httptest.NewRecorder()
	handler.HandleModels(w, httptest.NewRequest("GET", "/v1/models", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// TestHandleModels_PublishesFeedIDsVerbatim pins the spelling an id a
// provider's own catalog states. NVIDIA's feed lists
// `nvidia/nemotron-3.5-super-vl-120b-a12b` — the upstream id — beside
// `stepfun-ai/step-5-preview`, so the published entry must be
// `<alias>/<feed id>`: resolution splits a client id at the first slash and
// forwards the remainder, so only that spelling hands upstream what it
// serves. Stripping the provider qualifier here published
// `nvidia/nemotron-3.5-super-vl-120b-a12b`, which forwards the bare
// `nemotron-3.5-super-vl-120b-a12b` and answers 404. appendStaticModel and
// appendLooseCustomModels already publish verbatim; this pins the connected
// path to agree with them.
func TestHandleModels_PublishesFeedIDsVerbatim(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"nvidia/nemotron-3.5-super-vl-120b-a12b","context_length":128000,"max_completion_tokens":4096},
			{"id":"stepfun-ai/step-5-preview"}
		]}`))
	}))
	defer feed.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	clearModelScopes(t, database)
	seedNvidiaConnection(t, database, `{"apiKey":"sk-test","baseUrl":"`+feed.URL+`/v1"}`)

	// DIVERGENCE (this fork, cache-only catalog): discovery moved to the
	// refresh path, so populate the cache before listing — same adaptation
	// the integration tests carry (03eadcd9).
	handler := NewChatHandler(db.NewRepo(database))
	handler.Client = feed.Client()
	conns, _ := handler.Repo.GetProviderConnections("nvidia", true)
	for _, c := range conns {
		var cd shared.ConnectionData
		if err := json.Unmarshal([]byte(c.Data), &cd); err != nil {
			t.Fatalf("unmarshal conn data: %v", err)
		}
		discovered := handler.fetchModelsFeedLiveCatalog(context.Background(), c, &cd, c.Provider, cd.APIKey)
		if len(discovered) == 0 {
			t.Fatalf("live feed fetch produced nothing")
		}
		handler.persistLiveCatalog(c.Provider, c.ID, c, &cd, discovered)
	}

	body := listModels(t, database)

	if !strings.Contains(body, `"id":"nvidia/nvidia/nemotron-3.5-super-vl-120b-a12b"`) {
		t.Errorf("feed id must publish verbatim as nvidia/nvidia/nemotron-3.5-super-vl-120b-a12b, got: %s", body)
	}
	for _, dead := range []string{
		`"id":"nvidia/nemotron-3.5-super-vl-120b-a12b"`,
		`"id":"nvidia/nemotron-3-ultra-550b-a55b"`,
	} {
		if strings.Contains(body, dead) {
			t.Errorf("stripped spelling %s must not be published: no provider serves it", dead)
		}
	}
	// A feed id that carries no provider namespace is unchanged by the fix.
	if !strings.Contains(body, `"id":"nvidia/stepfun-ai/step-5-preview"`) {
		t.Errorf("a feed id with no provider namespace must publish unchanged, got: %s", body)
	}
}

// TestHandleModels_StripsQualifierFromOperatorPins pins the other half of the
// contract: an id the operator wrote in the published spelling
// (`<alias>/<upstream id>`) keeps the qualifier strip, so a pinned
// `nvidia/nvidia/nemotron-3-ultra-550b-a55b` publishes as itself rather than
// gaining a third segment. Only catalog-sourced ids pass through verbatim.
func TestHandleModels_StripsQualifierFromOperatorPins(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	clearModelScopes(t, database)
	seedNvidiaConnection(t, database, `{"apiKey":"sk-test","enabledModels":["nvidia/nvidia/nemotron-3-ultra-550b-a55b"]}`)

	body := listModels(t, database)

	if !strings.Contains(body, `"id":"nvidia/nvidia/nemotron-3-ultra-550b-a55b"`) {
		t.Errorf("pinned id must publish as nvidia/nvidia/nemotron-3-ultra-550b-a55b, got: %s", body)
	}
	if strings.Contains(body, `"id":"nvidia/nvidia/nvidia/`) {
		t.Errorf("pin must not gain a third segment, got: %s", body)
	}
}
