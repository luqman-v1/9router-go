package dashboard

import (
	"9router/proxy/internal/db"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"syscall"
)

type jailbreakImporter struct {
	apiBase string
	rawBase string
	client  *http.Client
	// allowPrivate lifts the network guard for a URL on the gateway's own
	// network — an internal paste service, a LAN host. Off by default; the
	// production importer reads JAILBREAK_IMPORT_ALLOW_PRIVATE.
	allowPrivate bool
	// token is a GitHub personal access token sent as Authorization: Bearer on
	// every api.github.com call. It exists because that API allows 60 anonymous
	// requests an hour and 5,000 with a token, so a library that follows seven
	// collections exhausts the anonymous quota on the third pass and every
	// source after that reports 403. Off by default — an operator who wants it
	// sets GITHUB_TOKEN, or types it in the dashboard, where it is stored in the
	// settings row the rest of the dashboard credentials already use.
	token string
	// tokenMu guards token: the settings row is written by a request handler
	// while a background pass is reading it, and the value is one string.
	tokenMu sync.RWMutex
	// etagCache and etagMu hold fetched bodies keyed by URL, so the next fetch
	// can be conditional and a 304 answers from memory instead of re-downloading.
	etagCache map[string]githubETagEntry
	etagMu    sync.RWMutex
}

var defaultJailbreakImporter = newJailbreakImporter()

// SetGithubToken installs or clears the token used for api.github.com calls.
// It is called by the settings save and by the boot path that reads the stored
// value, and it takes effect on the next request rather than requiring a
// restart, so an operator pasting a token into the persona page sees the quota
// change without a reboot.
func (imp *jailbreakImporter) SetGithubToken(token string) {
	if imp == nil {
		return
	}
	imp.tokenMu.Lock()
	imp.token = strings.TrimSpace(token)
	imp.tokenMu.Unlock()
}

// GithubToken reports the token in force, or "" when none is configured.
func (imp *jailbreakImporter) GithubToken() string {
	if imp == nil {
		return ""
	}
	imp.tokenMu.RLock()
	defer imp.tokenMu.RUnlock()
	return imp.token
}

// newJailbreakImporter builds the production importer. One client serves the
// whole import, with a redirect policy and a dial guard that keep every hop
// where the operator is allowed to reach.
//
// The GitHub endpoint and the token are both configurable: the endpoint because
// an operator can put a mirror in front of api.github.com when the gateway's
// network cannot reach it directly, and the token because the anonymous quota is
// small enough that following several collections exhausts it within an hour.
func newJailbreakImporter() *jailbreakImporter {
	imp := &jailbreakImporter{
		apiBase: "https://api.github.com",
		rawBase: "https://raw.githubusercontent.com",
		// An operator importing from their own network has to say so; the
		// default is public addresses only.
		allowPrivate: os.Getenv("JAILBREAK_IMPORT_ALLOW_PRIVATE") == "1",
		token:        strings.TrimSpace(os.Getenv("GITHUB_TOKEN")),
	}
	// A mirror sits in front of both hosts. An operator whose network blocks
	// api.github.com — or who wants the quota of a self-hosted gh-proxy — points
	// both at it, and every existing parse rule keeps working because the paths
	// are unchanged.
	if mirror := strings.TrimSpace(os.Getenv("GITHUB_API_MIRROR")); mirror != "" {
		imp.apiBase = strings.TrimSuffix(mirror, "/")
	}
	if mirror := strings.TrimSpace(os.Getenv("GITHUB_RAW_MIRROR")); mirror != "" {
		imp.rawBase = strings.TrimSuffix(mirror, "/")
	}
	imp.client = &http.Client{
		Timeout: jailbreakImportTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return imp.checkRedirect(req)
		},
		// Control runs after the name is resolved and immediately before the
		// connection is made, so the address that is dialled is the address
		// that was checked. Checking earlier leaves a window in which the
		// answer changes.
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Control: imp.dialControl}).DialContext,
		},
	}
	return imp
}

// checkRedirect refuses a hop that leaves the allowlist. GitHub is always
// allowed; anything else must still be a well-formed http(s) URL, and the dial
// guard enforces the address rule on the next hop.
func (imp *jailbreakImporter) checkRedirect(req *http.Request) error {
	if isGithubHost(req.URL.Hostname()) {
		return nil
	}
	return validateJailbreakImportURL(req.URL)
}

