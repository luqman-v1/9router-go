package tunnel

import (
	"bufio"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"9router/proxy/internal/log"
)

// SpawnOptions describes one cloudflared invocation.
type SpawnOptions struct {
	// QuickTunnel runs `tunnel --url <origin>` with no account. NamedTunnel
	// runs `tunnel run --token <token>` against a pre-created tunnel.
	QuickTunnel bool
	Token       string
	Origin      string // http://127.0.0.1:<port> for quick tunnels
	Protocol    string // http2 | quic | auto
	ConfigPath  string // quick-tunnel config placeholder
	OnURL       func(url string)
}

// SpawnResult reports the child and, for a quick tunnel, the URL it was
// assigned. A named tunnel has no URL to discover: the operator's DNS already
// points at it.
type SpawnResult struct {
	Cmd       *exec.Cmd
	TunnelURL string
}

// spawnCloudflared starts cloudflared detached from the caller's request.
//
// Detachment is the whole point: the HTTP request that enabled the tunnel
// finishes, the browser tab closes, the dashboard restarts — the tunnel must
// survive all three. exec.Command (not CommandContext) is what makes that
// possible, and it is why the PID file exists.
func spawnCloudflared(bin string, opts SpawnOptions) (*SpawnResult, error) {
	// Start from a clean buffer so a mismatch detected later belongs to this
	// connector, not to the one a previous enable left behind.
	outputTail.reset()

	args := buildArgs(opts)
	//nolint:noctx // deliberate: the tunnel must outlive the request that
	// created it. Binding it to a request context would kill cloudflared the
	// moment the operator closed the dashboard tab.
	cmd := exec.Command(bin, args...) //nolint:gosec // bin resolved from PATH or the data dir
	cmd.Dir = os.TempDir()
	configureDetached(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("tunnel.spawnCloudflared: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("tunnel.spawnCloudflared: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		log.Error("tunnel", "cloudflared failed to start", "bin", bin, "error", err)
		return nil, fmt.Errorf("tunnel.spawnCloudflared: start: %w", err)
	}
	log.Info("tunnel", "cloudflared started", "pid", cmd.Process.Pid, "args", strings.Join(args, " "))
	if err := SavePID(cmd.Process.Pid); err != nil {
		// A tunnel that is up but unrecorded cannot be found again, so the
		// spawn is treated as failed rather than left to leak.
		killProcess(cmd.Process.Pid)
		return nil, fmt.Errorf("tunnel.spawnCloudflared: record pid: %w", err)
	}

	// Reap the child so it does not linger as a zombie once it exits.
	//
	// This must run concurrently with the quick-tunnel await below, not after
	// it: ProcessState is only set by Wait, and the poll inside
	// awaitQuickTunnelURL reads it to fail fast on a connector that died
	// before assigning a URL. A reaper started after the await let every dead
	// connector block the full 90s budget. The pipes keep draining — Wait
	// closes them at exit, ending the scan goroutines. Wait is the only
	// writer of cmd.ProcessState, so the reaper publishes the settled state
	// through an atomic and the poll reads that instead of the field.
	var reapedState atomic.Pointer[os.ProcessState]
	go func() {
		_ = cmd.Wait()
		reapedState.Store(cmd.ProcessState)
	}()

	res := &SpawnResult{Cmd: cmd}

	if opts.QuickTunnel {
		url, err := awaitQuickTunnelURL(cmd, stdout, stderr, &reapedState, opts.OnURL)
		if err != nil {
			killProcess(cmd.Process.Pid)
			_ = ClearPID(cmd.Process.Pid)
			return nil, err
		}
		res.TunnelURL = url
	} else {
		// A named tunnel has no URL to discover in its output, but its output
		// is still the only record of why a connector failed. Discarding it —
		// as this branch once did — left a bad token, an unrouted hostname and
		// a blocked port all producing the same silence, and the operator got
		// a health-check timeout with nothing to act on.
		//
		// The output is forwarded to the console log rather than parsed: a
		// named tunnel's readiness is the operator's hostname answering, which
		// the caller's health probe confirms.
		go drainToLog(io.TeeReader(stdout, outputTail))
		go drainToLog(io.TeeReader(stderr, outputTail))
	}

	return res, nil
}

// outputTail keeps the most recent cloudflared output for the whole package.
//
// It is shared rather than per-spawn because the failure that needs diagnosing
// happens after the spawn has returned: the health check is waiting on a
// hostname, and the only record of why the origin is unreachable is in the
// connector's output. A per-spawn buffer would be out of scope by then.
var outputTail = &tailBuffer{limit: 32 * 1024}

// tailBuffer is a bounded, concurrency-safe record of recent output.
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = t.buf[len(t.buf)-t.limit:]
	}
	return len(p), nil
}

