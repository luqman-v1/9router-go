package dashboard

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxJailbreakImportFiles      = 200
	maxJailbreakImportFileBytes  = 512 * 1024
	maxJailbreakImportTotalBytes = 8 * 1024 * 1024
	jailbreakImportParallel      = 4
	jailbreakImportTimeout       = 60 * time.Second
)

const maxJailbreakImportKeywords = 20

var errJailbreakBadTarget = errors.New("invalid github target")

var (
	githubNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// A ref is one or more slash-separated names: no leading, trailing or
	// empty segment, so "main", "feature/x" and a sha are fine while
	// "/etc/passwd" and "a//b" are not.
	githubRefRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
)

type githubJailbreakSource struct {
	Owner string
	Repo  string
	Ref   string
	Path  string
}

type githubFile struct {
	Path string
	Type string
	Size int
}

type githubTreeEntry struct {
	Path string
	Type string
	Size int
}

type jailbreakImportEntry struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Kind     string   `json:"kind,omitempty"`
	Keywords []string `json:"keywords"`
}

type jailbreakImportRefusal struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type jailbreakImportResult struct {
	Source   string                   `json:"source"`
	Imported []jailbreakImportEntry   `json:"imported"`
	Refused  []jailbreakImportRefusal `json:"refused"`
}

type jailbreakImportTarget struct {
	// Github is non-nil when the target names a GitHub repository or file.
	Github *githubJailbreakSource
	// URL is a single prompt file at an arbitrary address.
	URL string
}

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
