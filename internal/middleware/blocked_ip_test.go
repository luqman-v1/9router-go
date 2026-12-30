package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/auth"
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

	// Fail-open on repo lookup error (e.g. closed database). The middleware
	// fails open whenever IsIPBlockedContext errors, so a cold-cache repo over
	// the closed handle still answers 200. Once the cache is warm a broken
	// database no longer produces an error: the gate serves the cached set,
	// which is why the blocked IP below still gets 403 after the close (#2836
	// moved the reads onto the in-process set).
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	coldHandler := EnforceBlockedIP(db.NewRepo(database))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))
	reqLookupErr := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqLookupErr.RemoteAddr = "198.51.100.55:12345"
	recLookupErr := httptest.NewRecorder()
	coldHandler.ServeHTTP(recLookupErr, reqLookupErr)
	if recLookupErr.Code != http.StatusOK {
		t.Errorf("lookup error fail-open got %d, want 200", recLookupErr.Code)
	}
	recWarm := httptest.NewRecorder()
	handler.ServeHTTP(recWarm, reqLookupErr)
	if recWarm.Code != http.StatusForbidden {
		t.Errorf("warm-cache gate with closed db got %d, want 403", recWarm.Code)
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

func TestEnforceBlockedIPAuthenticatedOperatorRecovery(t *testing.T) {
	t.Setenv("JWT_SECRET", "middleware-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	// The operator's own IP is on the blacklist (self-ban).
	if _, err := repo.BlockIP("198.51.100.77", "US", "self-ban", "admin"); err != nil {
		t.Fatalf("BlockIP: %v", err)
	}

	handler := EnforceBlockedIP(repo)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// A plain client from the blocked IP is still denied: the recovery path
	// must not weaken enforcement for ordinary traffic.
	clientReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	clientReq.RemoteAddr = "198.51.100.77:12345"
	clientRec := httptest.NewRecorder()
	handler.ServeHTTP(clientRec, clientReq)
	if clientRec.Code != http.StatusForbidden {
		t.Errorf("blocked client got %d, want 403", clientRec.Code)
	}

	// A valid dashboard session from the same blocked IP is admitted so the
	// operator can reach /api/blocked-ips to unblock it.
	token, err := auth.Sign(auth.Secret(), time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	sessReq := httptest.NewRequest(http.MethodDelete, "/api/blocked-ips?ip=198.51.100.77", nil)
	sessReq.RemoteAddr = "198.51.100.77:12345"
	sessReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	sessRec := httptest.NewRecorder()
	handler.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Errorf("operator session recovery got %d, want 200", sessRec.Code)
	}

	// The local CLI token is the other operator credential and is admitted too.
	cliReq := httptest.NewRequest(http.MethodDelete, "/api/blocked-ips?ip=198.51.100.77", nil)
	cliReq.RemoteAddr = "198.51.100.77:12345"
	cliReq.Header.Set(auth.CLITokenHeader, auth.CLIToken())
	cliRec := httptest.NewRecorder()
	handler.ServeHTTP(cliRec, cliReq)
	if cliRec.Code != http.StatusOK {
		t.Errorf("operator CLI-token recovery got %d, want 200", cliRec.Code)
	}

	// Engine traffic carrying a valid dashboard session from the blocked IP is
	// still denied: the operator exemption is scoped to DELETE /api/blocked-ips
	// only, so dashboard credentials never bypass engine enforcement.
	engineSessReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	engineSessReq.RemoteAddr = "198.51.100.77:12345"
	engineSessReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	engineSessRec := httptest.NewRecorder()
	handler.ServeHTTP(engineSessRec, engineSessReq)
	if engineSessRec.Code != http.StatusForbidden {
		t.Errorf("engine request with dashboard session got %d, want 403", engineSessRec.Code)
	}

	// A non-DELETE method on the management path with a valid session is not a
	// recovery request and stays enforced.
	wrongMethodReq := httptest.NewRequest(http.MethodPost, "/api/blocked-ips", nil)
	wrongMethodReq.RemoteAddr = "198.51.100.77:12345"
	wrongMethodReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	wrongMethodRec := httptest.NewRecorder()
	handler.ServeHTTP(wrongMethodRec, wrongMethodReq)
	if wrongMethodRec.Code != http.StatusForbidden {
		t.Errorf("POST /api/blocked-ips with dashboard session got %d, want 403", wrongMethodRec.Code)
	}
}
