package media

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
)

type cliStatus struct {
	Installed  bool    `json:"installed"`
	Version    *string `json:"version"`
	Has9Router bool    `json:"has9Router"`
}

const cliVersionTimeout = 2 * time.Second

type toolDetector func(context.Context) (*cliStatus, error)

type toolDef struct {
	id         string
	bin        string
	hasVer     bool
	dirCheck   func() bool
	alwaysOn   bool
	has9Router func() bool
}

var cliTools = []toolDef{
	{id: "raphael", bin: "raphael", hasVer: true, has9Router: raphaelHas9Router},
	{id: "claude", bin: "claude", has9Router: claudeHas9Router},
	{id: "codex", bin: "codex", has9Router: codexHas9Router},
	{id: "opencode", bin: "opencode", has9Router: opencodeHas9Router},
	{id: "droid", bin: "droid", has9Router: droidHas9Router},
	{id: "openclaw", bin: "openclaw"},
	{id: "hermes", bin: "hermes", has9Router: hermesHas9Router},
	{id: "cowork", dirCheck: coworkDirOK},
	{id: "copilot", alwaysOn: true}, // VS Code config tool; reference returns installed:true
	{id: "cline", bin: "cline"},
	{id: "kilo", bin: "kilo"},
	{id: "deepseek-tui", bin: "deepseek"},
	{id: "jcode", bin: "jcode"},
	{id: "grok-build", bin: "grok"},
	{id: "devin", bin: "devin", hasVer: true},
	{id: "pi", bin: "pi", has9Router: piHas9Router},
	{id: "omp", bin: "omp", hasVer: true, has9Router: ompHas9Router},
	{id: "crush", bin: "crush", has9Router: crushHas9Router},
	{id: "forge", bin: "forge"},
	{id: "smelt", bin: "smelt"},
	{id: "codewhale", bin: "codewhale"},
}

// CLIToolsHandler aggregates per-tool CLI install/version status for the
// dashboard (port of the Next /cli-tools/all-statuses batch GET).
type CLIToolsHandler struct{}

// NewCLIToolsHandler returns a CLIToolsHandler. Stateless: nothing to wire up.
func NewCLIToolsHandler() *CLIToolsHandler {
	return &CLIToolsHandler{}
}

func (h *CLIToolsHandler) HandleAllStatuses(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, cliStatuses(r.Context()))
}

func cliStatuses(ctx context.Context) map[string]*cliStatus {
	return detectAll(ctx, cliDetectors())
}

func cliDetectors() map[string]toolDetector {
	m := make(map[string]toolDetector, len(cliTools))
	for _, t := range cliTools {
		m[t.id] = t.detector()
	}
	return m
}

func (t toolDef) detector() toolDetector {
	switch {
	case t.alwaysOn:
		return func(context.Context) (*cliStatus, error) {
			s := &cliStatus{Installed: true}
			if t.has9Router != nil {
				s.Has9Router = t.has9Router()
			}
			return s, nil
		}
	case t.dirCheck != nil:
		return func(context.Context) (*cliStatus, error) {
			s := &cliStatus{Installed: t.dirCheck()}
			if s.Installed && t.has9Router != nil {
				s.Has9Router = t.has9Router()
			}
			return s, nil
		}
	default:
		return func(ctx context.Context) (*cliStatus, error) {
			installed := false
			if _, err := exec.LookPath(t.bin); err == nil {
				installed = true
			}
			has9 := false
			if t.has9Router != nil {
				has9 = t.has9Router()
				if has9 {
					installed = true
				}
			}
			if !installed {
				// Not installed is a value, not an error (tool ≠ null).
				return &cliStatus{Installed: false}, nil
			}
			s := &cliStatus{Installed: true, Has9Router: has9}
			if t.hasVer {
				if v, err := binVersion(ctx, t.bin); err == nil && v != "" {
					s.Version = &v
				}
			}
			return s, nil
		}
	}
}

func detectAll(ctx context.Context, det map[string]toolDetector) map[string]*cliStatus {
	out := make(map[string]*cliStatus, len(det))
	for id, d := range det {
		out[id] = runDetector(ctx, d)
	}
	return out
}

