package browserlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DeepSeekAppURL is the page a sign-in has to reach for the session to be
// established.
const DeepSeekAppURL = "https://chat.deepseek.com/"

const deepSeekHost = "deepseek.com"

// DeepSeekResult is what one DeepSeek sign-in produced.
type DeepSeekResult struct {
	// UserToken is the API credential: the value the site keeps in
	// localStorage under `userToken`.
	UserToken string

	// CookieHeader is the site's own session cookies, as a Cookie header.
	//
	// This includes the WAF's token, which is what the site reads to decide
	// whether a request comes from a browser.
	CookieHeader string

	// UserAgent is the browser's own user agent string.
	UserAgent string
}

// ErrNoDeepSeekSignIn means the browser was open but the sign-in never
// completed.
var ErrNoDeepSeekSignIn = errors.New("the browser window was closed before the DeepSeek sign-in completed")

func browserProfileRoot(binary string) string {
	if strings.Contains(binary, string(os.PathSeparator)+"flatpak"+string(os.PathSeparator)+"exports"+string(os.PathSeparator)) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return os.TempDir()
		}
		return filepath.Join(home, ".cache")
	}
	return os.TempDir()
}

// RunDeepSeek opens a throwaway browser, waits for a DeepSeek sign-in, reads
// the credential out of it, and deletes the browser.
//
// The browser is given a disposable profile of its own and a debugging port
// of its own, and both are removed on the way out. Nothing is left running
// that could rotate the session afterwards: a session taken from a browser
// that keeps running is a session that expires and a sign-out that looks
// unexplained.
func RunDeepSeek(ctx context.Context) (*DeepSeekResult, error) {
	binary := FindBrowser()
	if binary == "" {
		return nil, ErrNoBrowser
	}
	// Same gate as the Gemini launch: the resolved environment decides, so a
	// service-manager gateway on a desktop with a live session is not refused
	// merely for lacking the display variables.
	displayEnv := resolveDisplayEnv()
	if runtime.GOOS == "linux" && !envNamesDisplay(displayEnv) {
		return nil, errors.New("this machine has no display, so the browser cannot be opened; " +
			"use an Incognito window instead and paste the userToken from chat.deepseek.com localStorage")
	}

	profile, err := os.MkdirTemp(browserProfileRoot(binary), "9router-deepseek-login-*")
	if err != nil {
		return nil, fmt.Errorf("create the temporary browser profile: %w", err)
	}
	// The profile holds a signed-in session. Leaving it on disk would leave
	// the credential in a temporary directory nothing cleans up.
	defer func() { _ = os.RemoveAll(profile) }()

	port, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("allocate a debugging port: %w", err)
	}

	command := exec.CommandContext(ctx, binary,
		fmt.Sprintf("--user-data-dir=%s", profile),
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-allow-origins=*",
		"--no-first-run",
		"--no-default-browser-check",
		"--new-window",
		DeepSeekAppURL,
	)
	command.Env = displayEnv
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("open the browser: %w", err)
	}
	// The browser is killed on the way out whatever happens. A browser left
	// running would keep rotating the session it just handed over.
	defer func() {
		if command.Process != nil {
			_ = command.Process.Kill()
			_, _ = command.Process.Wait()
		}
	}()

	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			return nil, ErrNoDeepSeekSignIn
		case <-ticker.C:
			result, ok := readDeepSeekSession(ctx, port)
			if ok {
				return result, nil
			}
		}
	}
}

func readDeepSeekSession(ctx context.Context, port int) (*DeepSeekResult, bool) {
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	userAgent, webSocketURL := browserEndpoint(callCtx, port, DeepSeekAppURL)
	if webSocketURL == "" {
		return nil, false
	}

	cookies, ok := readDeepSeekCookies(callCtx, webSocketURL)
	if !ok {
		return nil, false
	}
	token, ok := readDeepSeekUserToken(callCtx, webSocketURL)
	if !ok {
		return nil, false
	}
	return &DeepSeekResult{
		UserToken:    token,
		CookieHeader: cookies,
		UserAgent:    userAgent,
	}, true
}

