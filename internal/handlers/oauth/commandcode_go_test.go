package oauth

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestParseCommandCodeGoCallbackURL pins the callback contract ported from
// cmdcode2api ParseCallbackURL: the payload is extracted locally, the auth URL
// pasted by mistake is named precisely, an explicit error is surfaced, and
// apiKey/state are both required.
func TestParseCommandCodeGoCallbackURL(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		want      commandCodeGoCallback
		wantErr   string
		wantNoErr bool
	}{
		{
			name:      "full callback URL",
			input:     "http://localhost:20130/callback?apiKey=user_abc&state=st_1&userId=u1&userName=Ada&keyName=laptop",
			want:      commandCodeGoCallback{APIKey: "user_abc", State: "st_1", UserID: "u1", UserName: "Ada", KeyName: "laptop"},
			wantNoErr: true,
		},
		{
			// The dashboard handoff strips the leading '?' and passes the bare
			// query string; that is the normal auto-handed payload.
			name:      "bare query string from dashboard handoff",
			input:     "apiKey=user_abc&state=st_1&userId=u1&userName=Ada&keyName=laptop",
			want:      commandCodeGoCallback{APIKey: "user_abc", State: "st_1", UserID: "u1", UserName: "Ada", KeyName: "laptop"},
			wantNoErr: true,
		},
		{
			name:      "leading question mark only",
			input:     "?apiKey=user_abc&state=st_1",
			want:      commandCodeGoCallback{APIKey: "user_abc", State: "st_1"},
			wantNoErr: true,
		},
		{
			name:      "surrounding whitespace is trimmed",
			input:     "  apiKey=user_abc&state=st_1  ",
			want:      commandCodeGoCallback{APIKey: "user_abc", State: "st_1"},
			wantNoErr: true,
		},
		{
			name:    "auth URL pasted instead of callback",
			input:   "https://commandcode.ai/studio/auth/cli?callback=http%3A%2F%2Flocalhost%3A20130%2Fcallback&state=st_1&mode=redirect",
			wantErr: "authorization link",
		},
		{
			name:    "authorization denied",
			input:   "http://localhost:20130/callback?error=access_denied&error_description=user%20refused",
			wantErr: "authorization denied: user refused",
		},
		{
			name:    "error without description falls back to the code",
			input:   "http://localhost:20130/callback?error=access_denied",
			wantErr: "authorization denied: access_denied",
		},
		{
			name:    "missing apiKey",
			input:   "http://localhost:20130/callback?state=st_1",
			wantErr: "missing apiKey / state",
		},
		{
			name:    "missing state",
			input:   "http://localhost:20130/callback?apiKey=user_abc",
			wantErr: "missing apiKey / state",
		},
		{
			name:    "empty input",
			input:   "   ",
			wantErr: "callback link is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCommandCodeGoCallbackURL(tt.input)
			if tt.wantNoErr {
				if err != nil {
					t.Fatalf("parseCommandCodeGoCallbackURL(%q) error = %v", tt.input, err)
				}
				if got != tt.want {
					t.Errorf("parseCommandCodeGoCallbackURL(%q) = %+v, want %+v", tt.input, got, tt.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("parseCommandCodeGoCallbackURL(%q) = %+v, want error containing %q", tt.input, got, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// TestHandleCommandCodeGoAuthorize builds the studio sign-in URL: the callback
// is the dashboard /callback, the state is echoed when supplied and minted
// otherwise, and mode=redirect asks the studio to hand the key back in the URL.
func TestHandleCommandCodeGoAuthorize(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		wantState string
	}{
		{name: "mints state when absent", query: "", wantState: ""},
		{name: "echoes supplied state", query: "?state=st_fixed", wantState: "st_fixed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewOAuthHandler(nil)
			req := httptest.NewRequest(http.MethodGet, "/api/oauth/commandcode-go/authorize"+tt.query, nil)
			req.Host = "localhost:20130"
			rec := httptest.NewRecorder()
			h.HandleCommandCodeGoAuthorize(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			var body struct {
				URL         string `json:"url"`
				AuthURL     string `json:"authUrl"`
				State       string `json:"state"`
				RedirectURI string `json:"redirectUri"`
				Provider    string `json:"provider"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if body.URL == "" || body.URL != body.AuthURL {
				t.Errorf("url = %q, authUrl = %q, want equal and non-empty", body.URL, body.AuthURL)
			}
			if !strings.HasPrefix(body.URL, commandCodeGoStudioBase+"/studio/auth/cli?") {
				t.Errorf("url = %q, want the studio CLI auth endpoint", body.URL)
			}
			for _, want := range []string{"mode=redirect", "callback=http%3A%2F%2Flocalhost%3A20130%2Fcallback"} {
				if !strings.Contains(body.URL, want) {
					t.Errorf("url = %q, want it to contain %q", body.URL, want)
				}
			}
			if body.RedirectURI != "http://localhost:20130/callback" {
				t.Errorf("redirectUri = %q, want http://localhost:20130/callback", body.RedirectURI)
			}
			if body.Provider != "commandcode-go" {
				t.Errorf("provider = %q, want commandcode-go", body.Provider)
			}
			if tt.wantState != "" {
				if body.State != tt.wantState {
					t.Errorf("state = %q, want %q", body.State, tt.wantState)
				}
				if !strings.Contains(body.URL, "state="+tt.wantState) {
					t.Errorf("url = %q, want it to carry state=%s", body.URL, tt.wantState)
				}
			} else if len(body.State) != 32 {
				t.Errorf("minted state = %q (len %d), want 32 random chars", body.State, len(body.State))
			}
		})
	}
}

// TestHandleCommandCodeGoExchange_Rejects pins the exchange's failure paths:
// an empty payload, an unparseable callback, and a callback whose state does
// not match the one the dashboard minted all answer 400 and never write a
// connection.
func TestHandleCommandCodeGoExchange_Rejects(t *testing.T) {
	tests := []struct {
		name    string
		payload map[string]string
		wantMsg string
	}{
		{
			name:    "empty payload",
			payload: map[string]string{},
			wantMsg: "missing callback link",
		},
		{
			name:    "invalid callback link",
			payload: map[string]string{"code": "https://commandcode.ai/studio/auth/cli?callback=x&state=s"},
			wantMsg: "authorization link",
		},
		{
			name:    "state mismatch",
			payload: map[string]string{"code": "apiKey=user_abc&state=st_cb", "state": "st_expected"},
			wantMsg: "state mismatch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := setupSealedOAuthHandler(t)
			raw, err := json.Marshal(tt.payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/oauth/commandcode-go/exchange", bytes.NewReader(raw))
			rec := httptest.NewRecorder()
			h.HandleCommandCodeGoExchange(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantMsg) {
				t.Errorf("body = %q, want it to contain %q", rec.Body.String(), tt.wantMsg)
			}
		})
	}
}

// TestHandleCommandCodeGoExchange_SavesKey is the success path: a valid
// callback with the matching state stores the studio-issued API key as a
// commandcode-go oauth connection, named after the user and keyed by the key
// hash so a re-login updates the same row.
func TestHandleCommandCodeGoExchange_SavesKey(t *testing.T) {
	h, repo := setupSealedOAuthHandler(t)

	const apiKey = "user_cmc_go_secret"
	payload, err := json.Marshal(map[string]string{
		"code":  "apiKey=" + apiKey + "&state=st_1&userId=u1&userName=Ada&keyName=laptop",
		"state": "st_1",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/commandcode-go/exchange", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	h.HandleCommandCodeGoExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	connID := "commandcode-go-" + shortHash(apiKey)
	var body struct {
		Success      bool   `json:"success"`
		ConnectionID string `json:"connectionId"`
		Name         string `json:"name"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !body.Success || body.ConnectionID != connID {
		t.Errorf("response = %+v, want success with connectionId %q", body, connID)
	}
	if body.Name != "Ada" {
		t.Errorf("name = %q, want the studio userName %q", body.Name, "Ada")
	}

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil {
		t.Fatalf("connection %s not stored: %v", connID, err)
	}
	if conn.Provider != "commandcode-go" {
		t.Errorf("provider = %q, want commandcode-go", conn.Provider)
	}
	if !strings.Contains(conn.Data, apiKey) {
		t.Errorf("stored data does not carry the studio API key")
	}
}
