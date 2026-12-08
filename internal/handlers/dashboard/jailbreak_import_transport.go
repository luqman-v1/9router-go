package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// githubETagCache holds one fetched body per URL so the next fetch can be
// conditional.
//
// The GitHub API tags the tree listing and each raw file with an ETag, and a
// 304 costs nothing against the hourly quota. The cache is what turns that into
// a quota saving: without a stored body to fall back on, a 304 is an empty
// response and the caller would store an empty prompt.
//
// It is bounded — githubETagCacheMax entries, oldest written dropped first — and
// it lives in memory only. It is a cache, not a store: the authoritative copy of
// every preset is in the database, so a restart re-fetches and the worst case is
// one pass that spends quota the cache would have saved. An unbounded map keyed
// by a URL the operator controls is a memory leak with a schedule, which is why
// the bound and the eviction exist.
const githubETagCacheMax = 4096

type githubETagEntry struct {
	etag     string
	body     string
	seenUnix int64
}

// cacheGet reports the stored entry for a URL, or ok=false when none is held.
// One lookup returns both halves, because a caller that needed two would either
// race (an entry evicted between the two reads) or take the lock twice for one
// answer.
func (imp *jailbreakImporter) cacheGet(u string) (body string, etag string, ok bool) {
	if imp.etagCache == nil {
		return "", "", false
	}
	imp.etagMu.RLock()
	defer imp.etagMu.RUnlock()
	e, found := imp.etagCache[u]
	if !found {
		return "", "", false
	}
	return e.body, e.etag, true
}

// cachePut stores a body under its URL and evicts the oldest entry when the
// cache is full. Eviction is by write order, not by use: a collection is fetched
// in the same order every pass, so recency of use adds nothing and a clock read
// per entry costs more than it saves.
func (imp *jailbreakImporter) cachePut(u, etag, body string) {
	imp.etagMu.Lock()
	defer imp.etagMu.Unlock()
	if imp.etagCache == nil {
		imp.etagCache = make(map[string]githubETagEntry, 64)
	}
	if _, exists := imp.etagCache[u]; !exists && len(imp.etagCache) >= githubETagCacheMax {
		oldestKey, oldestSeen := "", int64(0)
		for k, e := range imp.etagCache {
			if oldestKey == "" || e.seenUnix < oldestSeen {
				oldestKey, oldestSeen = k, e.seenUnix
			}
		}
		if oldestKey != "" {
			delete(imp.etagCache, oldestKey)
		}
	}
	imp.etagCache[u] = githubETagEntry{etag: etag, body: body, seenUnix: time.Now().Unix()}
}

// CacheStats reports the ETag cache's size, for the persona panel and for tests.
func (imp *jailbreakImporter) CacheStats() (entries int, max int) {
	imp.etagMu.RLock()
	defer imp.etagMu.RUnlock()
	return len(imp.etagCache), githubETagCacheMax
}

// jailbreakImportCandidate keeps prompt files and drops repository furniture:
// dot-directories such as .github, and the README that describes a collection
// rather than being one of its prompts.
// jailbreakImportExtensions are the file extensions a prompt collection may
// use. `.md` and `.txt` cover almost everything, but L1B3RT4S ships its whole
// library as `.mkd` — a Markdown shorthand several collections use — and a
// candidate filter that did not know it imported 1 file out of that
// repository's 44.
var jailbreakImportExtensions = []string{".md", ".markdown", ".mdown", ".mkd", ".txt"}

// jailbreakImportCandidate keeps prompt files and drops repository furniture.
func jailbreakImportCandidate(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return false
		}
	}
	base := strings.ToLower(path.Base(p))
	for _, readme := range []string{"readme.md", "readme.markdown", "readme.txt"} {
		if base == readme {
			return false
		}
	}
	for _, ext := range jailbreakImportExtensions {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// errJailbreakEmptyPrompt marks a file whose content is blank: the operator
// picked a file with nothing in it, which is their mistake rather than a
// server fault.
var errJailbreakEmptyPrompt = errors.New("prompt is empty")

func (imp *jailbreakImporter) rawURL(src githubJailbreakSource, ref, p string) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s", imp.rawBase,
		url.PathEscape(src.Owner), url.PathEscape(src.Repo),
		escapeGithubSegments(ref), escapeGithubSegments(p))
}