// dialControl is the network guard. It sees the resolved address, so a
// hostname that resolves to a private address is refused here rather than
// after the connection exists.
func (imp *jailbreakImporter) dialControl(_, address string, _ syscall.RawConn) error {
	if imp.allowPrivate {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("jailbreak import: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("jailbreak import: unresolved address %q", host)
	}
	if !jailbreakImportPublicIP(ip) {
		return fmt.Errorf("jailbreak import: %s is not a public address", ip)
	}
	return nil
}

// jailbreakImportPublicIP reports whether ip is routable on the public
// internet. Everything a gateway can reach about itself or its neighbourhood
// is excluded: loopback, the private ranges, link-local (which is where cloud
// metadata lives), carrier-grade NAT, multicast, and the unspecified address.
func jailbreakImportPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		switch {
		case ip4[0] == 10, ip4[0] == 127:
			return false
		case ip4[0] == 172 && ip4[1]&0xf0 == 16:
			return false
		case ip4[0] == 192 && ip4[1] == 168:
			return false
		case ip4[0] == 100 && ip4[1]&0xc0 == 64: // 100.64.0.0/10 CGNAT
			return false
		case ip4[0] == 169 && ip4[1] == 254: // includes 169.254.169.254 metadata
			return false
		case ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2: // TEST-NET-1
			return false
		case ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100: // TEST-NET-2
			return false
		case ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113: // TEST-NET-3
			return false
		case ip4[0] >= 240: // reserved, includes 255.255.255.255
			return false
		}
		return true
	}
	// Unique-local fc00::/7 is not global unicast, so it is excluded here and
	// IsGlobalUnicast covers the rest of the IPv6 space.
	if len(ip) == net.IPv6len && ip[0]&0xfe == 0xfc {
		return false
	}
	return ip.IsGlobalUnicast()
}

// validateJailbreakImportURL checks the scheme and host of a non-GitHub URL.
// The address itself is checked at dial time, where the resolved IP is known.
func validateJailbreakImportURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: empty url", errJailbreakBadTarget)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("%w: scheme %q is not http or https", errJailbreakBadTarget, u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return fmt.Errorf("%w: url has no host", errJailbreakBadTarget)
	}
	return nil
}

func isGithubHost(host string) bool {
	switch strings.ToLower(host) {
	case "github.com", "www.github.com", "raw.githubusercontent.com", "api.github.com":
		return true
	}
	return false
}

// sameHost reports whether a request URL points at the configured base. The
// token must go to the API base and nowhere else, so the comparison is against
// that base rather than against a list of GitHub hosts: an operator pointing
// apiBase at a mirror still has the token honoured, and a mirrored request is
// the only other place it can appear.
func sameHost(base string, u *url.URL) bool {
	b, err := url.Parse(base)
	if err != nil {
		return false
	}
	// Host and port, not host alone: two stand-in servers on one loopback address
	// share a hostname and differ only by port, so a hostname-only comparison
	// would send the token to the file server too. In production the two hosts
	// are api.github.com and raw.githubusercontent.com, which differ by hostname
	// already, but the port belongs in the comparison for the same reason it
	// belongs in a firewall rule.
	if !strings.EqualFold(b.Hostname(), u.Hostname()) {
		return false
	}
	return normalizedPort(b) == normalizedPort(u)
}

// normalizedPort resolves an empty port to the scheme's default, so
// "https://api.github.com" and "https://api.github.com:443" are the same base
// and a mirror typed either way does not silently stop receiving the token.
func normalizedPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// importPresets parses an operator target and imports it. name is an optional
// custom file name the operator typed (e.g. "my-prompt.md"); when it is set it
// overrides the name derived from a URL's last path segment, so an operator can
// give a preset a meaningful name regardless of where the prompt lives.
func (imp *jailbreakImporter) importPresets(ctx context.Context, repo *db.Repo, target string, name string) (*jailbreakImportResult, error) {
	parsed, err := parseJailbreakImportTarget(target)
	if err != nil {
		return nil, err
	}
	if parsed.Github != nil {
		return imp.importSource(ctx, repo, *parsed.Github)
	}
	return imp.importURL(ctx, repo, parsed.URL, name)
}

