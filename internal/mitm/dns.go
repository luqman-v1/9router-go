package mitm

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strings"
)

// InterceptedDomains maps tool names to their domains for DNS interception.
var InterceptedDomains = map[string][]string{
	"antigravity": {
		"cloudcode-pa.googleapis.com",
		"daily-cloudcode-pa.googleapis.com",
	},
	"codex": {
		"chatgpt.com",
		"api.chatgpt.com",
	},
	"kiro": {
		"runtime.us-east-1.kiro.dev",
	},
	"copilot": {
		"api.githubcopilot.com",
	},
	"cursor": {
		"api.cursor.com",
		"api2.cursor.com",
	},
}

// AllDomains returns all intercepted domains across all tools.
func AllDomains() []string {
	var out []string
	for _, domains := range InterceptedDomains {
		out = append(out, domains...)
	}
	return out
}

// AddHostsEntries adds /etc/hosts entries redirecting intercepted domains to localhost.
// Uses sudo tee with stdin instead of shell interpolation to avoid command
// injection if domains ever become dynamic.
func AddHostsEntries() error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("Windows MITM not yet supported")
	}
	c := exec.Command("sudo", "tee", "-a", "/etc/hosts")
	c.Stdin = strings.NewReader(hostsEntries())
	return c.Run()
}

// hostsDeleteExpr deletes a whole 9router-mitm block by marker range, so the
// bare '127.0.0.1 <domain>' lines written by older versions are swept too —
// deleting only the marker lines used to strand them (issue #2913).
const hostsDeleteExpr = `/^# 9router-mitm$/,/^# end 9router-mitm$/d`

// RemoveHostsEntries removes /etc/hosts entries added by 9router.
func RemoveHostsEntries() error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("Windows MITM not yet supported")
	}
	return removeHostsEntriesFromFile("/etc/hosts", true)
}

// removeHostsEntriesFromFile runs the marker-range delete against path,
// via sudo when useSudo (only /etc/hosts needs it).
func removeHostsEntriesFromFile(path string, useSudo bool) error {
	args := []string{"sed", "-i", "-e", hostsDeleteExpr}
	if runtime.GOOS == "darwin" {
		args = []string{"sed", "-i", "", "-e", hostsDeleteExpr}
	}
	if useSudo {
		args = append([]string{"sudo"}, args...)
	}
	args = append(args, path)
	return exec.CommandContext(context.Background(), args[0], args[1:]...).Run()
}

// CheckDNSStatus verifies that all domains resolve to 127.0.0.1.
func CheckDNSStatus() (map[string]bool, error) {
	results := make(map[string]bool)
	for _, domain := range AllDomains() {
		addrs, err := net.LookupHost(domain)
		results[domain] = err == nil && len(addrs) > 0 && addrs[0] == "127.0.0.1"
	}
	return results, nil
}

func hostsEntries() string {
	var b strings.Builder
	b.WriteString("\n# 9router-mitm\n")
	for _, d := range AllDomains() {
		// Tag every entry line so any marker-based removal sweep catches it,
		// even outside an intact marker range (#2913).
		fmt.Fprintf(&b, "127.0.0.1 %s # 9router-mitm\n", d)
	}
	b.WriteString("# end 9router-mitm\n")
	return b.String()
}
