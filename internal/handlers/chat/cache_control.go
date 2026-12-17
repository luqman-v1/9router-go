package chat

import (
	json "encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/semanticcache"
)

// parseCacheControl reads the per-request cache controls (#2687). The fork
// serves OpenAI and Claude dialects, so the controls ride headers — they
// survive dialect translation, body params would not:
//
//	X-9Router-Cache: no-cache | bypass | force-refresh | no-store
//	X-9Router-Cache-TTL: <seconds>
//	X-9Router-Cache-Namespace: <string>
//
// plus two competitor spellings the issue names: Portkey's force-refresh
// header and TrueFoundry's x-tfy-cache-config ({"ttl":N,"namespace":"s"}).
// Unparsable values fail open to the operator's global defaults.
func parseCacheControl(h http.Header) semanticcache.CacheControl {
	var cc semanticcache.CacheControl
	switch strings.ToLower(strings.TrimSpace(h.Get("X-9Router-Cache"))) {
	case "no-cache", "bypass":
		cc.Bypass = true
	case "force-refresh":
		cc.ForceRefresh = true
	case "no-store":
		cc.NoStore = true
	}
	if strings.EqualFold(strings.TrimSpace(h.Get("X-Portkey-Cache-Force-Refresh")), "true") {
		cc.ForceRefresh = true
	}
	if v := strings.TrimSpace(h.Get("X-9Router-Cache-TTL")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cc.TTL = time.Duration(n) * time.Second
		}
	}
	if cfg := strings.TrimSpace(h.Get("X-Tfy-Cache-Config")); cfg != "" {
		var tfy struct {
			TTL       int    `json:"ttl"`
			Namespace string `json:"namespace"`
		}
		if err := json.Unmarshal([]byte(cfg), &tfy); err == nil {
			if tfy.TTL > 0 && cc.TTL == 0 {
				cc.TTL = time.Duration(tfy.TTL) * time.Second
			}
			if cc.Namespace == "" {
				cc.Namespace = tfy.Namespace
			}
		}
	}
	if ns := strings.TrimSpace(h.Get("X-9Router-Cache-Namespace")); ns != "" {
		cc.Namespace = ns
	}
	return cc
}
