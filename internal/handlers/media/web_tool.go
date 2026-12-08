package media

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/handlerutil"
)

// The hosted-web loop in the chat lane executes model-issued tool calls
// against the gateway's own /v1/search and /v1/web/fetch lanes. Those calls
// are in-process: the same forwarder the HTTP endpoints use, driven with a
// synthetic request and a capture writer, so search providers, combos,
// per-account rotation and error mapping all behave exactly as they do for a
// client that called the lane directly.
//
// The synthetic request carries no API key. forwardMediaRequest gates on the
// caller's key, so the context is marked handlerutil.WithInternalTool: the
// chat request that produced the tool call already passed that gate, and this
// marker is settable only by in-process code.

// captureWriter is the minimal http.ResponseWriter the media forwarder needs.
type captureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *captureWriter) Header() http.Header {
	if c.header == nil {
		c.header = http.Header{}
	}
	return c.header
}

func (c *captureWriter) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *captureWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}

// RunWebSearch executes one search for a model-issued web tool call. The
// returned text is what the model receives as the tool result.
func (h *MediaHandler) RunWebSearch(ctx context.Context, query string) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("web search: empty query")
	}
	body, err := json.Marshal(map[string]any{"query": query, "max_results": 5})
	if err != nil {
		return "", fmt.Errorf("web search: %w", err)
	}
	return h.runWebTool(ctx, "/v1/search", h.defaultWebSearchModel(), body)
}

// RunWebFetch executes one fetch for a model-issued web tool call.
func (h *MediaHandler) RunWebFetch(ctx context.Context, url string) (string, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return "", fmt.Errorf("web fetch: empty url")
	}
	body, err := json.Marshal(map[string]any{"url": url, "format": "markdown"})
	if err != nil {
		return "", fmt.Errorf("web fetch: %w", err)
	}
	return h.runWebTool(ctx, "/v1/web/fetch", h.defaultWebFetchModel(), body)
}

// runWebTool drives one media lane call in-process and returns its body.
func (h *MediaHandler) runWebTool(ctx context.Context, endpoint, model string, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(
		handlerutil.WithInternalTool(ctx),
		http.MethodPost,
		"http://gateway.internal"+endpoint,
		bytes.NewReader(body),
	)
	if err != nil {
		return "", fmt.Errorf("web tool %s: %w", endpoint, err)
	}
	req.Header.Set("Content-Type", "application/json")

	rec := &captureWriter{}
	h.forwardMediaRequest(rec, req, body, model, endpoint)

	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	out := rec.body.String()
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("web tool %s: status %d: %s", endpoint, status, truncateToolOutput(out, 300))
	}
	if strings.TrimSpace(out) == "" {
		return "", fmt.Errorf("web tool %s: empty result", endpoint)
	}
	return out, nil
}

// truncateToolOutput bounds a string handed to a model or an error message.
func truncateToolOutput(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "… (truncated)"
}