func runDetector(ctx context.Context, d toolDetector) (s *cliStatus) {
	defer func() {
		if recover() != nil {
			s = nil
		}
	}()
	s, err := d(ctx)
	if err != nil {
		return nil
	}
	return s
}

func binVersion(ctx context.Context, bin string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, cliVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "--version")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		return "", err
	}
	line := strings.TrimSpace(buf.String())
	if line == "" {
		return "", nil
	}
	return strings.SplitN(line, "\n", 2)[0], nil
}

func coworkDirOK() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	base := filepath.Join(home, "Library", "Application Support")
	for _, d := range []string{"Claude-3p", "Claude"} {
		if fi, err := os.Stat(filepath.Join(base, d)); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

var claudeREHasBaseURL = regexp.MustCompile(`"(ANTHROPIC_BASE_URL|NINEROUTER_URL)"\s*:\s*"[^"]+"`)

// ToolHas9Router reports whether the named tool has 9router configured.
func ToolHas9Router(id string) bool {
	for _, t := range cliTools {
		if t.id == id {
			if t.has9Router != nil {
				return t.has9Router()
			}
			return false
		}
	}
	return false
}

func raphaelHas9Router() bool {
	root := strings.TrimSpace(os.Getenv("RAPHAEL_HOME"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		root = filepath.Join(home, ".raphael")
	}
	paths := []string{filepath.Join(root, "config.yaml")}
	if names, err := profileDirNames(filepath.Join(root, "profiles")); err == nil {
		for _, name := range names {
			paths = append(paths, filepath.Join(root, "profiles", name, "config.yaml"))
		}
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err == nil && parseHermesSettings(string(raw)).has9RouterConfig() {
			return true
		}
	}
	return false
}

func claudeHas9Router() bool {
	if u := os.Getenv("ANTHROPIC_BASE_URL"); strings.TrimSpace(u) != "" {
		return true
	}
	if u := os.Getenv("NINEROUTER_URL"); strings.TrimSpace(u) != "" {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	for _, rel := range []string{
		filepath.Join(".claude", "settings.json"),
		".claude.json",
	} {
		p := filepath.Join(home, rel)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if claudeConfigBytesHas9Router(raw) {
			return true
		}
	}
	return false
}

func claudeConfigBytesHas9Router(raw []byte) bool {
	var cfg struct {
		Env map[string]any `json:"env"`
	}
	if json.Unmarshal(raw, &cfg) == nil && cfg.Env != nil {
		if v, ok := cfg.Env["ANTHROPIC_BASE_URL"].(string); ok && strings.TrimSpace(v) != "" {
			return true
		}
		if v, ok := cfg.Env["NINEROUTER_URL"].(string); ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return claudeREHasBaseURL.Match(raw)
}

func codexHas9Router() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		return false
	}
	s := string(raw)
	return strings.Contains(s, `model_provider = "9router"`) || strings.Contains(s, `[model_providers.9router]`)
}

func opencodeHas9Router() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.json"))
	if err != nil {
		return false
	}
	return bytes.Contains(raw, []byte(`"9router"`))
}

func droidHas9Router() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(home, ".factory", "settings.json"))
	if err != nil {
		return false
	}
	return bytes.Contains(raw, []byte(`"custom:9Router`))
}

func crushHas9Router() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "crush", "crush.json"))
	if err != nil {
		return false
	}
	return bytes.Contains(raw, []byte(`"9router"`))
}

func ompHas9Router() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(home, ".omp", "agent", "models.yml"))
	if err != nil {
		return false
	}
	return bytes.Contains(raw, []byte("9router"))
}

func hermesHas9Router() bool {
	home, err := resolveHermesHome("")
	if err != nil {
		return false
	}
	yaml, err := readHermesText(home.ConfigPath)
	if err != nil || yaml == "" {
		return false
	}
	return parseHermesSettings(yaml).has9RouterConfig()
}

func piHas9Router() bool {
	return piHas9RouterConfig(readPiConfig())
}
