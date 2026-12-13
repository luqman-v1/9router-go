package dashboard

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/samber/lo"
)

// miniMaxCodeHTTPError is one signed account-API call answered with a
// non-200 status other than the 401/403 sign-in refusal. It carries the
// reply's own words (bounded, token-masked) so a failure says what
// MiniMax answered instead of only the status — the international
// check-in's HTTP 500 reached operators as a bare "check-in: HTTP 500"
// whose body named neither the cause nor the failing call (magpie
// plugins#2326). The 5xx subset is what the check-in retry keys on.
type miniMaxCodeHTTPError struct {
	status int
	what   string
	reply  string
}

func (e *miniMaxCodeHTTPError) Error() string {
	if e.reply != "" {
		return fmt.Sprintf("%s: HTTP %d: %s", e.what, e.status, e.reply)
	}
	return fmt.Sprintf("%s: HTTP %d", e.what, e.status)
}

// miniMaxCodeIs5xx reports whether err is a MiniMax account-API 5xx — a
// transient server answer worth retrying, never a refusal or a 4xx.
func miniMaxCodeIs5xx(err error) bool {
	var he *miniMaxCodeHTTPError
	return errors.As(err, &he) && he.status >= 500 && he.status <= 599
}

var (
	miniMaxCodeBearerRe = regexp.MustCompile(`(?i)\b(bearer)\s+\S+`)
	miniMaxCodeJWTRe    = regexp.MustCompile(`eyJ[\w-]{6,}\.[\w-]{6,}\.[\w-]*`)
	miniMaxCodeScriptRe = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	miniMaxCodeStyleRe  = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	miniMaxCodeTagRe    = regexp.MustCompile(`<[^>]*>`)
	miniMaxCodeWSRe     = regexp.MustCompile(`\s+`)
)

const miniMaxCodeReplyMaxRunes = 200

// miniMaxCodeReplyExcerpt renders one account-API reply as a short, safe
// line for an error: the JSON error/message fields when the body has
// any, else its first words with tags and whitespace gone. Only the
// reply goes in — never the request — and a token-like run in the reply
// is masked. The result is at most ~200 runes.
func miniMaxCodeReplyExcerpt(body []byte, access string) string {
	raw := strings.TrimSpace(string(body))
	if raw == "" {
		return "an empty reply"
	}
	if len(raw) > 16384 {
		raw = strings.ToValidUTF8(raw[:16384], "")
	}
	out := miniMaxCodeJSONReplyText(raw)
	if out == "" {
		out = miniMaxCodePlainReplyText(raw)
	}
	if len(access) >= 8 {
		out = strings.ReplaceAll(out, access, "…")
	}
	out = miniMaxCodeJWTRe.ReplaceAllString(out, "…")
	out = miniMaxCodeBearerRe.ReplaceAllString(out, "$1 …")
	if out == "" {
		return "an empty reply"
	}
	if r := []rune(out); len(r) > miniMaxCodeReplyMaxRunes {
		out = strings.TrimSpace(string(r[:miniMaxCodeReplyMaxRunes])) + "…"
	}
	return out
}

func miniMaxCodePlainReplyText(raw string) string {
	head := raw
	if strings.HasPrefix(head, "<") {
		head = miniMaxCodeStyleRe.ReplaceAllString(head, " ")
		head = miniMaxCodeScriptRe.ReplaceAllString(head, " ")
		head = miniMaxCodeTagRe.ReplaceAllString(head, " ")
	}
	return strings.TrimSpace(miniMaxCodeWSRe.ReplaceAllString(head, " "))
}

// miniMaxCodeJSONReplyText reads the error words a JSON reply carries:
// string `error`, an `error` object's message/code, the top-level
// message fields, and base_resp/statusInfo. "" when it carries none.
func miniMaxCodeJSONReplyText(raw string) string {
	env := usageJSON([]byte(raw))
	if env == nil {
		return ""
	}
	var parts []string
	add := func(label, v string) {
		if v == "" {
			return
		}
		if label != "" {
			v = label + " " + v
		}
		if !lo.Contains(parts, v) {
			parts = append(parts, v)
		}
	}
	codeOf := func(m map[string]any) string {
		return firstNonEmptyStr(
			miniMaxCodeReplyCode(m["code"]), miniMaxCodeReplyCode(m["status_code"]),
			miniMaxCodeReplyCode(m["error_code"]))
	}
	switch errVal := env["error"].(type) {
	case string:
		add("error", miniMaxCodeCollapseWS(errVal))
	case map[string]any:
		add("error", miniMaxCodeCollapseWS(firstNonEmptyStr(usageStr(errVal["message"]), usageStr(errVal["msg"]))))
		add("code", codeOf(errVal))
	}
	add("", miniMaxCodeCollapseWS(firstNonEmptyStr(
		usageStr(env["message"]), usageStr(env["msg"]),
		usageStr(env["error_description"]), usageStr(env["error_msg"]))))
	add("code", codeOf(env))
	if br := nestedMap(env, "base_resp"); br != nil {
		add("", miniMaxCodeCollapseWS(firstNonEmptyStr(
			usageStr(br["message"]), usageStr(br["msg"]), usageStr(br["status_msg"]))))
		add("code", codeOf(br))
	}
	if si := nestedMap(env, "statusInfo"); si != nil {
		add("", miniMaxCodeCollapseWS(firstNonEmptyStr(usageStr(si["message"]), usageStr(si["msg"]))))
		add("code", codeOf(si))
	}
	return strings.Join(parts, "; ")
}

func miniMaxCodeCollapseWS(s string) string {
	return strings.TrimSpace(miniMaxCodeWSRe.ReplaceAllString(s, " "))
}

func miniMaxCodeReplyCode(v any) string {
	if s := strings.TrimSpace(usageStr(v)); s != "" {
		if s == "0" {
			return ""
		}
		return s
	}
	n, ok := usageFiniteNum(v)
	if !ok || n == 0 {
		return ""
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}
