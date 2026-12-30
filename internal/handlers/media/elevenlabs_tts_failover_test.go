package media

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

func TestElevenLabsTTS_FailoverAndClientErrors(t *testing.T) {
	postTTS := func(handler *MediaHandler) *httptest.ResponseRecorder {
		req := httptest.NewRequest(
			http.MethodPost,
			"/v1/audio/speech",
			strings.NewReader(`{"model":"elevenlabs/eleven_v4","input":"Hello","voice":"voice123","response_format":"mp3"}`),
		)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.HandleAudioSpeech(rec, req)
		return rec
	}

	audioPayload := bytes.Repeat([]byte("a"), 2048)

	t.Run("failover_on_429_rotates_to_backup", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("xi-api-key") {
			case "sk-el-1":
				conn1Hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"detail":{"message":"rate limit reached"}}`))
			case "sk-el-2":
				conn2Hits.Add(1)
				w.Header().Set("Content-Type", "audio/mpeg")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(audioPayload)
			default:
				t.Errorf("unexpected api key: %q", r.Header.Get("xi-api-key"))
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedElevenLabsConn(t, database, "conn-el-1", "sk-el-1", upstream.URL, 1)
		seedElevenLabsConn(t, database, "conn-el-2", "sk-el-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postTTS(handler)
		if rec.Code != http.StatusOK || rec.Body.Len() != len(audioPayload) {
			t.Fatalf("status=%d bodyLen=%d body=%q, want 200 len=%d", rec.Code, rec.Body.Len(), rec.Body.String(), len(audioPayload))
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 1 {
			t.Fatalf("hits = (%d, %d), want (1, 1)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("failover_on_transport_error_rotates_to_backup", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := dead.URL
		dead.Close()

		var conn2Hits atomic.Int32
		backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("xi-api-key") != "sk-el-2" {
				t.Errorf("unexpected api key: %q", r.Header.Get("xi-api-key"))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			conn2Hits.Add(1)
			w.Header().Set("Content-Type", "audio/mpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(audioPayload)
		}))
		defer backup.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedElevenLabsConn(t, database, "conn-el-1", "sk-el-1", deadURL, 1)
		seedElevenLabsConn(t, database, "conn-el-2", "sk-el-2", backup.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postTTS(handler)
		if rec.Code != http.StatusOK || rec.Body.Len() != len(audioPayload) {
			t.Fatalf("status=%d bodyLen=%d body=%q, want 200 len=%d", rec.Code, rec.Body.Len(), rec.Body.String(), len(audioPayload))
		}
		if conn2Hits.Load() != 1 {
			t.Fatalf("backup hits = %d, want 1", conn2Hits.Load())
		}
	})

	t.Run("no_failover_on_400_bad_request", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("xi-api-key") {
			case "sk-el-1":
				conn1Hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"detail":{"message":"bad voice"}}`))
			case "sk-el-2":
				conn2Hits.Add(1)
				w.Header().Set("Content-Type", "audio/mpeg")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(audioPayload)
			}
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedElevenLabsConn(t, database, "conn-el-1", "sk-el-1", upstream.URL, 1)
		seedElevenLabsConn(t, database, "conn-el-2", "sk-el-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postTTS(handler)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "bad voice") {
			t.Fatalf("body = %q, want substring %q", rec.Body.String(), "bad voice")
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 0 {
			t.Fatalf("hits = (%d, %d), want (1, 0)", conn1Hits.Load(), conn2Hits.Load())
		}
	})

	t.Run("all_connections_429_returns_429_json_error", func(t *testing.T) {
		var conn1Hits, conn2Hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("xi-api-key") {
			case "sk-el-1":
				conn1Hits.Add(1)
			case "sk-el-2":
				conn2Hits.Add(1)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"detail":{"message":"quota exceeded"}}`))
		}))
		defer upstream.Close()

		database, cleanup := setupEmbeddingsTestDB(t)
		defer cleanup()
		seedElevenLabsConn(t, database, "conn-el-1", "sk-el-1", upstream.URL, 1)
		seedElevenLabsConn(t, database, "conn-el-2", "sk-el-2", upstream.URL, 2)
		handler := newTestMediaHandler(db.NewRepo(database))

		rec := postTTS(handler)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "quota exceeded") {
			t.Fatalf("body = %q, want substring %q", rec.Body.String(), "quota exceeded")
		}
		if conn1Hits.Load() != 1 || conn2Hits.Load() != 1 {
			t.Fatalf("hits = (%d, %d), want (1, 1)", conn1Hits.Load(), conn2Hits.Load())
		}
	})
}
