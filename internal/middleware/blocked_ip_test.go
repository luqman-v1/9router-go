package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

func TestEnforceBlockedIP(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	if _, err := repo.BlockIP("198.51.100.55", "US", "abusive", "admin"); err != nil {
		t.Fatalf("BlockIP: %v", err)
	}

	handler := EnforceBlockedIP(repo)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))

	// Blocked IP
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.RemoteAddr = "198.51.100.55:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("blocked IP got %d, want 403", rec.Code)
	}

	// Allowed IP
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.RemoteAddr = "198.51.100.56:12345"
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Errorf("allowed IP got %d, want 200", rec2.Code)
	}

	// Dashboard route exempt even for blocked IP
	req3 := httptest.NewRequest(http.MethodGet, "/dashboard/overview", nil)
	req3.RemoteAddr = "198.51.100.55:12345"
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Errorf("dashboard route got %d, want 200", rec3.Code)
	}

	// Login and reset-password routes exempt
	for _, exemptPath := range []string{"/api/auth/login", "/api/auth/reset-password"} {
		reqExempt := httptest.NewRequest(http.MethodPost, exemptPath, nil)
		reqExempt.RemoteAddr = "198.51.100.55:12345"
		recExempt := httptest.NewRecorder()
		handler.ServeHTTP(recExempt, reqExempt)
		if recExempt.Code != http.StatusOK {
			t.Errorf("exempt path %s got %d, want 200", exemptPath, recExempt.Code)
		}
	}

	// Unknown or empty IP is never blocked
	reqUnknown := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqUnknown.RemoteAddr = ""
	recUnknown := httptest.NewRecorder()
	handler.ServeHTTP(recUnknown, reqUnknown)
	if recUnknown.Code != http.StatusOK {
		t.Errorf("unknown IP got %d, want 200", recUnknown.Code)
	}

	// Fail-open on repo lookup error (e.g. closed database)
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	reqLookupErr := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqLookupErr.RemoteAddr = "198.51.100.55:12345"
	recLookupErr := httptest.NewRecorder()
	handler.ServeHTTP(recLookupErr, reqLookupErr)
	if recLookupErr.Code != http.StatusOK {
		t.Errorf("lookup error fail-open got %d, want 200", recLookupErr.Code)
	}

	// Fail-open on nil repo
	failOpenHandler := EnforceBlockedIP(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))
	reqFailOpen := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqFailOpen.RemoteAddr = "198.51.100.55:12345"
	recFailOpen := httptest.NewRecorder()
	failOpenHandler.ServeHTTP(recFailOpen, reqFailOpen)
	if recFailOpen.Code != http.StatusOK {
		t.Errorf("fail-open got %d, want 200", recFailOpen.Code)
	}

	// A resolved IP that is not a parseable address makes IsIPBlocked return an
	// error; the middleware must fail open on that path too, not only on a closed
	// database. The peer-token branch of LoginClientIP is the one caller-controlled
	// way to reach it.
	t.Setenv("NINEROUTER_PEER_TOKEN", "test-peer-token")
	reqBadIP := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqBadIP.RemoteAddr = "198.51.100.55:12345"
	reqBadIP.Header.Set("x-9r-peer-token", "test-peer-token")
	reqBadIP.Header.Set("x-9r-real-ip", "not-an-ip")
	recBadIP := httptest.NewRecorder()
	handler.ServeHTTP(recBadIP, reqBadIP)
	if recBadIP.Code != http.StatusOK {
		t.Errorf("unparseable ip fail-open got %d, want 200", recBadIP.Code)
	}
}
