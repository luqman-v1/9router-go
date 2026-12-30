package media

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

// TestMediaForwardConn_ProxiedConnectionNeverRetriesDirect pins the funnel
// behaviour end to end: a connection bound to a (dead) proxy pool must fail
// with 502 and let the rotation loop pick another connection — the failed
// proxied attempt must not be answered by a direct retry that carries the
// connection's provider credentials out of the host's real IP.
func TestMediaForwardConn_ProxiedConnectionNeverRetriesDirect(t *testing.T) {
	newUpstream := func(t *testing.T, hits *int32) *httptest.Server {
		t.Helper()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(hits, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"ok"}`))
		}))
		t.Cleanup(upstream.Close)
		return upstream
	}
	newFixture := func(t *testing.T, upstreamURL string, withPool bool) *MediaHandler {
		t.Helper()
		database, cleanup := setupEmbeddingsTestDB(t)
		t.Cleanup(cleanup)
		// The fixture schema in the media tests is the minimal one; the proxy
		// pool table is part of the real core schema, so it is created here.
		if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
			id TEXT PRIMARY KEY,
			isActive INTEGER DEFAULT 1,
			testStatus TEXT,
			data TEXT NOT NULL,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		)`); err != nil {
			t.Fatalf("create proxyPools: %v", err)
		}
		if _, err := database.Exec(`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
			VALUES ('pool-dead', 1, 'unknown', '{"name":"dead pool","proxyUrl":"http://127.0.0.1:1"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
			t.Fatalf("insert pool: %v", err)
		}
		seedJSONMediaConn(t, database, "conn-stt-1", "openai", "sk-openai-1", upstreamURL, 1)
		if withPool {
			if _, err := database.Exec(`UPDATE providerConnections
				SET data = json_set(data, '$.proxyPoolId', 'pool-dead') WHERE id = 'conn-stt-1'`); err != nil {
				t.Fatalf("bind pool to connection: %v", err)
			}
		}
		return newTestMediaHandler(db.NewRepo(database))
	}
	postSTT := func(handler *MediaHandler) *httptest.ResponseRecorder {
		body, ct := sttMultipart(t, "whisper-1", [][]byte{[]byte("hello")})
		req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		handler.HandleAudioTranscriptions(rec, req)
		return rec
	}

	t.Run("pool_connection_fails_without_direct_retry", func(t *testing.T) {
		var hits int32
		upstream := newUpstream(t, &hits)
		handler := newFixture(t, upstream.URL, true)

		rec := postSTT(handler)
		if got := atomic.LoadInt32(&hits); got != 0 {
			t.Fatalf("proxied connection's failed attempt was retried direct: upstream saw %d request(s)", got)
		}
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("dead proxy with no direct retry: expected 502, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("plain_connection_still_reaches_upstream", func(t *testing.T) {
		var hits int32
		upstream := newUpstream(t, &hits)
		handler := newFixture(t, upstream.URL, false)

		rec := postSTT(handler)
		if rec.Code != http.StatusOK {
			t.Fatalf("plain connection: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := atomic.LoadInt32(&hits); got != 1 {
			t.Errorf("plain connection upstream hits = %d, want 1", got)
		}
	})
}