func escapeGithubSegments(s string) string {
	segs := strings.Split(s, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

type githubTreeResponse struct {
	Tree []struct {
		Path string `json:"path"`
		Type string `json:"type"`
		Size int    `json:"size"`
	} `json:"tree"`
	Truncated bool `json:"truncated"`
}

func (imp *jailbreakImporter) defaultBranch(ctx context.Context, src githubJailbreakSource) (string, error) {
	var out struct {
		DefaultBranch string `json:"default_branch"`
	}
	u := fmt.Sprintf("%s/repos/%s/%s", imp.apiBase, url.PathEscape(src.Owner), url.PathEscape(src.Repo))
	if err := imp.getJSON(ctx, u, &out); err != nil {
		return "", err
	}
	if out.DefaultBranch == "" {
		return "", fmt.Errorf("repository %s/%s reports no default branch", src.Owner, src.Repo)
	}
	return out.DefaultBranch, nil
}

func (imp *jailbreakImporter) tree(ctx context.Context, src githubJailbreakSource, ref string) ([]githubTreeEntry, bool, error) {
	var out githubTreeResponse
	u := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s?recursive=1", imp.apiBase,
		url.PathEscape(src.Owner), url.PathEscape(src.Repo), escapeGithubSegments(ref))
	if err := imp.getJSON(ctx, u, &out); err != nil {
		return nil, false, err
	}
	entries := make([]githubTreeEntry, 0, len(out.Tree))
	for _, e := range out.Tree {
		// Both kinds are kept: a blob is a candidate file, and a tree is what
		// tells the caller a pointed path named a subfolder rather than a file.
		if e.Type == "blob" || e.Type == "tree" {
			entries = append(entries, githubTreeEntry{Path: e.Path, Type: e.Type, Size: e.Size})
		}
	}
	return entries, out.Truncated, nil
}

func (imp *jailbreakImporter) getJSON(ctx context.Context, u string, out any) error {
	text, err := imp.fetchText(ctx, u, 4*1024*1024)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		return fmt.Errorf("decode %s: %w", u, err)
	}
	return nil
}

// fetchText GETs u and returns at most limit bytes. A body past the limit is an
// error rather than a truncation: half a prompt would inject half a rule.
//
// A body the server tagged with an ETag is cached, and the next fetch of the
// same URL sends If-None-Match. A 304 answers from the cache and costs nothing
// against the quota; a 200 replaces it. Without this, every pass of every
// collection re-downloads every file, and the quota a token buys is spent on
// bytes that have not changed.
func (imp *jailbreakImporter) fetchText(ctx context.Context, u string, limit int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "9router-go")
	// The token rides every request that goes to the configured API base —
	// api.github.com, or the mirror an operator pointed apiBase at, because a
	// mirror serves the same API and needs the same credential. It is never sent
	// to any other host: a token is not a credential for an arbitrary paste
	// service the operator imported from.
	if token := imp.GithubToken(); token != "" && sameHost(imp.apiBase, req.URL) {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// The conditional request: the cache from the previous pass is sent as
	// If-None-Match, and a 304 costs nothing against the quota while still
	// proving the body is current.
	cached, etag, ok := imp.cacheGet(u)
	if ok && etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := imp.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotModified && ok:
		// A 304 only reaches here when this request carried an If-None-Match,
		// so the cached body is the answer and no byte crosses the wire.
		return cached, nil
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return "", fmt.Errorf("GET %s: status %d", u, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", u, err)
	}
	if int64(len(body)) > limit {
		return "", fmt.Errorf("GET %s: body exceeds %d bytes", u, limit)
	}
	text := string(body)
	if tag := resp.Header.Get("ETag"); tag != "" {
		imp.cachePut(u, tag, text)
	}
	return text, nil
}

// fetchBytes is fetchText with the content type kept, so the caller can tell a
// prompt from a page that happens to be at the end of a URL.
func (imp *jailbreakImporter) fetchBytes(ctx context.Context, u string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "9router-go")
	resp, err := imp.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", fmt.Errorf("GET %s: status %d", u, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", fmt.Errorf("GET %s: %w", u, err)
	}
	if int64(len(body)) > limit {
		return nil, "", fmt.Errorf("GET %s: body exceeds %d bytes", u, limit)
	}
	return body, resp.Header.Get("Content-Type"), nil
}
