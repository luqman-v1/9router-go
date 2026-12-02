package translator

import (
	"regexp"
	"strings"
)

// Markdown boundary hold-back for streaming text deltas.
//
// Upstream SSE chunks can split in the middle of a Markdown token such as a
// fenced code block opener (```lang) or a bold marker (**). Emitting those
// partial tokens as separate response.output_text.delta events makes clients
// render broken Markdown until the next delta arrives. holdMarkdownBoundary
// defers a trailing *incomplete* opener to the next chunk so the token is
// emitted in one piece.
//
// This is a bounded port of the opener-context rules in upstream OmniRoute
// open-sse/translator/helpers/markdownBoundary.ts (332e93b95, secondary prior
// art): 1-2 trailing backticks (inline-code opener) or 1-3 trailing asterisks
// in an opener context are held; a plain "```" closing fence is emitted so it
// is not glued to the following text.
//
// Every held suffix is bounded by maxMarkdownHold: an inline/asterisk run
// longer than the cap is emitted (it is a complete run, not a split opener),
// and a fence-info run longer than the cap emits its overflow and holds only
// the trailing maxMarkdownHold chars, so the buffer cannot grow without bound
// on a provider that streams a long unbroken info string.
//
// shortcut: opener-context only (no escaped-backtick state). Upgrade to the
// full scanBacktickState port if a provider needs split escaped-backtick
// handling.

const maxMarkdownHold = 3

var (
	mdBacktickRun  = regexp.MustCompile("`+")
	mdAsteriskRun  = regexp.MustCompile(`\*+`)
	mdAlnumBefore  = regexp.MustCompile(`[A-Za-z0-9_]$`)
	mdFenceInfoRun = regexp.MustCompile("(?m)^```[^`\r\n]+$")
)

// holdMarkdownBoundary splits text into an immediately-emittable prefix and a
// held suffix that is an incomplete Markdown opener. The caller concatenates
// the held suffix onto the next chunk; on stream end closeMessage emits
// whatever is left so no text is lost.
func holdMarkdownBoundary(text string) (emit, hold string) {
	if text == "" {
		return "", ""
	}
	// A fence delimiter (```) followed by a non-empty info string with no
	// closing fence yet is an incomplete opener: hold from the fence to the end
	// so the info string is emitted with its delimiter. A plain "```" has no
	// info string and is emitted (a closing fence must not be glued to text).
	// The held info run is capped: overflow is emitted, only the trailing
	// maxMarkdownHold chars are held.
	if loc := mdFenceInfoRun.FindStringIndex(text); loc != nil && loc[1] == len(text) {
		if !strings.Contains(text[loc[1]:], "```") && mdOpenerContext(text, loc[0]) {
			hold = text[loc[0]:]
			if len(hold) > maxMarkdownHold {
				emit = text[:len(text)-maxMarkdownHold]
				hold = text[len(text)-maxMarkdownHold:]
			} else {
				emit = text[:loc[0]]
			}
			return emit, hold
		}
	}
	// Trailing backtick run of 1-2 (inline-code opener); a run of 3+ is a
	// fence delimiter and is emitted (a plain "```" closing fence must not be
	// glued to the following text).
	if run := mdBacktickRun.FindAllStringIndex(text, -1); len(run) > 0 {
		last := run[len(run)-1]
		if last[1] == len(text) && last[1]-last[0] <= maxMarkdownHold && mdOpenerContext(text, last[0]) {
			return text[:last[0]], text[last[0]:]
		}
	}
	// Trailing asterisk run of 1-3 (emphasis/bold opener).
	if run := mdAsteriskRun.FindAllStringIndex(text, -1); len(run) > 0 {
		last := run[len(run)-1]
		if last[1] == len(text) && last[1]-last[0] <= maxMarkdownHold && mdOpenerContext(text, last[0]) {
			return text[:last[0]], text[last[0]:]
		}
	}
	return text, ""
}

// mdOpenerContext reports whether a delimiter run starting at suffixStart is an
// opener rather than a closer: a preceding alphanumeric character means closing.
func mdOpenerContext(text string, suffixStart int) bool {
	if suffixStart <= 0 {
		return true
	}
	return !mdAlnumBefore.MatchString(text[:suffixStart])
}
