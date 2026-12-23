package executor

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
)

var (
	geminiWebRotatePostURL = "https://accounts.google.com/RotateCookies"
	// geminiWebRotatePageURL is the page the browser's own iframe loads. Its
	// body carries the rotation id and the interval the site wants, and the
	// renew request follows it.
	geminiWebRotatePageURL = "https://accounts.google.com/RotateCookiesPage?og_pid=658&rot=3&origin=https%3A%2F%2Fgemini.google.com&exp_id=0"
	// geminiWebRotateOrigin is the site the endpoints belong to. The renewal
	// request names it as its origin and refers to its page, because a
	// request that named the chat site while posting to accounts.google.com
	// is not a request the site made.
	geminiWebRotateOrigin = "https://accounts.google.com"
)

const geminiWebRotateSentinel = `[000,"-0000000000000000000"]`

const geminiWebRotateMinInterval = 60 * time.Second

const geminiWebRotateDefaultInterval = 9 * time.Minute

const geminiWebRotateMaxInterval = time.Hour

var geminiWebRotateInitRe = regexp.MustCompile(`init\('([^']{4,64})'\s*,\s*([0-9.]+)\s*,[^)]*?([0-9.]+)\s*\)`)

type geminiWebRotateResult struct {
	// Status is the status the site answered with, 0 when no call was made.
	Status int
	// Rotated reports whether the site issued a new cookie.
	Rotated bool
	// Cookie is the credential after the rotation.
	Cookie string
	// NextInterval is when the next rotation should run.
	NextInterval time.Duration
}

func geminiWebRotate(ctx context.Context, session *geminiWebSession, credential string) geminiWebRotateResult {
	result := geminiWebRotateResult{Cookie: credential, NextInterval: geminiWebRotateDefaultInterval}
	if session == nil || session.stealth == nil {
		return result
	}
	stack := session.stealth

	// The rotation endpoints live on accounts.google.com, so the session's
	// cookies have to travel there. The jar is per-host, so they are copied
	// rather than looked up.
	stack.shareCredentialTo(geminiWebRotatePostURL)

	status, setCookies, err := stack.postRotate(ctx, geminiWebRotatePostURL, geminiWebRotateSentinel)
	if err != nil {
		return result
	}
	result.Status = status
	merged, changed := geminiWebAbsorbSetCookies(credential, setCookies)
	if changed {
		result.Cookie = merged
		result.Rotated = true
	}
	if status == http.StatusOK && result.Rotated {
		return result
	}

	// The sentinel path did not renew anything. The iframe path is the site's
	// own fallback, and it also carries the interval the site wants.
	pageStatus, pageCookies, pageBody, pageErr := stack.getRotatePage(ctx)
	if pageErr != nil {
		return result
	}
	if result.Status == 0 {
		result.Status = pageStatus
	}
	if merged, changed := geminiWebAbsorbSetCookies(result.Cookie, pageCookies); changed {
		result.Cookie = merged
		result.Rotated = true
	}
	if pageStatus != http.StatusOK {
		return result
	}
	rotationID, interval, ok := geminiWebParseRotatePage(pageBody)
	if !ok {
		return result
	}
	if interval > 0 {
		result.NextInterval = geminiWebClampRotateInterval(interval)
	}
	body := fmt.Sprintf("[658,%q]", rotationID)
	status, setCookies, err = stack.postRotate(ctx, geminiWebRotatePostURL, body)
	if err != nil {
		return result
	}
	result.Status = status
	if merged, changed := geminiWebAbsorbSetCookies(result.Cookie, setCookies); changed {
		result.Cookie = merged
		result.Rotated = true
	}
	return result
}

func geminiWebParseRotatePage(body string) (string, time.Duration, bool) {
	match := geminiWebRotateInitRe.FindStringSubmatch(body)
	if len(match) < 4 {
		return "", 0, false
	}
	interval := time.Duration(0)
	if seconds, err := strconv.ParseFloat(match[3], 64); err == nil {
		interval = time.Duration(seconds) * time.Second
	}
	return match[1], interval, true
}

func geminiWebClampRotateInterval(interval time.Duration) time.Duration {
	if interval <= 0 {
		return geminiWebRotateDefaultInterval
	}
	if interval < geminiWebRotateMinInterval {
		return geminiWebRotateMinInterval
	}
	if interval > geminiWebRotateMaxInterval {
		return geminiWebRotateMaxInterval
	}
	return interval
}

func geminiWebAbsorbSetCookies(cookie string, setCookies []*fhttp.Cookie) (string, bool) {
	if len(setCookies) == 0 {
		return cookie, false
	}
	values := map[string]string{}
	order := []string{}
	for _, part := range strings.Split(cookie, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found || strings.TrimSpace(name) == "" {
			continue
		}
		name = strings.TrimSpace(name)
		if _, seen := values[name]; !seen {
			order = append(order, name)
		}
		values[name] = strings.TrimSpace(value)
	}
	changed := false
	for _, issued := range setCookies {
		name := strings.TrimSpace(issued.Name)
		if name == "" {
			continue
		}
		if geminiWebCookieDeleted(issued) {
			if _, present := values[name]; present {
				delete(values, name)
				if geminiWebSessionCarryingCookies[name] {
					changed = true
				}
			}
			continue
		}
		if existing, present := values[name]; !present || existing != issued.Value {
			if geminiWebSessionCarryingCookies[name] {
				changed = true
			}
		}
		if _, present := values[name]; !present {
			order = append(order, name)
		}
		values[name] = issued.Value
	}
	if !changed {
		return cookie, false
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		value, present := values[name]
		if !present {
			continue
		}
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "; "), true
}

func geminiWebCookieDeleted(cookie *fhttp.Cookie) bool {
	if cookie.MaxAge < 0 {
		return true
	}
	if strings.TrimSpace(cookie.Value) == "" {
		return true
	}
	if !cookie.Expires.IsZero() && !cookie.Expires.After(time.Now()) {
		return true
	}
	return false
}
