package dashboard

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// HandleListJailbreakSyncSources lists the operator's preset sync sources.
// GET /api/jailbreak/sync/sources.
func (h *DashboardHandler) HandleListJailbreakSyncSources(w http.ResponseWriter, r *http.Request) {
	sources, err := h.syncStore().ListSources(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"sources": sources})
}

// HandleSaveJailbreakSyncSources replaces the whole source list.
// PUT /api/jailbreak/sync/sources with {"sources":[…]}.
//
// The list is replaced rather than patched, so the panel can reorder and
// remove in one request. An entry with an empty target is refused rather than
// dropped silently: a source that never fetched and never said why is the
// failure mode this avoids.
func (h *DashboardHandler) HandleSaveJailbreakSyncSources(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var req struct {
		Sources []JailbreakSyncSource `json:"sources"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	out := make([]JailbreakSyncSource, 0, len(req.Sources))
	for i, src := range req.Sources {
		src.Target = strings.TrimSpace(src.Target)
		src.Ref = strings.TrimSpace(src.Ref)
		if src.Target == "" {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("source %d has no target", i+1))
			return
		}
		if _, err := parseJailbreakImportTarget(src.Target); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("source %q: %v", src.Target, err))
			return
		}
		if src.ID == "" {
			src.ID = fmt.Sprintf("src-%d", time.Now().UnixNano())
		}
		out = append(out, src)
	}
	if err := h.syncStore().SaveSources(r.Context(), out); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"sources": out, "ok": true})
}

// HandleRunJailbreakSync runs one pass immediately and reports what it did.
// POST /api/jailbreak/sync/run — the "Sync now" button.
func (h *DashboardHandler) HandleRunJailbreakSync(w http.ResponseWriter, r *http.Request) {
	s := h.syncWorker()
	if s == nil {
		handlerutil.WriteJSONError(w, http.StatusServiceUnavailable, "preset sync is not configured")
		return
	}
	outcomes, err := s.Run(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusConflict, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"outcomes": outcomes, "ok": true})
}

// StartJailbreakSync installs the process-wide preset sync worker and starts
// its loop. It is idempotent: a second call is a no-op, so the app's OnStart
// and a test that boots the same graph twice cannot start two loops that
// overwrite each other's source records.
func StartJailbreakSync(repo *db.Repo, ctx context.Context) *jailbreakSync {
	presetSyncOnce.Do(func() {
		presetSyncWorker = &jailbreakSync{store: &jailbreakSyncRepoStore{repo: repo}}
	})
	if presetSyncWorker == nil || ctx == nil {
		return presetSyncWorker
	}
	// The stored GitHub token is loaded before the first pass, so a restart does
	// not lose it and then fail the first pass with a 403 the operator already
	// fixed. The env var wins when both are set: a process started with
	// GITHUB_TOKEN expects the environment to stay in charge.
	if token, err := repo.GetKVContext(ctx, jailbreakSyncScope, jailbreakGithubTokenKey); err == nil && strings.TrimSpace(token) != "" {
		defaultJailbreakImporter.SetGithubToken(firstNonEmpty(strings.TrimSpace(token), strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))))
	}
	presetSyncWorker.Start(ctx)
	return presetSyncWorker
}

// syncStore returns the store the source endpoints read and write. It is the
// running worker's store when one exists, so a save lands where the next pass
// reads from; with no loop started (a handler built outside a boot) it opens one
// over the same repository, which is what lets the panel manage sources before
// the background loop starts.
func (h *DashboardHandler) syncStore() jailbreakSyncStore {
	if presetSyncWorker != nil {
		return presetSyncWorker.store
	}
	return &jailbreakSyncRepoStore{repo: h.Repo}
}

// jailbreakGithubTokenKey is the kv key of the GitHub token the operator pasted
// into the persona page. It lives beside the sync sources rather than in the
// settings schema, because it is a credential for one feature and the settings
// row would be a wider surface for it than the persona card needs.
const jailbreakGithubTokenKey = "githubToken"

// HandleGetJailbreakGithub reports whether a GitHub token is in force, and where
// it came from. GET /api/jailbreak/github.
//
// The token itself is never returned: a panel that needs to show "token set"
// does not need the value, and a response body carrying it would land in browser
// storage, in screenshots and in the request log. The source field is what tells
// the operator which of the two knobs to turn — the env var, or the field.
func (h *DashboardHandler) HandleGetJailbreakGithub(w http.ResponseWriter, r *http.Request) {
	envToken := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) != ""
	stored, err := h.Repo.GetKVContext(r.Context(), jailbreakSyncScope, jailbreakGithubTokenKey)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	stored = strings.TrimSpace(stored)
	apiBase := defaultJailbreakImporter.apiBase
	cached, cacheMax := defaultJailbreakImporter.CacheStats()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"tokenSet": stored != "" || envToken,
		// What the conditional-request cache is holding, so the panel can show
		// that a second pass with no upstream change is costing nothing.
		"cached":   cached,
		"cacheMax": cacheMax,
		"source": func() string {
			if stored != "" {
				return "dashboard"
			}
			if envToken {
				return "environment"
			}
			return "none"
		}(),
		// The mirror in force, so a panel can show that requests are being sent
		// somewhere other than api.github.com before the operator wonders why a
		// repository is unreachable.
		"apiBase":  apiBase,
		"rawBase":  defaultJailbreakImporter.rawBase,
		"envToken": envToken,
		"envMirror": strings.TrimSpace(os.Getenv("GITHUB_API_MIRROR")) != "" ||
			strings.TrimSpace(os.Getenv("GITHUB_RAW_MIRROR")) != "",
	})
}

// HandleSaveJailbreakGithubToken stores or clears the GitHub token.
// PUT /api/jailbreak/github/token with {"token":"ghp_…"} — an empty string
// clears it and falls back to the env var.
//
// Clearing is the important case: an operator who pastes a token and later
// revokes it has to be able to take it back out, and a panel that could only
// write would leave a dead credential in place reporting itself as active.
func (h *DashboardHandler) HandleSaveJailbreakGithubToken(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	token := strings.TrimSpace(req.Token)
	if err := h.Repo.SetKVContext(r.Context(), jailbreakSyncScope, jailbreakGithubTokenKey, token); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The importer in force picks it up on its next request, so the quota change
	// is visible without a restart. The env var still wins for a process that
	// has one: an operator who set GITHUB_TOKEN expects it to stay in charge.
	defaultJailbreakImporter.SetGithubToken(firstNonEmpty(token, strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))))
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "tokenSet": token != ""})
}
