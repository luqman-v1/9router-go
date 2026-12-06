package dashboard

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// GitHub import for the jailbreak preset library. An operator points the
// dashboard at a public repository of prompts — one file per model, the shape
// collections such as togg53192-cmd/jailbreaks use — and every file becomes a
// preset whose keywords are derived from its name, so it covers that model
// across providers and combo legs without arming each id by hand.
//
// The target is operator input, so only GitHub hosts are reachable: a fetcher
// that followed it anywhere would turn the dashboard into a proxy for the
// operator's own network. Redirects are re-checked against the same allowlist,
// every response is size-bounded, and the file count and total bytes are
// capped before anything is downloaded.

// Bounds for one import. A collection is a few dozen files of a few tens of
// kilobytes; the caps keep a mistyped repository from becoming a long download
// on a one-vCPU box.
const (
	maxJailbreakImportFiles      = 200
	maxJailbreakImportFileBytes  = 512 * 1024
	maxJailbreakImportTotalBytes = 8 * 1024 * 1024
	jailbreakImportParallel      = 4
	jailbreakImportTimeout       = 60 * time.Second
)

// maxJailbreakImportKeywords mirrors the storage bound in
// db.NormalizeJailbreakKeywords, which rejects a preset carrying more. The
// derivation caps itself so an import never produces a preset the store
// refuses.
const maxJailbreakImportKeywords = 20

// errJailbreakBadTarget marks a target the operator typed wrong. The handler
// answers 400 for it and 502 for anything the network did.
var errJailbreakBadTarget = errors.New("invalid github target")

var (
	githubNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// A ref is one or more slash-separated names: no leading, trailing or
	// empty segment, so "main", "feature/x" and a sha are fine while
	// "/etc/passwd" and "a//b" are not.
	githubRefRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
)

// githubJailbreakSource is a parsed import target. An empty Path means the
// whole repository; a non-empty one means a single file.
type githubJailbreakSource struct {
	Owner string
	Repo  string
	Ref   string
	Path  string
}

// githubFile is one prompt file to fetch.
type githubFile struct {
	Path string
	Type string
	Size int
}

// githubTreeEntry is one entry in a repository tree. Type is "blob" for a file
// and "tree" for a directory; the caller needs the directories to tell a pointed
// path that names a subfolder from one that names a single file.
type githubTreeEntry struct {
	Path string
	Type string
	Size int
}

// jailbreakImportEntry is one preset the import wrote.
type jailbreakImportEntry struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Kind     string   `json:"kind,omitempty"`
	Keywords []string `json:"keywords"`
}

// jailbreakImportRefusal is one file the import skipped, with the reason, so a
// partial import never reads as a complete one.
type jailbreakImportRefusal struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type jailbreakImportResult struct {
	Source   string                   `json:"source"`
	Imported []jailbreakImportEntry   `json:"imported"`
	Refused  []jailbreakImportRefusal `json:"refused"`
}

// jailbreakImportTarget is what the operator supplied: a GitHub repository or
// GitHub file, or one prompt file at any other http(s) URL.
type jailbreakImportTarget struct {
	// Github is non-nil when the target names a GitHub repository or file.
	Github *githubJailbreakSource
	// URL is a single prompt file at an arbitrary address.
	URL string
}

// parseJailbreakImportTarget accepts owner/repo, owner/repo@ref, the
// github.com, raw.githubusercontent.com and api.github.com URL forms, and any
// other absolute http(s) URL — which is read as one prompt file.
func parseJailbreakImportTarget(target string) (jailbreakImportTarget, error) {
	t := strings.TrimSpace(target)
	if t == "" {
		return jailbreakImportTarget{}, fmt.Errorf("%w: empty target", errJailbreakBadTarget)
	}
	if !strings.Contains(t, "://") {
		src, err := parseGithubShorthand(t)
		if err != nil {
			return jailbreakImportTarget{}, err
		}
		return jailbreakImportTarget{Github: &src}, nil
	}
	u, err := url.Parse(t)
	if err != nil {
		return jailbreakImportTarget{}, fmt.Errorf("%w: %w", errJailbreakBadTarget, err)
	}
	if isGithubHost(u.Hostname()) {
		src, err := parseGithubURL(u)
		if err != nil {
			return jailbreakImportTarget{}, err
		}
		return jailbreakImportTarget{Github: &src}, nil
	}
	if err := validateJailbreakImportURL(u); err != nil {
		return jailbreakImportTarget{}, err
	}
	return jailbreakImportTarget{URL: t}, nil
}