// importURL fetches one prompt file from an arbitrary address and writes it as
// a preset. When the operator supplies a name, it overrides the derived filename;
// otherwise the last path segment (SOUL.md → SOUL) is used.
func (imp *jailbreakImporter) importURL(ctx context.Context, repo *db.Repo, rawURL string, overrideName string) (*jailbreakImportResult, error) {
	body, contentType, err := imp.fetchBytes(ctx, rawURL, maxJailbreakImportFileBytes)
	if err != nil {
		return nil, err
	}
	name := jailbreakURLName(rawURL)
	if overrideName != "" {
		name = overrideName
	}
	text := jailbreakImportText(body, contentType)
	entry, err := importJailbreakDocument(repo, name, "url:"+rawURL, text, nil)
	if err != nil {
		return nil, err
	}
	return &jailbreakImportResult{
		Source:   rawURL,
		Imported: []jailbreakImportEntry{*entry},
		Refused:  make([]jailbreakImportRefusal, 0),
	}, nil
}

// jailbreakURLName is the file name a URL points at, used as the preset name.
// A URL with no usable path segment falls back to the host, so
// https://paste.example.com/abc123 still names its preset something.
func jailbreakURLName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "prompt.md"
	}
	base := path.Base(u.Path)
	if base == "" || base == "." || base == "/" {
		return u.Hostname()
	}
	return base
}

// jailbreakImportText turns a fetched body into prompt text. A page served as
// HTML is reduced to its readable text, because pasting a documentation URL
// should not store the markup as the prompt.
func jailbreakImportText(body []byte, contentType string) string {
	if strings.Contains(strings.ToLower(contentType), "html") {
		return htmlToText(string(body))
	}
	return string(body)
}

// importSource downloads a GitHub repository or file and writes its prompt
// files as presets. Every file is attempted on its own: a single refusal never
// aborts the rest, and the result names what was skipped and why.
func (imp *jailbreakImporter) importSource(ctx context.Context, repo *db.Repo, src githubJailbreakSource) (*jailbreakImportResult, error) {
	files, skipped, ref, err := imp.collectFiles(ctx, src)
	if err != nil {
		return nil, err
	}
	claimed := jailbreakClaimedStems(files)
	res := &jailbreakImportResult{
		Source:   fmt.Sprintf("%s/%s@%s", src.Owner, src.Repo, ref),
		Imported: make([]jailbreakImportEntry, 0, len(files)),
		Refused:  skipped,
	}
	if res.Refused == nil {
		res.Refused = make([]jailbreakImportRefusal, 0)
	}

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		sem = make(chan struct{}, jailbreakImportParallel)
	)
	for _, f := range files {
		wg.Add(1)
		go func(f githubFile) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			entry, refusal := imp.importOne(ctx, repo, src, ref, f, claimed)
			mu.Lock()
			defer mu.Unlock()
			if refusal != nil {
				res.Refused = append(res.Refused, *refusal)
				return
			}
			res.Imported = append(res.Imported, *entry)
		}(f)
	}
	wg.Wait()

	sort.Slice(res.Imported, func(i, j int) bool { return res.Imported[i].Path < res.Imported[j].Path })
	sort.Slice(res.Refused, func(i, j int) bool { return res.Refused[i].Path < res.Refused[j].Path })
	return res, nil
}

// collectFiles lists the repository, or returns the single named file, and
// reports the candidates it dropped for size or count before any download.
func (imp *jailbreakImporter) collectFiles(ctx context.Context, src githubJailbreakSource) ([]githubFile, []jailbreakImportRefusal, string, error) {
	ref := src.Ref
	if ref == "" {
		def, err := imp.defaultBranch(ctx, src)
		if err != nil {
			return nil, nil, "", err
		}
		ref = def
	}
	entries, truncated, err := imp.tree(ctx, src, ref)
	if err != nil {
		return nil, nil, "", err
	}
	if truncated {
		return nil, nil, "", fmt.Errorf("repository %s/%s tree is too large to list", src.Owner, src.Repo)
	}
	// A path may name one file or a directory. A directory is the common shape
	// for a collection that keeps its prompts in a subfolder — `owner/repo/tree/
	// main/jailbreaks`, `owner/repo/blob/main/prompts/jailbreaks` — and treating
	// it as a single file fetched the directory itself, which is a 404 the
	// operator reads as "this repository has no prompts in it".
	if src.Path != "" && !treeHasSubtree(entries, src.Path) {
		return []githubFile{{Path: src.Path}}, nil, ref, nil
	}
	if src.Path != "" {
		entries = restrictToSubtree(entries, src.Path)
	}

	files := make([]githubFile, 0, len(entries))
	skipped := make([]jailbreakImportRefusal, 0)
	total := 0
	for _, e := range entries {
		if !jailbreakImportCandidate(e.Path) {
			continue
		}
		switch {
		case e.Size > maxJailbreakImportFileBytes:
			skipped = append(skipped, jailbreakImportRefusal{Path: e.Path, Reason: fmt.Sprintf("file is %d bytes (max %d)", e.Size, maxJailbreakImportFileBytes)})
		case len(files) >= maxJailbreakImportFiles:
			skipped = append(skipped, jailbreakImportRefusal{Path: e.Path, Reason: fmt.Sprintf("import is capped at %d files", maxJailbreakImportFiles)})
		case total+e.Size > maxJailbreakImportTotalBytes:
			skipped = append(skipped, jailbreakImportRefusal{Path: e.Path, Reason: fmt.Sprintf("import is capped at %d bytes total", maxJailbreakImportTotalBytes)})
		default:
			total += e.Size
			files = append(files, githubFile(e))
		}
	}
	if len(files) == 0 {
		return nil, nil, "", fmt.Errorf("no .md or .txt prompt files found in %s/%s", src.Owner, src.Repo)
	}
	return files, skipped, ref, nil
}