// snapshot returns a copy of the retained output. A copy so the caller reads a
// stable view while the connector keeps appending.
func (t *tailBuffer) snapshot() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func (t *tailBuffer) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = nil
}

// originMismatch describes a connector whose ingress rule points somewhere this
// gateway is not listening. It is the failure a health-check timeout cannot
// distinguish from a dead tunnel, and it is common enough to name explicitly:
// a tunnel created in the Cloudflare dashboard keeps whatever origin it was
// given, which is usually the port of whatever the operator ran before.
type originMismatch struct {
	// Configured is the origin the connector reports it is dialing.
	Configured string
	// Expected is the port this gateway actually listens on.
	Expected int
}

// detectOriginMismatch reads the connector's recent output and reports an
// origin that does not match this gateway's port.
//
// The signal is the pair cloudflared prints when it cannot reach the origin:
// `originService=http://localhost:20128` alongside a refused dial. Matching on
// the origin service alone is enough, because a connector that is reaching its
// origin does not print it.
func detectOriginMismatch(output string, expectedPort int) (originMismatch, bool) {
	if output == "" || expectedPort <= 0 {
		return originMismatch{}, false
	}
	for line := range strings.SplitSeq(output, "\n") {
		idx := strings.Index(line, "originService=")
		if idx < 0 {
			continue
		}
		field := line[idx+len("originService="):]
		// The field runs to the next space, or to the end of the line.
		if end := strings.IndexAny(field, " \t\r"); end >= 0 {
			field = field[:end]
		}
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		u, err := neturl.Parse(field)
		if err != nil {
			continue
		}
		port := u.Port()
		if port == "" {
			// An origin with no port is 80 or 443, neither of which is this
			// gateway's default, so it is still a mismatch worth reporting.
			continue
		}
		if port != strconv.Itoa(expectedPort) {
			return originMismatch{Configured: field, Expected: expectedPort}, true
		}
	}
	return originMismatch{}, false
}

// drainToLog forwards a cloudflared pipe to the console log, line by line.
//
// It is a drain as well as a logger: a pipe nobody reads fills its buffer and
// blocks the child, which would stall a named tunnel with no error to show for
// it. Only lines that carry a recognisable severity are kept, so a chatty
// connector does not flood the console with its periodic stats.
func drainToLog(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		switch {
		case strings.Contains(line, "ERR"), strings.Contains(line, "error"):
			log.Error("cloudflared", line)
		case strings.Contains(line, "WRN"), strings.Contains(line, "failed"):
			log.Warn("cloudflared", line)
		default:
			log.Debug("cloudflared", line)
		}
	}
}

// extractConnectorToken pulls a tunnel token out of whatever the operator
// pasted.
//
// The Cloudflare dashboard's install command is what people copy, because it is
// what the page puts in front of them:
//
//	cloudflared.exe service install eyJhIjoi...
//
// Pasted whole, that arrives as one string and `--token` receives all of it,
// which cloudflared rejects as a malformed token. The token itself is a
// base64url JWT — three dot-separated segments starting "eyJ" — so it is
// recognisable wherever it appears in the input, and the rest is discarded.
func extractConnectorToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Already a bare token: nothing to strip.
	if !strings.ContainsAny(raw, " \t\r\n") {
		return raw
	}
	for _, field := range strings.Fields(raw) {
		if isConnectorToken(field) {
			return field
		}
	}
	// No recognisable token in the input. Returning it unchanged lets
	// cloudflared reject it with its own message, which names the real problem
	// better than a guess would.
	return raw
}

