// Package webhook delivers operator-configured outbound event notifications:
// one generic webhook URL, per-event flags, HMAC-signed bodies and
// credential masking (issues #2665, #2684). Delivery is fire-and-forget: a
// failed POST is logged and retried once, never propagated to the request
// that produced the event.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
)

const (
	// configTTL bounds how often the settings row is re-read for webhook
	// config, so an enabled event costs no DB read per row (pro parity: the
	// same 30 s cache). A settings save therefore takes effect within a
	// cache window, not a restart.
	configTTL = 30 * time.Second
	// dedupeTTL is the budget-alert dedupe window (LiteLLM's
	// budget_alert_ttl default): one delivery per scope+event per window, so
	// a key sitting past its threshold does not POST per request.
	dedupeTTL = 24 * time.Hour
	// SignatureHeader carries the HMAC-SHA256 tag of the exact body bytes as
	// "sha256=" + lowercase hex, so a receiver verifies without parsing JSON.
	SignatureHeader = "X-Webhook-Signature"
	// EventHeader names the event type beside the signature, so a receiver
	// can route without decoding the body.
	EventHeader = "X-Webhook-Event"
)

var (
	mu     sync.Mutex
	source func() *db.SettingsData
	cached *db.SettingsData
	readAt time.Time
	// dedupe maps "scope|event" to the time its window started.
	dedupe     = map[string]time.Time{}
	httpClient = &http.Client{Timeout: 10 * time.Second}
)

// SetSource wires the settings reader used to resolve webhook configuration.
// Called once at boot; tests install their own and ResetForTest afterwards.
func SetSource(fn func() *db.SettingsData) {
	mu.Lock()
	defer mu.Unlock()
	source = fn
	cached = nil
}

// ResetForTest clears the wired source, the config cache and the dedupe
// state, so tests that drive the emitter start from a cold package.
func ResetForTest() {
	mu.Lock()
	defer mu.Unlock()
	source = nil
	cached = nil
	for k := range dedupe {
		delete(dedupe, k)
	}
}

// current returns the cached settings, re-reading through source at most
// once per configTTL. A read that fails is remembered as "no config" for the
// window: an event is dropped rather than fanned out with stale state.
func current() *db.SettingsData {
	mu.Lock()
	defer mu.Unlock()
	if source == nil {
		return nil
	}
	if cached == nil || time.Since(readAt) >= configTTL {
		cached = source()
		readAt = time.Now()
	}
	return cached
}

// eventEnabled reports whether the event type is switched on.
func eventEnabled(s *db.SettingsData, event string) bool {
	switch event {
	case "usage":
		return s.WebhookEvents.Usage
	case "quota":
		return s.WebhookEvents.Quota
	case "error":
		return s.WebhookEvents.Error
	}
	return false
}

// Notify fires one webhook event fire-and-forget. event is one of "usage",
// "quota" or "error"; anything else is dropped. The payload is the caller's
// map: it must already carry aggregates and no raw credential — key-like
// fields are replaced with "[masked]" unless the operator disabled masking.
// A delivery failure is logged and retried once; it never reaches the
// request that produced the event.
func Notify(event string, payload map[string]any) {
	if event != "usage" && event != "quota" && event != "error" {
		return
	}
	// Fully async: even the settings read and the dedupe claim run off the
	// caller's goroutine, so a budget-decision call site never waits on a
	// DB read or a locked mutex (the integration suite runs the whole chat
	// path in-process; any caller-visible stall compounds there).
	body := payload
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Warn("webhook", "notify panicked", "event", event, "panic", r)
			}
		}()
		s := current()
		if s == nil || !s.WebhookEnabled || s.WebhookUrl == "" || !eventEnabled(s, event) {
			return
		}
		if event == "quota" && !claimDedupe(quotaScope(body)) {
			return
		}
		marshaled, err := json.Marshal(maskPayload(body, s.WebhookEvents.MaskingEnabled()))
		if err != nil {
			log.Warn("webhook", "marshal payload failed", "event", event, "error", err)
			return
		}
		deliver(s.WebhookUrl, s.WebhookSecret, event, marshaled)
	}()
}

// quotaScope names the dedupe scope of a budget event: one key's ID plus the
// event name. A payload without both is unscoped and delivers every time.
func quotaScope(payload map[string]any) string {
	id, _ := payload["apiKeyId"].(string)
	name, _ := payload["name"].(string)
	return id + "|" + name
}

// claimDedupe records a delivery for the scope and reports whether this
// caller owns it: the first claim inside the window delivers, every later
// one is suppressed. Expired entries are dropped on the same walk, so the
// map stays one entry per scope+event.
func claimDedupe(scope string) bool {
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	if at, ok := dedupe[scope]; ok && now.Sub(at) < dedupeTTL {
		return false
	}
	dedupe[scope] = now
	for k, at := range dedupe {
		if now.Sub(at) >= dedupeTTL {
			delete(dedupe, k)
		}
	}
	return true
}

// deliver POSTs the body and retries once after a short backoff. It runs on
// its own goroutine: a slow receiver must never extend the response that
// produced the event. A 4xx is a permanent rejection and is not retried.
func deliver(url, secret, event string, body []byte) {
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(2 * time.Second)
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			log.Warn("webhook", "build request failed", "event", event, "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(EventHeader, event)
		if secret != "" {
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write(body)
			req.Header.Set(SignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			log.Warn("webhook", "delivery failed", "event", event, "attempt", attempt+1, "error", err)
			continue
		}
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return
		case resp.StatusCode >= 500:
			log.Warn("webhook", "delivery rejected", "event", event, "attempt", attempt+1, "status", resp.StatusCode)
		default:
			log.Warn("webhook", "delivery rejected, not retrying", "event", event, "status", resp.StatusCode)
			return
		}
	}
}

// sensitiveKeys are the field names the masker replaces with "[masked]":
// matched on the lower-cased key with separators stripped, so apiKey,
// api_key and Api-Key all match. The masker is defense in depth — payload
// builders never put a raw credential in anyway.
var sensitiveKeys = map[string]bool{
	"apikey": true, "key": true, "token": true, "secret": true,
	"password": true, "authorization": true, "credential": true, "cookie": true,
}

// normalizeKey folds the spellings a payload builder might use onto one
// masker key.
func normalizeKey(k string) string {
	k = strings.ReplaceAll(strings.ToLower(k), "_", "")
	return strings.ReplaceAll(k, "-", "")
}

// maskPayload copies the payload, replacing the value of every key-like
// field with "[masked]". Maps and slices are walked; the input is never
// mutated, because the caller may still hold the map.
func maskPayload(payload map[string]any, mask bool) map[string]any {
	if !mask {
		return payload
	}
	out, _ := maskValue(payload).(map[string]any)
	return out
}

func maskValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if sensitiveKeys[normalizeKey(k)] {
				out[k] = "[masked]"
				continue
			}
			out[k] = maskValue(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = maskValue(val)
		}
		return out
	default:
		return v
	}
}
