package tokensaver

import (
	"regexp"
	"strconv"
)

const minBase64Run = 512

var (
	// reDataURLBase64 matches a base64 run behind a data-URI prefix; the
	// prefix is kept so the model can still tell what the blob was.
	// [A-Za-z0-9+/]{512,}={0,2} is spelled with the same threshold.
	reDataURLBase64 = regexp.MustCompile(`data:([a-zA-Z0-9.+-]+);base64,([A-Za-z0-9+/]{` + strconv.Itoa(minBase64Run) + `,}={0,2})`)
	// reBase64Run matches a bare base64 run anywhere in the text.
	reBase64Run = regexp.MustCompile(`[A-Za-z0-9+/]{` + strconv.Itoa(minBase64Run) + `,}={0,2}`)
)

func collapseBase64Blobs(s string) (string, bool) {
	if !reBase64Run.MatchString(s) {
		return s, false
	}
	out := reDataURLBase64.ReplaceAllStringFunc(s, func(m string) string {
		sub := reDataURLBase64.FindStringSubmatch(m)
		return "data:" + sub[1] + ";base64,… (" + strconv.Itoa(len(sub[2])) + " base64 chars elided)"
	})
	out = reBase64Run.ReplaceAllStringFunc(out, func(m string) string {
		return "… (" + strconv.Itoa(len(m)) + " base64 chars elided)"
	})
	if len(out) >= len(s) {
		return s, false
	}
	return out, true
}
