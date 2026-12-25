package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

var (
	deepSeekHifLeimURL = "https://hif-leim.deepseek.com/query"
	deepSeekHifDliqURL = "https://hif-dliq.deepseek.com/query"
)

const (
	// deepSeekHifDefaultTTL is the fallback cache lifetime when the answer
	// carries no usable x-hif-ttl, matching the sibling implementation.
	deepSeekHifDefaultTTL = 600 * time.Second

	// deepSeekHifTimeout bounds one attestation fetch. It is a small JSON
	// answer from a dedicated host, and a turn must never wait long for it.
	deepSeekHifTimeout = 10 * time.Second

	// deepSeekHifMaxBodyBytes caps the answer read.
	deepSeekHifMaxBodyBytes = 64 * 1024
)

type deepSeekHifCache struct {
	mu     sync.Mutex
	values map[string]deepSeekHifEntry
}

type deepSeekHifEntry struct {
	value     string
	expiresAt time.Time
}

var deepSeekHif = &deepSeekHifCache{values: make(map[string]deepSeekHifEntry)}

func (c *deepSeekHifCache) headers(ctx context.Context, turn deepSeekTurn) map[string]string {
	out := map[string]string{}
	for _, host := range []struct {
		key   string
		url   string
		field string
	}{
		{key: "leim", url: deepSeekHifLeimURL, field: "x-hif-leim"},
		{key: "dliq", url: deepSeekHifDliqURL, field: "x-hif-dliq"},
	} {
		if turn.transport != nil {
			if value := c.resolve(ctx, host.key, func() (string, time.Duration) {
				return c.fetchViaTransport(ctx, turn, host.url)
			}); value != "" {
				out[host.field] = value
			}
			continue
		}
		if value := c.value(ctx, turn.client, host.key, host.url, turn.origin); value != "" {
			out[host.field] = value
		}
	}
	return out
}

func (c *deepSeekHifCache) resolve(ctx context.Context, key string, fetch func() (string, time.Duration)) string {
	if cached, ok := c.fresh(key); ok {
		return cached
	}

	value, ttl := fetch()
	if value == "" {
		// A failed refresh keeps whatever is cached: a value the site issued is
		// closer to a browser than no header at all.
		return c.stale(key)
	}

	c.store(key, value, ttl)
	return value
}

func (c *deepSeekHifCache) value(ctx context.Context, client *http.Client, key, url, origin string) string {
	return c.resolve(ctx, key, func() (string, time.Duration) {
		return c.fetch(ctx, client, url, origin)
	})
}

func (c *deepSeekHifCache) fresh(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.values[key]
	if !ok || !time.Now().Before(entry.expiresAt) {
		return "", false
	}
	return entry.value, true
}

func (c *deepSeekHifCache) stale(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values[key].value
}

func (c *deepSeekHifCache) store(key, value string, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = deepSeekHifEntry{value: value, expiresAt: time.Now().Add(ttl)}
}

func (c *deepSeekHifCache) fetch(ctx context.Context, client *http.Client, url, origin string) (string, time.Duration) {
	if client == nil {
		client = http.DefaultClient
	}
	fetchCtx, cancel := context.WithTimeout(ctx, deepSeekHifTimeout)
	defer cancel()

	// The attestation hosts are CORS endpoints of the chat site, so the real
	// client sends its Origin. Sending it keeps the request indistinguishable
	// from the browser's own fetch.
	resp, err := proxy.DoRequest(fetchCtx, client, http.MethodGet, url, map[string]string{
		"Accept":             "*/*",
		"Accept-Language":    "en-US,en;q=0.9",
		"Origin":             origin,
		"User-Agent":         deepSeekWebUserAgent,
		"X-Client-Version":   deepSeekWebClientVersion,
		"X-Client-Platform":  "web",
		"X-Client-Bundle-Id": "com.deepseek.chat",
	}, nil)
	return c.readAttestation(resp, err, url)
}

func (c *deepSeekHifCache) fetchViaTransport(ctx context.Context, turn deepSeekTurn, url string) (string, time.Duration) {
	fetchCtx, cancel := context.WithTimeout(ctx, deepSeekHifTimeout)
	defer cancel()

	response, err := turn.transport.send(fetchCtx, http.MethodGet, url, nil, map[string]string{
		"accept":             "*/*",
		"accept-encoding":    "gzip, deflate",
		"accept-language":    "en-US,en;q=0.9",
		"origin":             turn.origin,
		"priority":           "u=1, i",
		"referer":            turn.origin + "/",
		"sec-fetch-dest":     "empty",
		"sec-fetch-mode":     "cors",
		"sec-fetch-site":     "same-site",
		"user-agent":         deepSeekWebUserAgent,
		"x-client-bundle-id": "com.deepseek.chat",
		"x-client-platform":  "web",
		"x-client-version":   deepSeekWebClientVersion,
	})
	if err != nil {
		log.Debug("deepseek-web", "attestation fetch failed", "url", url, "error", err)
		return "", 0
	}
	return c.readAttestation(response, nil, url)
}

func (c *deepSeekHifCache) readAttestation(resp *http.Response, err error, url string) (string, time.Duration) {
	if err != nil {
		log.Debug("deepseek-web", "attestation fetch failed", "url", url, "error", err)
		return "", 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Debug("deepseek-web", "attestation host refused", "url", url, "status", resp.StatusCode)
		return "", 0
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, deepSeekHifMaxBodyBytes))
	if err != nil {
		log.Debug("deepseek-web", "attestation body unreadable", "url", url, "error", err)
		return "", 0
	}
	if value := deepSeekAttestationValue(body); value != "" {
		return value, deepSeekHifTTL(resp.Header.Get("x-hif-ttl"))
	}
	return "", 0
}

func deepSeekAttestationValue(body []byte) string {
	var answer struct {
		Data struct {
			BizData struct {
				Value string `json:"value"`
			} `json:"biz_data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return ""
	}
	return strings.TrimSpace(answer.Data.BizData.Value)
}

func deepSeekHifTTL(header string) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return deepSeekHifDefaultTTL
	}
	parsed, err := time.ParseDuration(header + "s")
	if err != nil || parsed <= 0 {
		return deepSeekHifDefaultTTL
	}
	return parsed
}
