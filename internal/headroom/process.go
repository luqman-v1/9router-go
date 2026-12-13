package headroom

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/atomicfile"
	"9router/proxy/internal/constants"
	"9router/proxy/internal/log"
	"9router/proxy/internal/proc"
)

// StartupTimeout is how long start waits for the proxy to stay up.
const StartupTimeout = 8 * time.Second

var (
	ErrNotInstalled    = errors.New("Headroom CLI not installed")
	ErrNoPython        = errors.New("Python >= 3.10 not found")
	ErrInvalidExtras   = errors.New("No valid extras to remove")
	ErrInstallFailed   = errors.New("pip install exited with an error")
	ErrUninstallFailed = errors.New("pip uninstall exited with an error")
	ErrStopFailed      = errors.New("Failed to stop headroom proxy")
	ErrEarlyExit       = errors.New("headroom proxy exited during startup")
)

// CodeOf maps a headroom error to the dashboard's error-code string.
func CodeOf(err error) string {
	switch {
	case errors.Is(err, ErrNotInstalled):
		return "NOT_INSTALLED"
	case errors.Is(err, ErrNoPython):
		return "NO_PYTHON"
	case errors.Is(err, ErrInvalidExtras):
		return "INVALID_EXTRAS"
	case errors.Is(err, ErrInstallFailed):
		return "INSTALL_FAILED"
	case errors.Is(err, ErrUninstallFailed):
		return "UNINSTALL_FAILED"
	case errors.Is(err, ErrStopFailed):
		return "STOP_FAILED"
	case errors.Is(err, ErrEarlyExit):
		return "EARLY_EXIT"
	}
	return ""
}

func headroomDir(dataDir string) string {
	return filepath.Join(dataDir, "headroom")
}

func pidFile(dataDir string) string {
	return filepath.Join(headroomDir(dataDir), "proxy.pid")
}

// The pid file carries the image of the headroom proxy process alongside its
// PID, on one line:
//
//	20130 /home/user/.local/bin/headroom
//
// A bare PID is not a claim on the proxy: the OS recycles those numbers, so a
// file left behind by a proxy that exited can name an unrelated program by the
// time `stop` runs, and Terminate would signal that stranger. The image is
// read from the spawned child at start time — a pip/uv console script execs
// its interpreter, and only the live image can tie the PID to this proxy — and
// it stops matching the moment the PID lands on something else. A claim with no
// image (a bare number an older build wrote) cannot be verified, so an
// unverifiable claim is not a running proxy: nothing is signalled on its word.
const pidFieldSep = " "

// pidClaim is what proxy.pid asserts. A zero exePath is a bare number: it still
// parses, but it cannot be verified.
type pidClaim struct {
	pid     int
	exePath string
}

// parseProxyClaim reads the on-disk line: PID, then optionally the executable,
// tolerating the bare-number form an older build wrote. The separator is the
// first space or tab so a path with spaces survives.
func parseProxyClaim(raw string) pidClaim {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return pidClaim{}
	}
	if nl := strings.IndexAny(trimmed, "\r\n"); nl >= 0 {
		trimmed = strings.TrimSpace(trimmed[:nl])
	}
	pidStr := trimmed
	var exePath string
	if idx := strings.IndexAny(trimmed, " 	"); idx >= 0 {
		pidStr = trimmed[:idx]
		exePath = strings.TrimSpace(trimmed[idx+1:])
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		return pidClaim{}
	}
	return pidClaim{pid: pid, exePath: exePath}
}

// owner reports whether the process behind this claim is still this proxy:
// alive, and running the image the claim recorded. A claim whose image cannot
// be read is unverifiable, never a match.
func (c pidClaim) owner() bool {
	if c.pid <= 0 || c.exePath == "" {
		return false
	}
	if !proc.Alive(c.pid) {
		return false
	}
	exe, err := proc.Executable(c.pid)
	if err != nil {
		return false
	}
	return exe == c.exePath || resolvedProxyPath(exe) == resolvedProxyPath(c.exePath)
}

