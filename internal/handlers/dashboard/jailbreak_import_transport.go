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

	"9router/proxy/internal/handlerutil"
)

const githubETagCacheMax = 4096

type githubETagEntry struct {
	etag     string
	body     string
	seenUnix int64
}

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

func (imp *jailbreakImporter) CacheStats() (entries int, max int) {
	imp.etagMu.RLock()
	defer imp.etagMu.RUnlock()
	return len(imp.etagCache), githubETagCacheMax
}

var jailbreakImportExtensions = []string{".md", ".markdown", ".mdown", ".mkd", ".txt"}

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

func (imp *jailbreakImporter) fetchBytes(ctx context.Context, u string, limit int64) ([]byte, string, error) {
	req, err := handlerutil.NewOutboundRequest(ctx, http.MethodGet, u, nil)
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
