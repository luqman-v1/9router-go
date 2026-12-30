package translator

import (
	"context"
	"net/http"
	"strings"
	"sync"
)

const (
	// maxPrefetchWorkers bounds concurrent downloads per pass.
	maxPrefetchWorkers = 4
)

type imageWork struct {
	url   string
	apply func(dataURL string)
}

func workURLs(works []imageWork) []string {
	urls := make([]string, len(works))
	for i, w := range works {
		urls[i] = w.url
	}
	return urls
}

func collectImageWork(node map[string]any, out *[]imageWork) {
	content, ok := node["content"]
	if !ok {
		return
	}
	blocks, ok := content.([]any)
	if !ok {
		return
	}
	for _, bRaw := range blocks {
		block, ok := bRaw.(map[string]any)
		if !ok {
			continue
		}
		switch block["type"] {
		case "image_url":
			collectOpenAIImage(block, out)
		case "input_image":
			if raw, ok := block["image_url"].(string); ok && isRemoteImageURL(raw) {
				url := raw
				*out = append(*out, imageWork{url: url, apply: func(dataURL string) {
					block["image_url"] = dataURL
				}})
			}
		case "image":
			collectClaudeImage(block, out)
		case "tool_result":
			collectImageWork(block, out)
		}
	}
}

func collectOpenAIImage(block map[string]any, out *[]imageWork) {
	switch iu := block["image_url"].(type) {
	case string:
		if !isRemoteImageURL(iu) {
			return
		}
		url := iu
		*out = append(*out, imageWork{url: url, apply: func(dataURL string) {
			block["image_url"] = dataURL
		}})
	case map[string]any:
		raw, ok := iu["url"].(string)
		if !ok || !isRemoteImageURL(raw) {
			return
		}
		url := raw
		*out = append(*out, imageWork{url: url, apply: func(dataURL string) {
			iu["url"] = dataURL
		}})
	}
}

func collectClaudeImage(block map[string]any, out *[]imageWork) {
	src, ok := block["source"].(map[string]any)
	if !ok {
		return
	}
	srcType, _ := src["type"].(string)
	if srcType != "url" {
		return
	}
	raw, ok := src["url"].(string)
	if !ok || !isRemoteImageURL(raw) {
		return
	}
	url := raw
	*out = append(*out, imageWork{url: url, apply: func(dataURL string) {
		applyClaudeImage(block, dataURL)
	}})
}

func applyClaudeImage(block map[string]any, dataURL string) {
	media, b64, found := strings.Cut(strings.TrimPrefix(dataURL, "data:"), ";base64,")
	if !found {
		return
	}
	block["source"] = map[string]any{
		"type":       "base64",
		"media_type": media,
		"data":       b64,
	}
}

type prefetchResult struct {
	dataURL string
	ok      bool
}

func fetchImagesParallel(ctx context.Context, client *http.Client, opts PrefetchOptions, urls []string) []prefetchResult {
	results := make([]prefetchResult, 0, len(urls))
	for len(urls) > 0 {
		want := opts.MaxImages - countFetched(results)
		if want <= 0 {
			break
		}
		wave := urls[:min(len(urls), want)]
		urls = urls[len(wave):]
		results = append(results, fetchWave(ctx, client, opts, wave)...)
	}
	return results
}

func fetchWave(ctx context.Context, client *http.Client, opts PrefetchOptions, urls []string) []prefetchResult {
	results := make([]prefetchResult, len(urls))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxPrefetchWorkers)
	for i, raw := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// A private counter starting above zero: the fetch must not be
			// short-circuited by a budget it does not own.
			budget := 1
			dataURL, ok := prefetchOne(ctx, client, opts, raw, &budget)
			results[i] = prefetchResult{dataURL: dataURL, ok: ok}
		}()
	}
	wg.Wait()
	return results
}

func countFetched(results []prefetchResult) int {
	n := 0
	for _, r := range results {
		if r.ok {
			n++
		}
	}
	return n
}

var (
	prefetchClientMu       sync.Mutex
	defaultPrefetchClient  *http.Client
	loopbackPrefetchClient *http.Client
)

func prefetchClientFor(opts PrefetchOptions) *http.Client {
	if opts.Client != nil {
		return opts.Client
	}
	prefetchClientMu.Lock()
	defer prefetchClientMu.Unlock()
	if opts.AllowLoopback {
		if loopbackPrefetchClient == nil {
			loopbackPrefetchClient = newPrefetchClient(true)
		}
		return loopbackPrefetchClient
	}
	if defaultPrefetchClient == nil {
		defaultPrefetchClient = newPrefetchClient(false)
	}
	return defaultPrefetchClient
}