// resolvedProxyPath expands symlinks on whichever side the filesystem allows
// it; a path that no longer exists cannot be expanded on either, so it compares
// as itself.
func resolvedProxyPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// GetManagedPid returns the PID of the proxy this server started, or 0.
//
// The pid file is a claim, not a fact: the PID must still be alive *and* still
// be running the executable the claim recorded. A file naming an unrelated
// process (a recycled PID) and a bare-number file from an older build both
// read as 0 — an unverified claim is not a running proxy — and the file is
// removed so the next command starts from a clean slate.
func GetManagedPid(dataDir string) int {
	data, err := os.ReadFile(pidFile(dataDir))
	if err != nil {
		return 0
	}
	c := parseProxyClaim(string(data))
	if c.pid == 0 {
		return 0
	}
	if !c.owner() {
		clearPid(dataDir)
		return 0
	}
	return c.pid
}

// writePid records the running proxy PID and the image it runs. A bare number
// is written when the child's image could not be read at spawn time: an
// unverifiable claim, which stop then refuses rather than guessing.
func writePid(dataDir string, pid int, exePath string) error {
	if err := os.MkdirAll(headroomDir(dataDir), constants.FilePermDir); err != nil {
		return err
	}
	line := strconv.Itoa(pid)
	if exePath != "" {
		line += pidFieldSep + exePath
	}
	return atomicfile.WriteFile(pidFile(dataDir), []byte(line), constants.FilePermFile)
}

func clearPid(dataDir string) {
	os.Remove(pidFile(dataDir))
}

// StartResult reports the outcome of starting the proxy.
type StartResult struct {
	PID            int  `json:"pid"`
	AlreadyRunning bool `json:"alreadyRunning"`
}

// StopResult reports the outcome of stopping the proxy.
type StopResult struct {
	Stopped bool   `json:"stopped"`
	Reason  string `json:"reason,omitempty"`
	PID     int    `json:"pid,omitempty"`
}

// StartHeadroomProxy spawns `headroom proxy` detached with stdio → proxy.log,
// writes its PID, then waits up to 8s for it to stay up (early exit = failure).
func StartHeadroomProxy(dataDir string, port int, codeAware, kompress bool) (StartResult, error) {
	if port <= 0 || port >= 65536 {
		port = DefaultPort
	}
	binary := FindHeadroomBinary()
	if binary == "" {
		return StartResult{}, ErrNotInstalled
	}
	if pid := GetManagedPid(dataDir); pid > 0 {
		return StartResult{PID: pid, AlreadyRunning: true}, nil
	}
	if err := os.MkdirAll(headroomDir(dataDir), constants.FilePermDir); err != nil {
		return StartResult{}, fmt.Errorf("create headroom dir: %w", err)
	}
	logFile := filepath.Join(headroomDir(dataDir), "proxy.log")
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, constants.FilePermFile)
	if err != nil {
		return StartResult{}, fmt.Errorf("open proxy.log: %w", err)
	}

	args := []string{"proxy", "--port", strconv.Itoa(port)}
	if codeAware {
		args = append(args, "--code-aware")
	}
	if !kompress {
		args = append(args, "--disable-kompress")
	}

	cmd := exec.Command(binary, args...)
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.SysProcAttr = proc.Detached() // detached: survives server restart

	if err := cmd.Start(); err != nil {
		f.Close()
		return StartResult{}, fmt.Errorf("spawn headroom proxy: %w", err)
	}
	f.Close() // parent's copy; child holds its own fd after spawn
	pid := cmd.Process.Pid

	// The recorded image is the live process's own, not the path we invoked:
	// a pip/uv console script execs its interpreter, and only the image on disk
	// at stop time ties this PID to this proxy. An unreadable image leaves the
	// claim bare and unverifiable — stop fails closed on it instead of
	// signalling a stranger.
	exePath, exeErr := proc.Executable(pid)
	if exeErr != nil {
		log.Warn("headroom", "cannot read the proxy image at spawn; stop will refuse the pid claim",
			"pid", pid, "error", exeErr)
	}

	if err := writePid(dataDir, pid, exePath); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return StartResult{}, fmt.Errorf("write pid file: %w", err)
	}

	// Wait until the process stays alive briefly (success) or exits fast (failure).
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		clearPid(dataDir)
		code := "0"
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = strconv.Itoa(ee.ExitCode())
			} else {
				code = "unknown"
			}
		}
		return StartResult{}, fmt.Errorf("%w: exited early (code=%s) — see proxy.log", ErrEarlyExit, code)
	case <-time.After(StartupTimeout):
		return StartResult{PID: pid, AlreadyRunning: false}, nil
	}
}