func readDeepSeekCookies(ctx context.Context, webSocketURL string) (string, bool) {
	reply, err := cdpCall(ctx, webSocketURL, `{"id":1,"method":"Network.getAllCookies"}`)
	if err != nil {
		return "", false
	}
	// cdpCall already unwraps the protocol's own `result` envelope, so the
	// cookie list is at the top level of what comes back.
	var payload struct {
		Cookies []struct {
			Name   string `json:"name"`
			Value  string `json:"value"`
			Domain string `json:"domain"`
		} `json:"cookies"`
	}
	if err := json.Unmarshal(reply, &payload); err != nil {
		return "", false
	}

	seen := map[string]string{}
	parts := make([]string, 0, 8)
	for _, cookie := range payload.Cookies {
		// Suffix alone would fold lookalike domains (xdeepseek.com) into the
		// replayed header: the boundary dot is what makes it DeepSeek's own.
		host := strings.TrimPrefix(cookie.Domain, ".")
		if host != deepSeekHost && !strings.HasSuffix(host, "."+deepSeekHost) {
			continue
		}
		if cookie.Name == "" || cookie.Value == "" {
			continue
		}
		if _, exists := seen[cookie.Name]; exists {
			continue
		}
		seen[cookie.Name] = cookie.Value
		parts = append(parts, cookie.Name+"="+cookie.Value)
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "; "), true
}

func readDeepSeekUserToken(ctx context.Context, webSocketURL string) (string, bool) {
	// The expression is JS SOURCE, not a JSON value: Runtime.evaluate
	// evaluates what it is given as JavaScript. Marshalling it first would
	// send Chrome a JSON string literal, which it evaluates to the source
	// text itself rather than to the token. The payload below is marshalled
	// as a whole, so a value that needs escaping still cannot break the
	// request.
	expression := `localStorage.getItem("userToken")`
	payload, err := json.Marshal(map[string]any{
		"id":     2,
		"method": "Runtime.evaluate",
		"params": map[string]any{"expression": expression, "returnByValue": true},
	})
	if err != nil {
		return "", false
	}
	reply, err := cdpCall(ctx, webSocketURL, string(payload))
	if err != nil {
		return "", false
	}
	// cdpCall already unwraps the protocol's own `result` envelope, so what
	// comes back is the evaluation's own result: `{"type":…,"value":…}`.
	var evaluated struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(reply, &evaluated); err != nil {
		return "", false
	}
	if len(evaluated.Value) == 0 {
		return "", false
	}
	token := DeepSeekUserTokenFromLocalStorage(string(evaluated.Value))
	if token == "" {
		// The page is on the site but holds no credential: it is an
		// anonymous page, and an anonymous page is not a sign-in.
		return "", false
	}
	return token, true
}

// DeepSeekUserTokenFromLocalStorage normalizes a stored credential.
//
// The site stores the token as a JSON object — `{"value":"…","__version":"0"}`
// — and a value that carries a null in it is a page that is not signed in.
// A value copied out of DevTools is sometimes copied as the JSON-encoded
// string instead. Every spelling is accepted here, because the difference
// is a detail of how the value was read and not a difference of credential.
func DeepSeekUserTokenFromLocalStorage(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var stored struct {
			Value *string `json:"value"`
		}
		if err := json.Unmarshal([]byte(trimmed), &stored); err != nil {
			return ""
		}
		// A stored null is the site saying "no credential here", which is
		// what an unsigned-in page holds.
		if stored.Value == nil {
			return ""
		}
		return strings.TrimSpace(*stored.Value)
	}
	if !strings.HasPrefix(trimmed, "\"") {
		return trimmed
	}
	var value string
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return trimmed
	}
	return strings.TrimSpace(value)
}
