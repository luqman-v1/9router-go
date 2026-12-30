package browsercookies

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func candidatePasswords(ctx context.Context, dbPath string) []string {
	var passes []string
	seen := make(map[string]bool)
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		passes = append(passes, p)
	}
	if envPass := os.Getenv("CHROME_PASS"); envPass != "" {
		add(envPass)
	} else {
		switch runtime.GOOS {
		case "darwin":
			for _, service := range keychainServices(dbPath) {
				add(keychainPassword(service))
			}
		case "windows":
			// The key is DPAPI-wrapped inside "Local State"; see
			// readLocalStateMasterKey.
		default:
			for _, app := range keyringApps {
				add(platformKeyringSecret(ctx, app))
			}
		}
	}
	// The password Chromium falls back to when the keyring holds nothing.
	add("peanuts")
	passes = append(passes, "")
	return passes
}

func keychainServices(dbPath string) []string {
	if browser := browserFromDBPath(dbPath); browser != "" {
		if service, ok := macSafeStorageServices[browser]; ok {
			return []string{service}
		}
	}
	out := make([]string, 0, len(knownBrowsers))
	for _, browser := range knownBrowsers {
		if service, ok := macSafeStorageServices[browser]; ok {
			out = append(out, service)
		}
	}
	return out
}

func keychainPassword(service string) string {
	out, err := runCommand("security", "find-generic-password", "-s", service, "-w")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

var runCommand = func(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
