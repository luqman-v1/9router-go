package media

import (
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"9router/proxy/internal/atomicfile"
	"9router/proxy/internal/handlerutil"
)

// Codex CLI model profiles API. Port of upstream
// `src/app/api/cli-tools/codex-profiles/route.js` (decolua/9router@0249464d):
// a Codex CLI profile is one `~/.codex/<name>.config.toml` file that selects a
// model, used as `codex -p <name>`.

const (
	codexProfileSuffix = ".config.toml"
	// The provider block every generated profile pins (upstream writes the
	// same literal), so the CLI dials this gateway for the profile.
	codexProfileProvider = "9router"
)

var (
	// Upstream isValidProfileName: a name is alphanumeric/dash/underscore,
	// bounded, and never the reserved "config" (case-insensitively). The
	// character class is also the path-containment rule: a name carrying a
	// dot or separator never reaches the filesystem.
	codexProfileNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	// Upstream isValidModel: non-empty, bounded, and free of the characters
	// that would break out of the TOML string it is written into.
	codexProfileModelForbidden = regexp.MustCompile(`[\r\n"]`)
)

// CodexProfilesHandler serves the Codex CLI profile list and the profile
// create/delete verbs. Stateless: every value comes off disk per request.
type CodexProfilesHandler struct{}

// NewCodexProfilesHandler returns a CodexProfilesHandler.
func NewCodexProfilesHandler() *CodexProfilesHandler { return &CodexProfilesHandler{} }

// codexProfilesDir is the Codex CLI home. It resolves per call so a test (or a
// service account with a different HOME) sees its own tree.
func codexProfilesDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func validCodexProfileName(name string) bool {
	return len(name) > 0 && len(name) <= 64 &&
		codexProfileNameRE.MatchString(name) &&
		!strings.EqualFold(name, "config")
}

func validCodexProfileModel(model string) bool {
	trimmed := strings.TrimSpace(model)
	return trimmed != "" && len(trimmed) <= 256 && !codexProfileModelForbidden.MatchString(trimmed)
}

// codexProfile is one listed profile.
type codexProfile struct {
	Name    string `json:"name"`
	Model   string `json:"model"`
	Command string `json:"command"`
}

// codexProfilePath joins a validated name onto the codex dir. The name's
// character class excludes separators and dots, so the join cannot escape the
// directory even if a future caller loosens the validation.
func codexProfilePath(dir, name string) string {
	return filepath.Join(dir, name+codexProfileSuffix)
}

// codexProfileModelFromTOML reads the model out of a generated profile. The
// upstream reader is a one-line regexp over the file; the same shape here —
// a hand-edited or foreign file simply yields no model.
var codexProfileModelRE = regexp.MustCompile(`(?m)^\s*model\s*=\s*["']([^"'\n]+)["']`)

// HandleProfiles serves GET /api/cli-tools/codex-profiles: every
// ~/.codex/<name>.config.toml except config.toml, sorted by name.
func (h *CodexProfilesHandler) HandleProfiles(w http.ResponseWriter, r *http.Request) {
	dir, err := codexProfilesDir()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to resolve the home directory")
		return
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// No ~/.codex yet: an empty list is the honest answer, not an error.
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"profiles": []codexProfile{}})
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read profiles")
		return
	}

	profiles := make([]codexProfile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), codexProfileSuffix) || entry.Name() == "config"+codexProfileSuffix {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), codexProfileSuffix)
		profile := codexProfile{Name: name, Command: "codex -p " + name}
		if raw, err := os.ReadFile(codexProfilePath(dir, name)); err == nil {
			if match := codexProfileModelRE.FindSubmatch(raw); match != nil {
				profile.Model = string(match[1])
			}
		}
		profiles = append(profiles, profile)
	}
	slices.SortFunc(profiles, func(a, b codexProfile) int { return strings.Compare(a.Name, b.Name) })

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
}

// codexProfileRequest is the POST and DELETE body.
type codexProfileRequest struct {
	Name  string `json:"name"`
	Model string `json:"model"`
}

// HandleCreateProfile serves POST /api/cli-tools/codex-profiles: writes (or
// rewrites) ~/.codex/<name>.config.toml selecting the model.
func (h *CodexProfilesHandler) HandleCreateProfile(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req codexProfileRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	name := strings.ToLower(strings.TrimSpace(req.Name))
	if !validCodexProfileName(name) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"Profile name can only contain alphanumeric characters, dashes, underscores and cannot be 'config'")
		return
	}
	model := strings.TrimSpace(req.Model)
	if !validCodexProfileModel(model) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Invalid model name")
		return
	}

	dir, err := codexProfilesDir()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to resolve the home directory")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to create the codex directory")
		return
	}

	// The exact upstream file: a comment naming the command, the model, and
	// the provider pin. Atomic write, 0600: the file lives in the operator's
	// home and the gateway's base URL may be re-read by tooling.
	content := "# codex -p " + name + "\nmodel = \"" + model + "\"\nmodel_provider = \"" + codexProfileProvider + "\"\n"
	if err := atomicfile.WriteFile(codexProfilePath(dir, name), []byte(content), 0o600); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to save profile")
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"profile": codexProfile{Name: name, Model: model, Command: "codex -p " + name},
	})
}

// HandleDeleteProfile serves DELETE /api/cli-tools/codex-profiles.
func (h *CodexProfilesHandler) HandleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req codexProfileRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	name := strings.ToLower(strings.TrimSpace(req.Name))
	if !validCodexProfileName(name) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Invalid profile name")
		return
	}

	dir, err := codexProfilesDir()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to resolve the home directory")
		return
	}
	if err := os.Remove(codexProfilePath(dir, name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Profile not found")
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to delete profile")
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Profile " + name + " deleted",
	})
}
