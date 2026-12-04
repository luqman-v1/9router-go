package oauth

import (
	json "encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"9router/proxy/internal/handlerutil"
)

// commandcodeAuthCandidates lists the paths the Command Code CLI writes its
// credential to, in the order upstream probes them
// (open-sse/.../api/oauth/commandcode/auto-import/route.js, decolua/9router@b114fa9f):
// the user's home on every platform, plus the Windows roaming profile.
func commandcodeAuthCandidates() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".commandcode", "auth.json"))
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			paths = append(paths, filepath.Join(appData, "commandcode", "auth.json"))
		}
	}
	return paths
}

// readCommandcodeAuth reads the first readable candidate and reports its
// contents. A missing file is not an error: the caller answers found:false.
func readCommandcodeAuth() (map[string]any, string, bool) {
	for _, candidate := range commandcodeAuthCandidates() {
		raw, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var auth map[string]any
		if err := json.Unmarshal(raw, &auth); err != nil || auth == nil {
			// An unparseable file is the CLI's own corruption; report it as
			// not-found rather than half-importing a broken credential.
			continue
		}
		return auth, candidate, true
	}
	return nil, "", false
}

// HandleCommandcodeAutoImport reads the local Command Code CLI credential
// (server host only).
// GET /api/oauth/commandcode/auto-import
// Upstream parity (auto-import/route.js, decolua/9router@b114fa9f): probe
// ~/.commandcode/auth.json (and the Windows roaming profile), and return the
// credential fields the dashboard fills into the API-key form. The route is
// read-only and sits behind the dashboard session like the kiro and cursor
// auto-import routes; the apiKey is never exposed on the client /v1 lane.
func (h *OAuthHandler) HandleCommandcodeAutoImport(w http.ResponseWriter, r *http.Request) {
	auth, source, ok := readCommandcodeAuth()
	if !ok {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"found": false,
			"error": "Command Code auth file not found. Checked:\n" +
				strings.Join(commandcodeAuthCandidates(), "\n") +
				"\n\nRun 'commandcode login' in your terminal first.",
		})
		return
	}

	apiKey, _ := auth["apiKey"].(string)
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"found": false,
			"error": "No apiKey found in ~/.commandcode/auth.json. Please run 'commandcode login'.",
		})
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"found":           true,
		"apiKey":          apiKey,
		"userId":          nullableStr(stringField(auth, "userId")),
		"userName":        nullableStr(stringField(auth, "userName")),
		"keyName":         nullableStr(stringField(auth, "keyName")),
		"authenticatedAt": nullableStr(stringField(auth, "authenticatedAt")),
		"source":          source,
	})
}

// stringField reads a string field from a decoded auth file, trimmed.
func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}
