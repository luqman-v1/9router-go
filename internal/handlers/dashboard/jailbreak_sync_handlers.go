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

func (h *DashboardHandler) HandleListJailbreakSyncSources(w http.ResponseWriter, r *http.Request) {
	sources, err := h.syncStore().ListSources(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"sources": sources})
}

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

func (h *DashboardHandler) syncStore() jailbreakSyncStore {
	if presetSyncWorker != nil {
		return presetSyncWorker.store
	}
	return &jailbreakSyncRepoStore{repo: h.Repo}
}

const jailbreakGithubTokenKey = "githubToken"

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