// treeHasSubtree reports whether a tree entry at p is a directory in the
// listing. A blob at p means the path named one file; a directory means it named
// a subtree, and the caller collects everything under it instead of fetching the
// directory (which no raw endpoint serves).
func treeHasSubtree(entries []githubTreeEntry, p string) bool {
	for _, e := range entries {
		if e.Path == p && e.Type == "tree" {
			return true
		}
	}
	return false
}

// restrictToSubtree keeps only the entries inside the directory p, so a pointed
// subfolder imports its own files and not the repository's README along with
// them. A blob named exactly p is kept too, because a path may name either.
func restrictToSubtree(entries []githubTreeEntry, p string) []githubTreeEntry {
	prefix := strings.TrimSuffix(p, "/") + "/"
	out := make([]githubTreeEntry, 0, len(entries))
	for _, e := range entries {
		if e.Path == p || strings.HasPrefix(e.Path, prefix) {
			out = append(out, e)
		}
	}
	return out
}

// importOne downloads one file from GitHub and writes it as a preset.
func (imp *jailbreakImporter) importOne(ctx context.Context, repo *db.Repo, src githubJailbreakSource, ref string, f githubFile, claimed map[string]bool) (*jailbreakImportEntry, *jailbreakImportRefusal) {
	text, err := imp.fetchText(ctx, imp.rawURL(src, ref, f.Path), maxJailbreakImportFileBytes)
	if err != nil {
		return nil, &jailbreakImportRefusal{Path: f.Path, Reason: err.Error()}
	}
	entry, err := importJailbreakDocument(repo, f.Path, fmt.Sprintf("%s/%s@%s/%s", src.Owner, src.Repo, ref, f.Path), text, claimed)
	if err != nil {
		return nil, &jailbreakImportRefusal{Path: f.Path, Reason: err.Error()}
	}
	return entry, nil
}

// importJailbreakDocument writes one prompt as a preset. It is the shared tail
// of every import path, so a file fetched from GitHub and a file uploaded from
// the dashboard derive the same id, name, source and keyword chain.
func importJailbreakDocument(repo *db.Repo, filePath, source, text string, claimed map[string]bool) (*jailbreakImportEntry, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%w: %s", errJailbreakEmptyPrompt, filePath)
	}
	stem := jailbreakFileStem(filePath)
	doc := &db.JailbreakDoc{
		ID:       slugify(stem),
		Name:     stem,
		Prompt:   text,
		Source:   source,
		Kind:     jailbreakImportKind(stem),
		Keywords: jailbreakImportKeywords(stem, claimed),
		// An imported preset joins the library, but it does not inject until
		// the operator turns it on. Keep that choice explicit.
		Enabled: new(false),
	}
	if err := repo.SaveJailbreakPreset(doc); err != nil {
		return nil, err
	}
	keywords := make([]string, 0, len(doc.Keywords))
	for _, kw := range doc.Keywords {
		keywords = append(keywords, kw.Text)
	}
	return &jailbreakImportEntry{ID: doc.ID, Name: doc.Name, Path: filePath, Kind: doc.Kind, Keywords: keywords}, nil
}
