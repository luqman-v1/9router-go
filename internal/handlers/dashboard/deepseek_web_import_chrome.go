package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/browsercookies"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

const deepSeekImportTimeout = 60 * time.Second

var deepSeekLocalStorageRead = browsercookies.ReadLocalStorage

const deepSeekCookieDomain = "deepseek"

const deepSeekLocalStorageOrigin = "https://chat.deepseek.com"

const deepSeekLocalStorageKey = "userToken"

func (h *DashboardHandler) HandleDeepSeekWebImportChrome(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeImportChromeRequest(w, r)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), deepSeekImportTimeout)
	defer cancel()

	profileHint := strings.TrimSpace(request.Profile)
	if strings.Contains(profileHint, "..") {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "profile must not contain path traversal segments")
		return
	}
	dbPath, err := browserCookiesFindDB(profileHint)
	if err != nil {
		log.Warn("deepseek-web", "no browser cookie database was found", "error", err)
		handlerutil.WriteJSONError(w, http.StatusNotFound, err.Error())
		return
	}

	cookies, err := browserCookiesReadDomain(ctx, dbPath, deepSeekCookieDomain)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, browsercookies.ErrNoKey) {
			status = http.StatusNotImplemented
		}
		log.Warn("deepseek-web", "the browser's cookies could not be read", "path", dbPath, "error", err)
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}

	// The token is the credential the API authenticates with, and it lives in
	// the profile's localStorage rather than in its cookie jar. A profile that
	// holds the cookies but not the token is a profile that is not signed in.
	profile := browsercookies.ProfileFromCookieDB(dbPath)
	token, err := deepSeekLocalStorageRead(profile, deepSeekLocalStorageOrigin, deepSeekLocalStorageKey)
	if err != nil {
		log.Warn("deepseek-web", "the profile holds no DeepSeek token", "path", profile, "error", err)
		handlerutil.WriteJSONError(w, http.StatusNotFound,
			"that browser profile holds no DeepSeek userToken — sign in to chat.deepseek.com in it first")
		return
	}

	log.Info("deepseek-web", "a credential was read out of a browser", "path", dbPath)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"userToken": token,
		"cookie":    cookies.Header,
		"warning":   importChromeWarning(dbPath, cookies),
	})
}