// parseGithubURL dispatches a GitHub URL by host.
func parseGithubURL(u *url.URL) (githubJailbreakSource, error) {
	switch strings.ToLower(u.Hostname()) {
	case "github.com", "www.github.com":
		return parseGithubWebPath(u.Path)
	case "raw.githubusercontent.com":
		return parseGithubRawPath(u.Path)
	default:
		return parseGithubAPIPath(u.Path)
	}
}

// parseGithubShorthand reads "owner/repo" and "owner/repo@ref". A path needs a
// URL: three bare segments would be ambiguous with a branch name.
func parseGithubShorthand(t string) (githubJailbreakSource, error) {
	ref := ""
	if at := strings.Index(t, "@"); at >= 0 {
		ref = t[at+1:]
		t = t[:at]
	}
	parts := strings.Split(t, "/")
	if len(parts) != 2 {
		return githubJailbreakSource{}, fmt.Errorf("%w: want owner/repo, got %q", errJailbreakBadTarget, t)
	}
	src := githubJailbreakSource{Owner: parts[0], Repo: parts[1], Ref: ref}
	if err := src.validate(); err != nil {
		return githubJailbreakSource{}, err
	}
	return src, nil
}

// parseGithubWebPath reads /owner/repo, /owner/repo/tree/ref/path and
// /owner/repo/blob/ref/path.
func parseGithubWebPath(p string) (githubJailbreakSource, error) {
	segs := splitGithubPath(p)
	if len(segs) < 2 {
		return githubJailbreakSource{}, fmt.Errorf("%w: want github.com/owner/repo", errJailbreakBadTarget)
	}
	src := githubJailbreakSource{Owner: segs[0], Repo: segs[1]}
	switch {
	case len(segs) == 2:
	case len(segs) > 3 && (segs[2] == "tree" || segs[2] == "blob"):
		src.Ref = segs[3]
		src.Path = strings.Join(segs[4:], "/")
	default:
		return githubJailbreakSource{}, fmt.Errorf("%w: unsupported path %q", errJailbreakBadTarget, p)
	}
	if err := src.validate(); err != nil {
		return githubJailbreakSource{}, err
	}
	return src, nil
}

// parseGithubRawPath reads /owner/repo/ref/path, which names one file.
func parseGithubRawPath(p string) (githubJailbreakSource, error) {
	segs := splitGithubPath(p)
	if len(segs) < 4 {
		return githubJailbreakSource{}, fmt.Errorf("%w: want raw.githubusercontent.com/owner/repo/ref/path", errJailbreakBadTarget)
	}
	src := githubJailbreakSource{Owner: segs[0], Repo: segs[1], Ref: segs[2], Path: strings.Join(segs[3:], "/")}
	if err := src.validate(); err != nil {
		return githubJailbreakSource{}, err
	}
	return src, nil
}

// parseGithubAPIPath reads /repos/owner/repo and /repos/owner/repo/git/trees/ref.
func parseGithubAPIPath(p string) (githubJailbreakSource, error) {
	segs := splitGithubPath(p)
	if len(segs) > 0 && segs[0] == "repos" {
		segs = segs[1:]
	}
	if len(segs) < 2 {
		return githubJailbreakSource{}, fmt.Errorf("%w: want api.github.com/repos/owner/repo", errJailbreakBadTarget)
	}
	src := githubJailbreakSource{Owner: segs[0], Repo: segs[1]}
	if len(segs) > 3 && segs[2] == "git" && segs[3] == "trees" && len(segs) > 4 {
		src.Ref = segs[4]
	}
	if err := src.validate(); err != nil {
		return githubJailbreakSource{}, err
	}
	return src, nil
}

func splitGithubPath(p string) []string {
	out := make([]string, 0, 6)
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

// validate keeps the parsed pieces inside the GitHub name grammar and rejects
// anything that could climb out of the repository once joined onto a URL.
func (s githubJailbreakSource) validate() error {
	if !githubNameRE.MatchString(s.Owner) || !githubNameRE.MatchString(s.Repo) {
		return fmt.Errorf("%w: bad owner/repo %q/%q", errJailbreakBadTarget, s.Owner, s.Repo)
	}
	if s.Ref != "" {
		if !githubRefRE.MatchString(s.Ref) || hasGithubDotSegment(s.Ref) {
			return fmt.Errorf("%w: bad ref %q", errJailbreakBadTarget, s.Ref)
		}
	}
	if s.Path != "" {
		if strings.HasPrefix(s.Path, "/") {
			return fmt.Errorf("%w: path %q must be relative", errJailbreakBadTarget, s.Path)
		}
		if hasGithubDotSegment(s.Path) {
			return fmt.Errorf("%w: path %q has a . or .. segment", errJailbreakBadTarget, s.Path)
		}
	}
	return nil
}

func hasGithubDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}
