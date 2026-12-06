package executor

import (
	"crypto/rand"
	"encoding/base64"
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

// freebuffEnvFingerprintVersion is the format version the CLI stamps on its
// environment fingerprint. Bump it only when the shape below changes.
const freebuffEnvFingerprintVersion = "v1"

// freebuffEnvFingerprint is the environment fingerprint the CLI sends. It is
// computed once per process: the fields it reports are process-level facts
// (is stdin a TTY, the terminal size, the container runtime), so recomputing
// per request would only produce a different value for the same machine.
var freebuffEnvFingerprint = sync.OnceValue(buildFreebuffEnvFingerprint)

// freebuffTimezone is the resolved IANA timezone. The CLI resolves it the
// same way Go does when TZ is unset.
var freebuffTimezone = sync.OnceValue(resolveFreebuffTimezone)

// resolveFreebuffTimezone returns the IANA zone this process runs in, or an
// empty string when no zone name can be resolved. The CLI omits the header in
// that case rather than send something it cannot resolve.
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

// buildFreebuffEnvFingerprint renders the CLI's "v1;k=v;..." environment
// fingerprint. Every field is a boolean-ish or short token, joined by ";" —
// the same shape the CLI emits.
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

// boolDigit renders a boolean the way the CLI's PJ() helper does: "1" or "0".
func boolDigit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// freebuffTerminalProgram classifies TERM_PROGRAM the way the CLI does:
// a known multiplexer, a known IDE, or "other"/"none".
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

// isCIEnvironment reports the CI flag the CLI derives from CI/GITHUB_ACTIONS.
func isCIEnvironment() bool {
	ci := os.Getenv("CI")
	return ci == "true" || ci == "1" || os.Getenv("GITHUB_ACTIONS") == "true"
}

// freebuffProxyShape classifies the proxy configuration as the CLI does.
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

// freebuffCloudDevEnv classifies the hosted dev environment the CLI detects.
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

// freebuffContainerRuntime classifies the container the process runs in.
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

// freebuffVirtualMachine classifies the VM hypervisor the process runs under.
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

// freebuffClientID mints the per-run identifier the CLI puts in
// codebuff_metadata.client_id. The CLI uses a fresh short random value per
// run, not the account's device fingerprint: the fingerprint is the device
// identity, and reusing it as the run id would collapse every request from
// one account into a single long-lived client — the opposite of what the CLI
// does, and the shape an anti-abuse check flags.
func freebuffClientID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "codebuff-sdk-fallback"
	}
	return hex.EncodeToString(b[:])
}

// freebuffDeviceFingerprint mints the device identity the CLI registers at
// login. The CLI prefers an "enhanced" fingerprint hashed from the machine's
// characteristics and falls back to a short random id; the fallback form is
// reproduced here because the enhanced form requires platform probes that a
// proxy has no business performing.
func freebuffDeviceFingerprint() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "codebuff-cli-fallback"
	}
	return "codebuff-cli-" + base64.RawURLEncoding.EncodeToString(b[:])[:8]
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

// terminalDimension returns the width (index 0) or height (index 1) of the
// terminal attached to the file handle. The CLI reports the terminal size in
// its environment fingerprint as "sz=<cols>x<rows>"; a non-terminal reports 0
// for both, which is what the CLI's own clamp produces.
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
