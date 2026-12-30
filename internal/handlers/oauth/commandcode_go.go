package oauth

import (
	"crypto/subtle"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/handlerutil"
)

const commandCodeGoStudioBase = "https://commandcode.ai"

type commandCodeGoCallback struct {
	APIKey   string
	State    string
	UserID   string
	UserName string
	KeyName  string
}

func (h *OAuthHandler) HandleCommandCodeGoAuthorize(w http.ResponseWriter, r *http.Request) {
	redirectURI := callbackRedirectURI(r)
	state := r.URL.Query().Get("state")
	if state == "" {
		state = randomString(32)
	}
	p := url.Values{"callback": {redirectURI}, "state": {state}, "mode": {"redirect"}}
	authURL := commandCodeGoStudioBase + "/studio/auth/cli?" + p.Encode()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"url": authURL, "authUrl": authURL, "state": state,
		"redirectUri": redirectURI, "flowType": "callback_paste", "provider": "commandcode-go",
	})
}

func isBareQueryString(s string) bool {
	s = strings.TrimPrefix(s, "?")
	if s == "" || strings.ContainsAny(s, "/# ") {
		return false
	}
	for _, part := range strings.Split(s, "&") {
		if k, _, ok := strings.Cut(part, "="); !ok || k == "" {
			return false
		}
	}
	return true
}

func parseCommandCodeGoCallbackURL(rawURL string) (commandCodeGoCallback, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return commandCodeGoCallback{}, fmt.Errorf("callback link is required")
	}
	var parsed *url.URL
	if !strings.Contains(rawURL, "://") && isBareQueryString(rawURL) {
		// The dashboard's /callback handoff strips the leading '?' and hands
		// over just the query string (oauth-handoff.ts parseCallbackURL), so a
		// bare `apiKey=...&state=...` is the normal auto-handed payload, not a
		// URL. url.Parse would read it as a path and lose every parameter.
		parsed = &url.URL{RawQuery: strings.TrimPrefix(rawURL, "?")}
	} else {
		u, err := url.Parse(rawURL)
		if err != nil {
			return commandCodeGoCallback{}, fmt.Errorf("parse callback link: %w", err)
		}
		parsed = u
	}
	q := parsed.Query()
	// The auth URL is the page that leads to the callback; pasting it by
	// mistake is common, so name the problem precisely.
	if q.Get("callback") != "" && q.Get("apiKey") == "" {
		return commandCodeGoCallback{}, fmt.Errorf("that is the authorization link, not the callback link: finish authorizing in the browser, then copy the link from the address bar")
	}
	if errMsg := q.Get("error"); errMsg != "" {
		desc := q.Get("error_description")
		if desc == "" {
			desc = errMsg
		}
		return commandCodeGoCallback{}, fmt.Errorf("authorization denied: %s", desc)
	}
	cb := commandCodeGoCallback{
		APIKey:   q.Get("apiKey"),
		State:    q.Get("state"),
		UserID:   q.Get("userId"),
		UserName: q.Get("userName"),
		KeyName:  q.Get("keyName"),
	}
	if cb.APIKey == "" || cb.State == "" {
		return commandCodeGoCallback{}, fmt.Errorf("the link is missing apiKey / state: copy the full link from the address bar after the redirect")
	}
	return cb, nil
}

func (h *OAuthHandler) HandleCommandCodeGoExchange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code  string `json:"code"`
		State string `json:"state"`
		Name  string `json:"name"`
	}
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	raw := strings.TrimSpace(body.Code)
	if raw == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing callback link")
		return
	}
	cb, err := parseCommandCodeGoCallbackURL(raw)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// CSRF: when the dashboard started the flow it holds the state it minted,
	// and the callback must echo it (constant-time, as cmdcode2api compares).
	if expected := strings.TrimSpace(body.State); expected != "" {
		if subtle.ConstantTimeCompare([]byte(expected), []byte(cb.State)) != 1 {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "state mismatch: restart the login from the dashboard")
			return
		}
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = strings.TrimSpace(cb.UserName)
	}
	if name == "" {
		name = strings.TrimSpace(cb.KeyName)
	}
	if name == "" {
		name = "Command Code Go"
	}
	connID := "commandcode-go-" + shortHash(cb.APIKey)
	dataMap := map[string]any{"apiKey": cb.APIKey}
	if cb.UserID != "" {
		dataMap["userId"] = cb.UserID
	}
	if cb.UserName != "" {
		dataMap["userName"] = cb.UserName
	}
	if cb.KeyName != "" {
		dataMap["keyName"] = cb.KeyName
	}
	h.saveSpecialConnection(w, "commandcode-go", connID, name, "", dataMap, nil)
}