// StopHeadroomProxy asks the proxy to exit, then kills it if it overruns the
// graceful window.
func StopHeadroomProxy(dataDir string) (StopResult, error) {
	pid := GetManagedPid(dataDir)
	if pid == 0 {
		return StopResult{Stopped: false, Reason: "not_running"}, nil
	}
	if !proc.Terminate(pid, 2000) {
		clearPid(dataDir)
		return StopResult{PID: pid}, fmt.Errorf("%w: pid %d did not exit", ErrStopFailed, pid)
	}
	clearPid(dataDir)
	return StopResult{Stopped: true, PID: pid}, nil
}

// RestartHeadroomProxy stops the managed proxy (up to ~3s), then starts fresh.
func RestartHeadroomProxy(dataDir string, port int, codeAware, kompress bool) (StartResult, error) {
	if pid := GetManagedPid(dataDir); pid > 0 {
		proc.Terminate(pid, 3000)
		clearPid(dataDir)
	}
	return StartHeadroomProxy(dataDir, port, codeAware, kompress)
}

func logTail(path string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 15
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// GetHeadroomLogTail returns the last lines of the proxy log.
func GetHeadroomLogTail(dataDir string, maxLines int) string {
	return logTail(filepath.Join(headroomDir(dataDir), "proxy.log"), maxLines)
}

// GetInstallLogTail returns the last lines of the install/uninstall log.
func GetInstallLogTail(dataDir string, maxLines int) string {
	return logTail(filepath.Join(headroomDir(dataDir), "install.log"), maxLines)
}

func filterValidExtras(extras []string) []string {
	var out []string
	for _, e := range extras {
		for _, valid := range CompressionExtras {
			if e == valid {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// runPip runs a python -m pip command with stdio → install.log (truncated) and
// returns its exit code.
func runPip(dataDir, python string, args []string) (int, error) {
	if err := os.MkdirAll(headroomDir(dataDir), constants.FilePermDir); err != nil {
		return -1, err
	}
	logFile := filepath.Join(headroomDir(dataDir), "install.log")
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, constants.FilePermFile)
	if err != nil {
		return -1, err
	}
	defer f.Close()
	cmd := exec.Command(python, args...)
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	err = cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return -1, err
}

// InstallHeadroomExtras installs/upgrades headroom-ai[proxy,<extras>].
func InstallHeadroomExtras(dataDir string, extras []string) (map[string]any, error) {
	requested := filterValidExtras(extras)
	python := FindPython310()
	if python == "" {
		return nil, ErrNoPython
	}
	if FindHeadroomBinary() == "" {
		return nil, ErrNotInstalled
	}
	// Built from a closed set (CompressionExtras) — no shell interpolation.
	extrasList := append([]string{"proxy"}, requested...)
	spec := "headroom-ai[" + strings.Join(extrasList, ",") + "]"
	code, err := runPip(dataDir, python, []string{"-m", "pip", "install", "--upgrade", spec})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%w: exited with code=%d — see headroom/install.log", ErrInstallFailed, code)
	}
	st := GetInstalledHeadroomExtras(python)
	return map[string]any{
		"success":   true,
		"code":      code,
		"spec":      spec,
		"installed": st.Installed,
		"version":   st.Version,
		"extras":    st.Extras,
	}, nil
}

// UninstallHeadroomExtras removes the marker packages of each extra; the base
// headroom-ai/proxy install is never touched.
func UninstallHeadroomExtras(dataDir string, extras []string) (map[string]any, error) {
	requested := filterValidExtras(extras)
	python := FindPython310()
	if python == "" {
		return nil, ErrNoPython
	}
	seen := map[string]bool{}
	for _, e := range requested {
		for _, m := range ExtraMarkers[e] {
			seen[m] = true
		}
	}
	if len(seen) == 0 {
		return nil, ErrInvalidExtras
	}
	remove := make([]string, 0, len(seen))
	for p := range seen {
		remove = append(remove, p)
	}
	sort.Strings(remove) // deterministic order
	code, err := runPip(dataDir, python, append([]string{"-m", "pip", "uninstall", "-y"}, remove...))
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%w: exited with code=%d — see headroom/install.log", ErrUninstallFailed, code)
	}
	st := GetInstalledHeadroomExtras(python)
	return map[string]any{
		"success":   true,
		"code":      code,
		"removed":   remove,
		"installed": st.Installed,
		"version":   st.Version,
		"extras":    st.Extras,
	}, nil
}
