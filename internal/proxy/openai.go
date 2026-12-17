package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/providers"
)

// ForwardOpenAIHeaders assembles the header set ForwardOpenAI sends to a
// provider: the auth header, the registry's static headers, the accept and
// user-agent defaults, the operator's Custom Header overrides and the
// identity pin a streamed answer needs. Exported for the Claude Code wire
// lane, which owns its TLS transport but must present exactly the same
// headers as the shared path, only written in a different order.
func ForwardOpenAIHeaders(cfg *providers.ProviderConfig, apiKey string, isStream bool) map[string]string {
	headers := map[string]string{}
	if !cfg.NoAuth {
		switch cfg.AuthScheme {
		case "bearer":
			headers[cfg.AuthHeader] = "Bearer " + apiKey
		case "raw":
			headers[cfg.AuthHeader] = apiKey
		default:
			headers["Authorization"] = "Bearer " + apiKey
		}
	}
	for k, v := range cfg.StaticHeaders {
		headers[k] = v
	}
	if isStream {
		headers["Accept"] = "text/event-stream"
	}
	// Match Node's undici global fetch (user-agent "node", accept "*/*").
	// An operator StaticHeaders value always wins, whatever its casing.
	if !hasHeaderFold(headers, "User-Agent") {
		headers["User-Agent"] = constants.DefaultClientUserAgent
	}
	if !hasHeaderFold(headers, "Accept") {
		headers["Accept"] = "*/*"
	}
	// The operator's Custom Headers are applied last so they also win over the
	// defaults set just above, which is the order upstream uses
	// (open-sse/executors/base.js:132).
	headers = providers.ApplyHeaderOverrides(headers, cfg.HeaderOverrides)
	// A streamed answer must not be gzip-compressed on the wire. Go's transport
	// advertises `Accept-Encoding: gzip` by default, and an edge or provider
	// that honours it with a buffered compressor releases the whole turn at
	// once instead of token by token — the "terputus-putus" a client sees.
	// Identity keeps the event stream flowing; an operator StaticHeader or
	// Custom Header still wins, so a lane that needs gzip can ask for it.
	if isStream && !hasHeaderFold(headers, "Accept-Encoding") {
		headers["Accept-Encoding"] = "identity"
	}
	return headers
}

// ForwardOpenAI sends an OpenAI-format request to the provider endpoint.
func ForwardOpenAI(ctx context.Context, client *http.Client, cfg *providers.ProviderConfig, apiKey string, body []byte, isStream bool) (*http.Response, error) {
	resp, err := SendGzipAware(ctx, client, cfg.BaseURL, ForwardOpenAIHeaders(cfg, apiKey, isStream), body, func(c context.Context, sendHeaders map[string]string, sendBody []byte) (*http.Response, error) {
		return doPreparedRequest(c, client, http.MethodPost, cfg.BaseURL, sendHeaders, sendBody)
	})
	// Capture any header-carried quota (issue #2137) before the result
	// branches: success returns resp, and a non-200 arrives as an
	// UpstreamError carrying the same headers — the daily-quota 429 is
	// exactly the response whose reading matters most. Capture never
	// fails the request; Parse ignores absent and malformed values.
	if names := cfg.QuotaHeaders; names.Enabled() {
		if connID := headerquota.ConnectionIDFromContext(ctx); connID != "" {
			switch {
			case resp != nil:
				headerquota.Capture(connID, resp.Header, names)
			case err != nil:
				var ue *UpstreamError
				if errors.As(err, &ue) {
					headerquota.Capture(connID, ue.Header, names)
				}
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("forward to %s: %w", cfg.BaseURL, err)
	}
	return resp, nil
}

// ReadBody reads and returns the response body (capped to prevent
// unbounded memory use), closing it.
func ReadBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
}

// UpstreamBody reads the body and wraps non-200 as UpstreamError.
func UpstreamBody(resp *http.Response) ([]byte, error) {
	body, err := ReadBody(resp)
	if err != nil {
		return nil, fmt.Errorf("read upstream body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header}
	}
	return body, nil
}

// BuildURL joins a base URL with a path segment.
func BuildURL(base, path string) string {
	if base == "" {
		return path
	}
	if path == "" {
		return base
	}
	return fmt.Sprintf("%s/%s", base, path)
}

// hasHeaderFold reports whether headers already carries key under any casing.
func hasHeaderFold(headers map[string]string, key string) bool {
	for k := range headers {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}
