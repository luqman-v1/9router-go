package tokensaver

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

const lockfileMinBodyLines = 20

var lockfileBasenames = map[string]bool{
	"package-lock.json":   true,
	"npm-shrinkwrap.json": true,
	"cargo.lock":          true,
	"go.sum":              true,
	"yarn.lock":           true,
	"pnpm-lock.yaml":      true,
	"gemfile.lock":        true,
	"poetry.lock":         true,
	"composer.lock":       true,
	"uv.lock":             true,
}

var (
	reDiffFilePath = regexp.MustCompile(`^diff --git a/(.+?) b/(.+)$`)
	reHunkHeader   = regexp.MustCompile(`^@@`)
)

func isLockfilePath(p string) bool {
	if p == "" {
		return false
	}
	return lockfileBasenames[strings.ToLower(path.Base(p))]
}

func collapseGitDiffLockfile(s string) (string, bool) {
	if !strings.Contains(s, "diff --git ") {
		return s, false
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	inLockfile := false
	hunk := false
	hunkStart := 0
	added, removed, body := 0, 0, 0
	changed := false
	flushHunk := func(endIdx int) {
		if hunk {
			if inLockfile && body > lockfileMinBodyLines {
				out = append(out, lines[hunkStart], fmt.Sprintf("... (lockfile: +%d −%d lines elided)", added, removed))
				changed = true
			} else {
				out = append(out, lines[hunkStart:endIdx]...)
			}
		}
		hunk = false
	}
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flushHunk(i)
			out = append(out, line)
			m := reDiffFilePath.FindStringSubmatch(line)
			if m != nil {
				inLockfile = isLockfilePath(m[2])
			}
		case reHunkHeader.MatchString(line):
			flushHunk(i)
			hunk = true
			hunkStart = i
			added, removed, body = 0, 0, 0
		case hunk && strings.HasPrefix(line, `\`):
			// "\ No newline at end of file" rides the hunk span.
		case hunk && (line == "" || line[0] == '+' || line[0] == '-' || line[0] == ' '):
			// An empty split tail (input ending in a newline) rides the hunk
			// span like a context line; only non-empty lines carry a sign.
			body++
			if line != "" && line[0] == '+' {
				added++
			} else if line != "" && line[0] == '-' {
				removed++
			}
		default:
			flushHunk(i)
			out = append(out, line)
		}
	}
	flushHunk(len(lines))
	if !changed {
		return s, false
	}
	joined := strings.Join(out, "\n")
	if len(joined) >= len(s) {
		return s, false
	}
	return joined, true
}