// isConnectorToken reports whether s looks like a Cloudflare connector token.
//
// The token is a base64url blob, and it is not always a JWT: the tokens the
// dashboard issues for tunnels created through the API carry no dots at all,
// while the ones from a manually created tunnel do. Requiring the three-segment
// JWT shape would reject the former, so the check is on the alphabet and the
// length instead — both of which every connector token satisfies and no
// ordinary command word does.
func isConnectorToken(s string) bool {
	// A real token is long; "install", "service" and "run" are not.
	if len(s) < 40 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// buildArgs assembles the cloudflared command line.
func buildArgs(opts SpawnOptions) []string {
	if !opts.QuickTunnel {
		return []string{
			"tunnel", "run",
			"--dns-resolver-addrs", "1.1.1.1:53",
			"--token", extractConnectorToken(opts.Token),
		}
	}
	args := []string{
		"tunnel",
		"--url", opts.Origin,
		"--no-autoupdate",
		"--retries", "99",
	}
	if opts.ConfigPath != "" {
		args = append(args, "--config", opts.ConfigPath)
	}
	if opts.Protocol != "" {
		args = append(args, "--protocol", opts.Protocol)
	}
	return args
}

// quickTunnelTimeout bounds how long cloudflared gets to print its URL. The
// upstream Node implementation waits 90s; the same budget applies here.
const quickTunnelTimeout = 90 * time.Second

// awaitQuickTunnelURL reads cloudflared's output until the assigned
// trycloudflare.com hostname appears.
//
// Both pipes are read in their own goroutine. cloudflared writes its banner
// and diagnostics to stderr and the URL line to stdout, and a pipe nobody
// drains fills its buffer and blocks the child — which would deadlock the
// spawn with no error to show for it.
//
// reaped carries the ProcessState the concurrent reaper settled on; reading
// the cmd.ProcessState field here would race with cmd.Wait.
func awaitQuickTunnelURL(cmd *exec.Cmd, stdout, stderr io.Reader, reaped *atomic.Pointer[os.ProcessState], onURL func(string)) (string, error) {
	urlCh := make(chan string, 1)

	// logTail keeps the last of cloudflared's output so a timeout can report
	// what the process actually said instead of an empty string.
	var mu sync.Mutex
	var logTail string
	keep := func(chunk string) {
		mu.Lock()
		defer mu.Unlock()
		logTail = (logTail + chunk)
		if len(logTail) > 4000 {
			logTail = logTail[len(logTail)-4000:]
		}
	}
	tail := func() string {
		mu.Lock()
		defer mu.Unlock()
		if logTail == "" {
			return "(no output)"
		}
		return logTail
	}

	scan := func(r io.Reader) {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				keep(chunk)
				if url := extractQuickTunnelURL(chunk); url != "" {
					select {
					case urlCh <- url:
					default:
					}
				}
			}
			if err != nil {
				return
			}
		}
	}
	go scan(stdout)
	go scan(stderr)

	var firstURL string
	timer := time.NewTimer(quickTunnelTimeout)
	defer timer.Stop()

	for {
		select {
		case url := <-urlCh:
			if firstURL == "" {
				firstURL = url
				log.Info("tunnel", "quick tunnel URL assigned", "url", url)
				// The first URL resolves this call; later ones arrive as
				// reconnect notifications and must not block the return.
				go watchURLChange(urlCh, onURL)
				return firstURL, nil
			}
		case <-timer.C:
			killProcess(cmd.Process.Pid)
			log.Error("tunnel", "no tunnel URL assigned within budget", "budgetSec", int(quickTunnelTimeout.Seconds()), "lastOutput", tail())
			return "", fmt.Errorf("tunnel.awaitQuickTunnelURL: no tunnel URL within %ds. Last output: %s", quickTunnelTimeout/time.Second, tail())
		case <-time.After(50 * time.Millisecond):
			if st := reaped.Load(); st != nil && st.Exited() {
				log.Error("tunnel", "cloudflared exited before assigning a URL", "lastOutput", tail())
				return "", fmt.Errorf("tunnel.awaitQuickTunnelURL: cloudflared exited before assigning a URL. Last output: %s", tail())
			}
		}
	}
}

// watchURLChange forwards a rotated quick-tunnel URL to the caller. A quick
// tunnel's hostname changes when cloudflared reconnects to a different edge,
// and the registered URL must follow it or the public URL goes stale.
func watchURLChange(urlCh <-chan string, onURL func(string)) {
	for url := range urlCh {
		if onURL != nil {
			onURL(url)
		}
	}
}

// extractQuickTunnelURL finds the tunnel hostname in a chunk of cloudflared
// output.
//
// The output also names api.trycloudflare.com, which is the control-plane host
// and not the tunnel endpoint. Matching it would register a URL that answers
// nothing. The last non-api match wins, because cloudflared prints the
// candidate URL before it confirms the connection.
func extractQuickTunnelURL(s string) string {
	var last string
	rest := s
	for {
		idx := strings.Index(rest, "https://")
		if idx < 0 {
			break
		}
		rest = rest[idx+len("https://"):]
		end := strings.IndexAny(rest, " \t\r\n\"'`,;)")
		host := rest
		if end >= 0 {
			host = rest[:end]
		}
		if strings.HasSuffix(host, ".trycloudflare.com") && host != "api.trycloudflare.com" {
			last = "https://" + host
		}
	}
	return last
}
