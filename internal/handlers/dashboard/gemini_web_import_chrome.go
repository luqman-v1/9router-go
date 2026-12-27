package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/browsercookies"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

const importChromeTimeout = 60 * time.Second

var browserCookiesRead = browsercookies.Read

var browserCookiesReadDomain = browsercookies.ReadDomain

var browserCookiesFindDB = browsercookies.FindCookieDB

type importChromeRequest struct {
	// Profile names a browser ("chrome"), a profile ("Profile 4"), or the
	// path of a cookie database. Empty means the first browser on this
	// machine that has one.
	Profile string `json:"profile"`
}

func (h *DashboardHandler) HandleGeminiWebImportChrome(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeImportChromeRequest(w, r)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), importChromeTimeout)
	defer cancel()

	profile := strings.TrimSpace(request.Profile)
	if strings.Contains(profile, "..") {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "profile must not contain path traversal segments")
		return
	}
	dbPath, err := browserCookiesFindDB(profile)
	if err != nil {
		log.Warn("gemini-web", "no browser cookie database was found", "error", err)
		handlerutil.WriteJSONError(w, http.StatusNotFound, err.Error())
		return
	}

	result, err := browserCookiesRead(ctx, dbPath)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, browsercookies.ErrNoKey) {
			status = http.StatusNotImplemented
		}
		log.Warn("gemini-web", "the browser's cookies could not be read", "path", dbPath, "error", err)
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}

	if result == nil || result.Header == "" {
		handlerutil.WriteJSONError(w, http.StatusNotFound,
			"that browser profile holds no Google session cookies — sign in to gemini.google.com in it first")
		return
	}

	log.Info("gemini-web", "a session was read out of a browser", "path", dbPath)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"cookie":  result.Header,
		"warning": importChromeWarning(dbPath, result),
	})
}

func decodeImportChromeRequest(w http.ResponseWriter, r *http.Request) (importChromeRequest, bool) {
	var request importChromeRequest
	if r.Body == nil {
		return request, true
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read the request body")
		return request, false
	}
	defer func() { _ = r.Body.Close() }()
	if len(body) == 0 {
		return request, true
	}
	if err := json.Unmarshal(body, &request); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return request, false
	}
	return request, true
}

func importChromeWarning(dbPath string, result *browsercookies.Result) string {
	if len(result.Expired) > 0 {
		return "the long-lived session cookies in that profile are expired (" +
			strings.Join(result.Expired, ", ") + ") — sign in to gemini.google.com in it first"
	}
	if lock := browsercookies.DetectProfileLock(dbPath); lock != "" {
		return "that browser is running with this profile, so it keeps rotating the same session " +
			"this router renews — sign in through a throwaway browser instead, or close the browser first"
	}
	return ""
}
