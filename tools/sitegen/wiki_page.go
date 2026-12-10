package main

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// isWikiPage reports whether a relative `.html` destination names a page the
// site publishes, rather than some other repository file that happens to end in
// `.html`. The distinction is what keeps an intra-wiki cross-reference relative
// without claiming arbitrary `.html` links for the site.
func isWikiPage(file string, known map[string]struct{}) bool {
	_, ok := known[strings.TrimSuffix(file, ".html")]
	return ok
}

// imageSize reads a raster image's pixel dimensions from its header, so the
// generator can emit width and height and the browser can reserve the box before
// the bytes arrive. Only the formats this wiki ships are decoded; anything else
// returns false and the image renders without a reserved box rather than the
// build failing over a screenshot.
func imageSize(path string) (int, int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	// Read what the file has, not a fixed 32: a minimal PNG header is 29 bytes
	// and demanding 32 would reject it. A short read is only fatal when the
	// header itself is too small to hold a signature.
	hdr := make([]byte, 32)
	n, _ := io.ReadFull(f, hdr)
	if n < 24 {
		return 0, 0, false
	}
	hdr = hdr[:n]
	switch {
	// PNG: the IHDR width and height are big-endian uint32 at a fixed offset.
	case hdr[0] == 0x89 && hdr[1] == 'P' && hdr[2] == 'N' && hdr[3] == 'G':
		w := binary.BigEndian.Uint32(hdr[16:20])
		h := binary.BigEndian.Uint32(hdr[20:24])
		return int(w), int(h), w > 0 && h > 0
	// WebP: a RIFF container whose VP8/VP8L/VP8X chunk carries the dimensions.
	case string(hdr[0:4]) == "RIFF" && string(hdr[8:12]) == "WEBP":
		switch string(hdr[12:16]) {
		case "VP8X":
			// RIFF(4) + size(4) + WEBP(4) + VP8X(4) + flags(4) puts the 24-bit
			// little-endian canvas width at byte 20 and the height at 23, each
			// stored as value minus 1. The shifts must be widened to int first:
			// a byte shifted left by 8 overflows uint8 and silently wraps, which
			// read 1023 as 255.
			w := int(hdr[20]) | int(hdr[21])<<8 | int(hdr[22])<<16
			h := int(hdr[23]) | int(hdr[24])<<8 | int(hdr[25])<<16
			return w + 1, h + 1, w > 0 && h > 0
		case "VP8L":
			b := uint32(hdr[21]) | uint32(hdr[22])<<8 | uint32(hdr[23])<<16 | uint32(hdr[24])<<24
			return int(b&0x3FFF) + 1, int((b>>14)&0x3FFF) + 1, true
		case "VP8 ":
			// Lossy VP8: a 14-bit little-endian pair, again widened before the
			// shift so the high byte does not wrap.
			w := int(hdr[26]) | int(hdr[27])<<8
			h := int(hdr[28]) | int(hdr[29])<<8
			return w & 0x3FFF, h & 0x3FFF, w > 0 && h > 0
		}
	}
	return 0, 0, false
}

// defaultRepo is the repository the wiki's repository-relative links resolve
// against. The generator only has one repo to resolve against, so the wiki
// pages do not need their own.
const defaultRepo = "luqman-v1/9router-go"

// tableWrapperAttr marks the element the generator adds around a table.
const tableWrapperAttr = "data-table-scroll"

// wrapTables wraps every top-level <table> in a scrollable <div>. It runs on the
// rendered HTML rather than the AST: goldmark's own TextBlock carries no
// attribute, so an AST wrapper cannot be marked and would be re-applied on every
// build, nesting wrappers without bound. A regex over the finished HTML is
// bounded and idempotent — a table already inside the wrapper is skipped.
func wrapTables(html string) string {
	var b strings.Builder
	rest := html
	for {
		i := strings.Index(rest, "<table>")
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		end := strings.Index(rest[i:], "</table>")
		table := rest[i:]
		if end < 0 {
			// No closing tag: goldmark always emits one, so this is a page
			// hand-edited or a truncated write. Take the rest of the document as
			// the table rather than dropping it or leaving it unwrapped.
			b.WriteString(rest[:i])
			b.WriteString("<div " + tableWrapperAttr + ">" + table + "</div>")
			return b.String()
		}
		end += i + len("</table>")
		table = rest[i:end]
		b.WriteString(rest[:i])
		// Already wrapped by an earlier pass — do not nest a second div.
		if strings.HasSuffix(strings.TrimRight(b.String(), " \t\n"), "<div "+tableWrapperAttr+">") {
			b.WriteString(table)
		} else {
			b.WriteString("<div " + tableWrapperAttr + ">" + table + "</div>")
		}
		rest = rest[end:]
	}
}

// outDirFor returns the directory a wiki page's assets are copied into. It
// mirrors the page's own location in the wiki directory so a nested page keeps
// its relative image paths.
func outDirFor(pagePath, outDir string) string {
	return filepath.Join(outDir, filepath.Dir(pagePath))
}

// splitFrontmatter separates a leading `---` delimited block from the body.
// The block is the small key: value form the wiki pages use.
func splitFrontmatter(src string) (frontmatter, string) {
	var fm frontmatter
	if !strings.HasPrefix(src, "---\n") {
		return fm, src
	}
	end := strings.Index(src[4:], "\n---\n")
	if end < 0 {
		return fm, src
	}
	block := src[4 : 4+end]
	body := src[4+end+5:]

	for _, line := range strings.Split(block, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "title":
			fm.Title = value
		case "order":
			fm.Order = atoi(value)
		case "section":
			fm.Section = value
		case "since":
			fm.Since = value
		}
	}
	return fm, body
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// releaseCore reduces a version to the line it belongs to, so two versions can
// be compared without a full semver parser. `1.9.15-exp.16` and `1.9.15` are
// builds of the same release line and compare equal; `1.9.14` does not. The
// wiki needs exactly this question — "does this page describe a release newer
// than the one the wiki was built from?" — and a numeric comparison, because
// equality is the wrong test: a wiki built from 1.9.15 must not flag pages
// documented in 1.9.14.
func releaseNewer(page, built string) bool {
	a, okA := releaseParts(page)
	b, okB := releaseParts(built)
	if !okA || !okB {
		// A version that does not parse as three dot-separated numbers is not a
		// version this comparison can order. Treating it as newer would flag
		// every page on a typo, so it is treated as current instead.
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// releaseParts splits a version into its release line and numeric parts,
// dropping any prerelease suffix: `1.9.15-exp.16` is a build of `1.9.15`, so it
// compares against another release line by its 1.9.15. It reports false when
// the string is not three dot-separated numbers, which keeps a malformed value
// from silently comparing as zero.
func releaseParts(v string) ([3]int, bool) {
	var out [3]int
	core := v
	if i := strings.IndexByte(core, '-'); i >= 0 {
		core = core[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// firstHeading returns the text of the document's first heading, used as the
// page title when the frontmatter does not carry one.
//
// It reads the raw markdown rather than walking the parsed tree: the page body
// is already in hand, a first `# ` line is unambiguously the top heading, and
// goldmark's Heading.Text is deprecated with no non-deprecated equivalent that
// is not more code than the line it replaces.
func firstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "# ") {
			continue
		}
		return strings.TrimSpace(strings.TrimPrefix(line, "# "))
	}
	return ""
}

// renderSearchIndex writes the JSON the client-side search reads. It carries
