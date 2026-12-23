package clientconfig

import (
	"fmt"
	"os"
	"path/filepath"
)

// Paths is one client's resolved target files.
//
// Files is ordered: a client whose reset has to undo several writes depends on
// the order being the same one Apply used. Dir is the nearest directory the
// adapter is allowed to touch, which is what resolveGuard takes as its base —
// never $HOME itself, or containment would permit every path on the machine.
type Paths struct {
	Files []TargetFile
	Dir   string
}

// TargetFile is one file a client owns, with the base directory its guard is
// resolved against.
type TargetFile struct {
	// Path is absolute and fully resolved: no "~", no "$HOME", no unexpanded
	// variable. TestPathResolution asserts that for all nine on all three OSes.
	Path string
	// Dir is the nearest ancestor the adapter may touch, e.g. ~/.claude.
	Dir string
	// Format is how the file is parsed and spliced.
	Format Format
	// Purpose names what the file holds, for error messages that have to say
	// which of a two-file client failed.
	Purpose string
}

func homeDir() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if h == "" {
		return "", fmt.Errorf("resolve home directory: empty result")
	}
	return h, nil
}

func xdgConfigHome(home string) string {
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return v
	}
	return filepath.Join(home, ".config")
}

func claudePaths(home string) Paths {
	dir := filepath.Join(home, ".claude")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "settings.json"), Dir: dir, Format: FormatJSONC, Purpose: "settings"}},
	}
}

func codexPaths(home string) Paths {
	dir := filepath.Join(home, ".codex")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "config.toml"), Dir: dir, Format: FormatTOML, Purpose: "config"}},
	}
}

func opencodePaths(home string) Paths {
	dir := filepath.Join(xdgConfigHome(home), "opencode")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "opencode.json"), Dir: dir, Format: FormatJSONC, Purpose: "config"}},
	}
}

func droidPaths(home string) Paths {
	dir := filepath.Join(home, ".factory")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "settings.json"), Dir: dir, Format: FormatJSONC, Purpose: "settings"}},
	}
}

func crushPaths(home string) Paths {
	dir := filepath.Join(xdgConfigHome(home), "crush")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "crush.json"), Dir: dir, Format: FormatJSONC, Purpose: "config"}},
	}
}

func kiloPaths(home string) Paths {
	dir := filepath.Join(home, ".local", "share", "kilo")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "auth.json"), Dir: dir, Format: FormatJSONC, Purpose: "auth"}},
	}
}

func clinePaths(home string) Paths {
	dir := filepath.Join(home, ".cline", "data")
	return Paths{
		Dir: dir,
		Files: []TargetFile{
			{Path: filepath.Join(dir, "globalState.json"), Dir: dir, Format: FormatJSONC, Purpose: "state"},
			{Path: filepath.Join(dir, "secrets.json"), Dir: dir, Format: FormatJSONC, Purpose: "secrets"},
		},
	}
}

func piPaths(home string) Paths {
	dir := filepath.Join(home, ".pi")
	agentDir := filepath.Join(dir, "agent")
	preferred := filepath.Join(agentDir, "models.json")
	if _, err := os.Stat(preferred); err != nil {
		legacy := filepath.Join(dir, "models.json")
		if _, legacyErr := os.Stat(legacy); legacyErr == nil {
			return Paths{Dir: dir, Files: []TargetFile{{Path: legacy, Dir: dir, Format: FormatJSONC, Purpose: "models"}}}
		}
	}
	return Paths{
		Dir:   agentDir,
		Files: []TargetFile{{Path: preferred, Dir: agentDir, Format: FormatJSONC, Purpose: "models"}},
	}
}

func ompPaths(home string) Paths {
	dir := filepath.Join(home, ".omp", "agent")
	return Paths{
		Dir:   dir,
		Files: []TargetFile{{Path: filepath.Join(dir, "models.yml"), Dir: dir, Format: FormatYAML, Purpose: "models"}},
	}
}
