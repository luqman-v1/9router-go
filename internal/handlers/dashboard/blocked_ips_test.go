package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

func TestHandleBlockedIPsRoutes(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	// List initially empty: the positive response carries an empty array, not null.
	req := httptest.NewRequest(http.MethodGet, "/api/blocked-ips", nil)
	rec := httptest.NewRecorder()
	h.HandleListBlockedIPs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/blocked-ips got %d, want 200", rec.Code)
	}
	var empty struct {
		Blocked []db.BlockedIPEntry `json:"blocked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatalf("decode empty list: %v", err)
	}
	if empty.Blocked == nil || len(empty.Blocked) != 0 {
		t.Errorf("empty list = %+v, want non-nil empty slice", empty.Blocked)
	}

	// Block IP: the created entry is echoed back with its canonical IP.
	req2 := httptest.NewRequest(http.MethodPost, "/api/blocked-ips", bytes.NewReader([]byte(`{"ip":"203.0.113.19","country":"US","reason":"scraping"}`)))
	rec2 := httptest.NewRecorder()
	h.HandleBlockIP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("POST /api/blocked-ips got %d, want 201: %s", rec2.Code, rec2.Body.String())
	}
	var created db.BlockedIPEntry
	if err := json.Unmarshal(rec2.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created entry: %v", err)
	}
	if created.IP != "203.0.113.19" || created.Country != "US" || created.Reason != "scraping" {
		t.Errorf("created entry = %+v, want ip=203.0.113.19 country=US reason=scraping", created)
	}

	// List contains exactly the blocked IP.
	req3 := httptest.NewRequest(http.MethodGet, "/api/blocked-ips", nil)
	rec3 := httptest.NewRecorder()
	h.HandleListBlockedIPs(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("GET /api/blocked-ips got %d, want 200", rec3.Code)
	}
	var listed struct {
		Blocked []db.BlockedIPEntry `json:"blocked"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed.Blocked) != 1 || listed.Blocked[0].IP != "203.0.113.19" {
		t.Errorf("list = %+v, want one entry 203.0.113.19", listed.Blocked)
	}

	// Unblock IP: the response names the canonical IP that was removed.
	req4 := httptest.NewRequest(http.MethodDelete, "/api/blocked-ips?ip=203.0.113.19", nil)
	rec4 := httptest.NewRecorder()
	h.HandleUnblockIP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("DELETE /api/blocked-ips got %d, want 200: %s", rec4.Code, rec4.Body.String())
	}
	var unblocked struct {
		Unblocked string `json:"unblocked"`
	}
	if err := json.Unmarshal(rec4.Body.Bytes(), &unblocked); err != nil {
		t.Fatalf("decode unblock response: %v", err)
	}
	if unblocked.Unblocked != "203.0.113.19" {
		t.Errorf("unblocked = %q, want 203.0.113.19", unblocked.Unblocked)
	}
}
