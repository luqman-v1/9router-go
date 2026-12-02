package clientconfig

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"9router/proxy/internal/atomicfile"
	"9router/proxy/internal/constants"
)

// The `connect` credential file: the masked key the report shows, the default
// key name, and the --save dotenv file that is bound to one server.

// maskConnectKey never reveals the middle of the key.
func maskConnectKey(key string) string {
	if key == "" {
		return ""
	}
	r := []rune(key)
	if len(r) <= 12 {
		return "****"
	}
	return string(r[:6]) + "…" + string(r[len(r)-4:])
}

// connectDefaultKeyName is "cli-<hostname>", capped so a long hostname cannot
// produce a name the server refuses.
func connectDefaultKeyName(env func(string) string) string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "localhost"
	}
	name := "cli-" + host
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// connectSavedPath is the dotenv file --save writes. DATA_DIR wins so a
// container and the CLI agree on one location.
func connectSavedPath(env func(string) string) string {
	if env == nil {
		env = os.Getenv
	}
	if dir := strings.TrimSpace(env("DATA_DIR")); dir != "" {
		return filepath.Join(dir, "connect.env")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".9router", "connect.env")
	}
	return filepath.Join(home, ".9router", "connect.env")
}

// connectSavedPassword returns the stored password only for the server it was
// saved against, so a password is never sent to a different host.
func connectSavedPassword(server string, env func(string) string) string {
	if env == nil {
		env = os.Getenv
	}
	b, err := os.ReadFile(connectSavedPath(env))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) != "NINE_ROUTER_SERVER" {
			continue
		}
		var saved string
		if err := json.Unmarshal([]byte(strings.TrimSpace(v)), &saved); err != nil {
			saved = strings.TrimSpace(v)
		}
		if saved != server {
			return ""
		}
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(k) != PasswordEnvVar {
			continue
		}
		var pw string
		if err := json.Unmarshal([]byte(strings.TrimSpace(v)), &pw); err != nil {
			pw = strings.TrimSpace(v)
		}
		return pw
	}
	return ""
}

// connectSavePassword writes the server-bound dotenv file, owner-only. It is
// the only unsolicited-looking write in the command, which is why it happens
// only under --save.
func connectSavePassword(server, password string, env func(string) string) (string, error) {
	path := connectSavedPath(env)
	body := "NINE_ROUTER_SERVER=" + jsonQuote(server) + "\n" + PasswordEnvVar + "=" + jsonQuote(password) + "\n"
	if err := atomicfile.WriteFile(path, []byte(body), os.FileMode(constants.FilePermKey)); err != nil {
		return "", fmt.Errorf("connect: save password: %w", err)
	}
	return path, nil
}

func jsonQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}
