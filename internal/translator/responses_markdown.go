package translator

import "regexp"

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
// Every held suffix is bounded by maxMarkdownHold (OmniRoute MAX_HOLD_CHARS):
// a fence-info run longer than the cap is emitted whole rather than held, so a
// broken half-fence is never buffered and the hold cannot grow without bound on
// a provider that streams a long unbroken info string. Inline (<=2 backticks)
// and asterisk (<=3) runs are already within the cap.
//
// shortcut: opener-context only (no escaped-backtick state), column 0 fences
// (an indented fence is never held), and no 4+ backtick fence support. Upgrade
// to the full scanBacktickState port if a provider needs them.

const maxMarkdownHold = 32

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
	// The held run is capped at maxMarkdownHold: a longer info string is
	// emitted whole rather than held, so a broken half-fence is never buffered.
	// The last match is the one that decides: a chunk can carry a whole code
	// block plus the next block's partial opener, and only that trailing run is
	// incomplete.
	if loc := lastLineMatch(mdFenceInfoRun, text); loc != nil {
		if len(text)-loc[0] <= maxMarkdownHold {
			return text[:loc[0]], text[loc[0]:]
		}
		return text, ""
	}
	// Trailing backtick run of 1-2 (inline-code opener); a run of 3+ is a
	// fence delimiter and is emitted (a plain "```" closing fence must not be
	// glued to the following text).
	if run := mdBacktickRun.FindAllStringIndex(text, -1); len(run) > 0 {
		last := run[len(run)-1]
		if last[1] == len(text) && last[1]-last[0] <= 2 && mdOpenerContext(text, last[0]) {
			return text[:last[0]], text[last[0]:]
		}
	}
	// Trailing asterisk run of 1-3 (emphasis/bold opener).
	if run := mdAsteriskRun.FindAllStringIndex(text, -1); len(run) > 0 {
		last := run[len(run)-1]
		if last[1] == len(text) && last[1]-last[0] <= 3 && mdOpenerContext(text, last[0]) {
			return text[:last[0]], text[last[0]:]
		}
	}
	return text, ""
}

// lastLineMatch returns the span of the last line-anchored match in text, or nil.
// Scanning with the offset pinned to the end of the previous match keeps this to
// one pass without collecting every match.
func lastLineMatch(re *regexp.Regexp, text string) []int {
	var last []int
	for off := 0; off <= len(text); {
		loc := re.FindStringIndex(text[off:])
		if loc == nil {
			return last
		}
		last = []int{loc[0] + off, loc[1] + off}
		off += loc[1]
	}
	return last
}

// mdOpenerContext reports whether a delimiter run starting at suffixStart is an
// opener rather than a closer: a preceding alphanumeric character means closing.
func mdOpenerContext(text string, suffixStart int) bool {
	if suffixStart <= 0 {
		return true
	}
	return !mdAlnumBefore.MatchString(text[:suffixStart])
}
