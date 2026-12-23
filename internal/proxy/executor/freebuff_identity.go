package executor

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// The Freebuff CLI identifies itself on the wire in three ways beyond the
// bearer token: the version it claims to be, a fingerprint of the process
// environment it runs in, and the timezone it resolves. Upstream reads all
// three, so a request that omits them does not look like the CLI it claims to
// be — which is exactly what an anti-abuse check looks for.
//
// The values below mirror the shipped release binary (freebuff 0.2.38):
//   - x-freebuff-env:    "v1;in=0;out=1;tp=none;term=0;ct=0;sz=WxH;ci=0;..."
//   - x-fb-timezone:     the resolved IANA zone
//   - x-freebuff-client: "cli"

const freebuffEnvFingerprintVersion = "v1"

var freebuffEnvFingerprint = sync.OnceValue(buildFreebuffEnvFingerprint)

var freebuffTimezone = sync.OnceValue(resolveFreebuffTimezone)

func resolveFreebuffTimezone() string {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		tz = strings.TrimPrefix(tz, ":")
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	name, offset := time.Now().Zone()
	if name == "" || name == "UTC" || offset == 0 {
		return ""
	}
	return name
}

func buildFreebuffEnvFingerprint() string {
	fields := []string{
		"in=" + boolDigit(isTerminal(os.Stdin)),
		"out=" + boolDigit(isTerminal(os.Stdout)),
		"tp=" + freebuffTerminalProgram(),
		"term=" + boolDigit(os.Getenv("TERM") != ""),
		"ct=" + boolDigit(os.Getenv("COLORTERM") != ""),
		fmt.Sprintf("sz=%dx%d", terminalDimension(os.Stdout, 0), terminalDimension(os.Stdout, 1)),
		"ci=" + boolDigit(isCIEnvironment()),
		"ssh=" + boolDigit(os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CONNECTION") != ""),
		"l=" + boolDigit(false), // launcher: this process was not started by the CLI launcher
		"p=unknown",
		"g=unknown",
		"osc=na",
		"tzo=" + boolDigit(os.Getenv("TZ") != ""),
		"px=" + freebuffProxyShape(),
		"tls=" + boolDigit(os.Getenv("NODE_TLS_REJECT_UNAUTHORIZED") != "0"),
		"ca=" + boolDigit(os.Getenv("NODE_EXTRA_CA_CERTS") != ""),
		"cde=" + freebuffCloudDevEnv(),
		"ctr=" + freebuffContainerRuntime(),
		"vm=" + freebuffVirtualMachine(),
		"wsl=" + boolDigit(os.Getenv("WSL_DISTRO_NAME") != ""),
	}
	return freebuffEnvFingerprintVersion + ";" + strings.Join(fields, ";")
}

func boolDigit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func freebuffTerminalProgram() string {
	program := strings.ToLower(strings.TrimSpace(os.Getenv("TERM_PROGRAM")))
	switch program {
	case "":
		return "none"
	case "vscode", "jetbrains-jediterm", "ghostty", "wezterm", "warpterminal", "hyper",
		"tmux", "zed", "tabby", "rio", "mintty", "iterm", "iterm2", "apple_terminal":
		return program
	default:
		return "other"
	}
}

func isCIEnvironment() bool {
	ci := os.Getenv("CI")
	return ci == "true" || ci == "1" || os.Getenv("GITHUB_ACTIONS") == "true"
}

func freebuffProxyShape() string {
	for _, key := range []string{
		"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy",
	} {
		value := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
		switch {
		case value == "":
			continue
		case strings.Contains(value, "127.0.0.1"), strings.Contains(value, "localhost"),
			strings.Contains(value, "[::1]"), strings.Contains(value, "::1"):
			return "loopback"
		default:
			return "remote"
		}
	}
	return "none"
}

func freebuffCloudDevEnv() string {
	switch {
	case strings.EqualFold(strings.TrimSpace(os.Getenv("CODESPACES")), "true"):
		return "codespaces"
	case os.Getenv("GITPOD_WORKSPACE_ID") != "":
		return "gitpod"
	case strings.EqualFold(strings.TrimSpace(os.Getenv("CLOUD_SHELL")), "true"):
		return "cloudshell"
	case strings.EqualFold(strings.TrimSpace(os.Getenv("CODER")), "true"):
		return "coder"
	default:
		return "none"
	}
}

func freebuffContainerRuntime() string {
	switch {
	case os.Getenv("containerenv") != "":
		return "podman"
	case os.Getenv("DOCKERENV") != "":
		return "docker"
	case os.Getenv("KUBERNETES_SERVICE_HOST") != "":
		return "k8s"
	default:
		return "none"
	}
}

func freebuffVirtualMachine() string {
	if runtime.GOOS != "linux" {
		return "na"
	}
	raw, err := os.ReadFile("/sys/class/dmi/id/product_name")
	if err != nil {
		return "na"
	}
	name := strings.ToLower(strings.TrimSpace(string(raw)))
	for _, vendor := range []string{
		"amazon", "google", "digitalocean", "hetzner", "linode", "akamai", "vultr",
		"ovh", "oraclecloud", "alibaba", "vmware", "parallels", "virtualbox",
		"innotek", "qemu", "bochs", "openstack", "kvm",
	} {
		if strings.Contains(name, vendor) {
			return vendor
		}
	}
	return "none"
}

func freebuffClientID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "codebuff-sdk-fallback"
	}
	return hex.EncodeToString(b[:])
}

// applyFreebuffIdentityHeaders stamps the headers every Freebuff request
// carries, whatever it is for.
//
// The shipped CLI sends the client version, the client tag, the environment
// fingerprint and the timezone on every request it makes. Upstream reads them
// as a client-shape signal, so a request that carries the bearer token but
// none of these does not look like the CLI it claims to be.
//
// The operator's custom headers are applied last so an explicit override still
// wins, as it does everywhere else in this package.
func applyFreebuffIdentityHeaders(req *http.Request) {
	if req == nil {
		return
	}
	req.Header.Set(freebuffClientVersionHeader, freebuffCLIVersion)
	req.Header.Set(freebuffClientHeader, freebuffClientHeaderValue)
	req.Header.Set(freebuffEnvHeader, freebuffEnvFingerprint())
	if tz := freebuffTimezone(); tz != "" {
		req.Header.Set(freebuffTimezoneHeader, tz)
	}
}

func terminalDimension(f *os.File, index int) int {
	if f == nil {
		return 0
	}
	w, h, err := terminalSize(f)
	if err != nil {
		return 0
	}
	if index == 0 {
		return w
	}
	return h
}
