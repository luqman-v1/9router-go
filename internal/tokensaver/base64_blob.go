package tokensaver

import (
	"regexp"
	"strconv"
)

// minBase64Run is the shortest base64 run the filter rewrites. Runs shorter
// than this are JWTs, short tokens and ids the model may need to inspect
// verbatim, so they always pass through untouched.
const minBase64Run = 512

var (
	// reDataURLBase64 matches a base64 run behind a data-URI prefix; the
	// prefix is kept so the model can still tell what the blob was.
	// [A-Za-z0-9+/]{512,}={0,2} is spelled with the same threshold.
	reDataURLBase64 = regexp.MustCompile(`data:([a-zA-Z0-9.+-]+);base64,([A-Za-z0-9+/]{` + strconv.Itoa(minBase64Run) + `,}={0,2})`)
	// reBase64Run matches a bare base64 run anywhere in the text.
	reBase64Run = regexp.MustCompile(`[A-Za-z0-9+/]{` + strconv.Itoa(minBase64Run) + `,}={0,2}`)
)

// collapseBase64Blobs rewrites every run of >=512 base64 characters to an
// elision marker, keeping a data:<mime>;base64, prefix when one is present:
//
//	data:image/png;base64,… (40000 base64 chars elided)
//
// The rewrite is a mid-line edit, so it composes with the isStructuredOutput
// guard instead of sitting behind it: the guard decides whether a LINE filter
// may apply, and this replacement keeps a JSON document parseable either way
// (the marker carries no quote and no backslash).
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
