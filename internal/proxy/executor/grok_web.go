package executor

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	"9router/proxy/internal/log"
)

// grok.com's web chat, ported from upstream open-sse/executors/grok-web.js
// (38a0c449, part of #624). One POST to conversations/new with the full
// grok.com Cookie header answers an NDJSON stream: token deltas, a thinking
// channel for the thinking modes, native tool cards, and — for media turns —
// card attachments. Everything routes to grok-4-1-thinking-1129, the only
// modelName the endpoint still accepts; the model the client names decides
// the modelMode.

const (
	grokWebChatEndpoint = "/rest/app-chat/conversations/new"
	grokWebOrigin       = "https://grok.com"
)

// grokWebChatURL is the endpoint every chat and media turn posts to; var so
// the test suite can aim it at a fake site.
var grokWebChatURL = grokWebOrigin + grokWebChatEndpoint

// grokAssetsBase is where finished Imagine assets are downloaded from.
var grokAssetsBase = "https://assets.grok.com"

// grokModelRoute is the wire translation for one client-facing model name.
type grokModelRoute struct {
	grokModel  string
	modelMode  string
	isThinking bool
}

// grokModelMap routes every catalog name onto the one modelName the endpoint
// accepts plus the account-gated mode. FAST is the reliably-available mode;
// THINKING/EXPERT/420 are usage-gated per account.
var grokModelMap = map[string]grokModelRoute{
	"grok-3":            {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_FAST", isThinking: false},
	"grok-3-mini":       {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_4_1_MINI_THINKING", isThinking: true},
	"grok-3-thinking":   {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_4_1_THINKING", isThinking: true},
	"grok-4":            {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_FAST", isThinking: false},
	"grok-4-mini":       {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_4_1_MINI_THINKING", isThinking: true},
	"grok-4-thinking":   {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_4_1_THINKING", isThinking: true},
	"grok-4-heavy":      {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_EXPERT", isThinking: true},
	"grok-4.1-mini":     {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_4_1_MINI_THINKING", isThinking: true},
	"grok-4.1-fast":     {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_FAST", isThinking: false},
	"grok-4.1-expert":   {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_EXPERT", isThinking: true},
	"grok-4.1-thinking": {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_4_1_THINKING", isThinking: true},
	"grok-4.2":          {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_420", isThinking: false},
	"grok-4.20":         {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_420", isThinking: false},
	"grok-4.20-beta":    {grokModel: "grok-4-1-thinking-1129", modelMode: "MODEL_MODE_GROK_420", isThinking: false},
}

func grokResolveModel(model string) grokModelRoute {
	if route, ok := grokModelMap[model]; ok {
		return route
	}
	log.Info("grok-web", "unmapped model, defaulting to grok-4.1-fast", "model", model)
	return grokModelMap["grok-4.1-fast"]
}

// ——— Cookie normalization (upstream utils/webCookieAuth.js) ———

// grokStripCookieInputPrefix removes the decorations a paste sometimes
// carries: a bearer prefix or a "cookie:" label.
func grokStripCookieInputPrefix(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if after, ok := strings.CutPrefix(lower, "bearer "); ok {
		_ = after
		trimmed = trimmed[len("bearer "):]
	}
	lower = strings.ToLower(trimmed)
	if after, ok := strings.CutPrefix(lower, "cookie:"); ok {
		_ = after
		trimmed = trimmed[len("cookie:"):]
	}
	return strings.TrimSpace(trimmed)
}

// grokExtractCookieValue pulls one cookie's value out of whatever the user
// pasted: a bare value, a single pair, or a full DevTools blob. "" when the
// blob does not carry the named cookie.
func grokExtractCookieValue(raw, cookieName string) string {
	trimmed := grokStripCookieInputPrefix(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, ";") {
		for _, part := range strings.Split(trimmed, ";") {
			part = strings.TrimSpace(part)
			if value, ok := strings.CutPrefix(part, cookieName+"="); ok {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	if value, ok := strings.CutPrefix(trimmed, cookieName+"="); ok {
		return value
	}
	return trimmed
}

// grokBuildCookieHeader builds the Cookie header for grok.com from whatever
// the user pasted. Always emits sso=<value>; the paired sso-rw write cookie
// and the Cloudflare cookies are forwarded when present, because Grok's
// anti-bot rejects a sso without sso-rw and Cloudflare reads cf_clearance.
func grokBuildCookieHeader(raw string) string {
	sso := grokExtractCookieValue(raw, "sso")
	if sso == "" {
		return ""
	}
	parts := []string{"sso=" + sso}
	for _, name := range []string{"sso-rw", "cf_clearance", "__cf_bm"} {
		for _, part := range strings.Split(raw, ";") {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, name+"=") {
				if value := grokExtractCookieValue(raw, name); value != "" {
					parts = append(parts, name+"="+value)
				}
				break
			}
		}
	}
	return strings.Join(parts, "; ")
}

// ——— Request identity headers ———

func grokRandomHex(bytes int) string {
	buf := make([]byte, bytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func grokRandomString(length int, alphanumeric bool) string {
	chars := "abcdefghijklmnopqrstuvwxyz"
	if alphanumeric {
		chars += "0123456789"
	}
	out := make([]byte, length)
	for i := range out {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		out[i] = chars[n.Int64()]
	}
	return string(out)
}

// grokStatsigID base64s the fake TypeError payload the site's client sends
// as x-statsig-id (upstream generateStatsigId).
func grokStatsigID() string {
	var msg string
	if i, _ := rand.Int(rand.Reader, big.NewInt(2)); i.Int64() == 0 {
		msg = fmt.Sprintf("x1:TypeError: Cannot read properties of null (reading 'children[\"%s\"]')", grokRandomString(5, true))
	} else {
		msg = fmt.Sprintf("x1:TypeError: Cannot read properties of undefined (reading '%s')", grokRandomString(10, false))
	}
	return base64.StdEncoding.EncodeToString([]byte(msg))
}

func grokUUID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	h := hex.EncodeToString(buf)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// grokTraceparent mints the W3C trace header the site's client attaches.
func grokTraceparent() string {
	return "00-" + grokRandomHex(16) + "-" + grokRandomHex(8) + "-00"
}

// grokChatHeaders builds the browser-identity header set for one chat turn.
// The order is Chrome's, and it is load-bearing: header order is part of the
// fingerprint the transport replays.
func grokChatHeaders(cookieHeader, browserID, requestID string) [][2]string {
	return [][2]string{
		{"Accept", "*/*"},
		{"Accept-Language", "en-US,en;q=0.9"},
		{"Baggage", "sentry-environment=production,sentry-release=d6add6fb0460641fd482d767a335ef72b9b6abb8,sentry-public_key=b311e0f2690c81f25e2c4cf6d4f7ce1c"},
		{"Cache-Control", "no-cache"},
		{"Content-Type", "application/json"},
		{"Origin", grokWebOrigin},
		{"Pragma", "no-cache"},
		{"Referer", grokWebOrigin + "/"},
		{"Sec-Ch-Ua", `"Chromium";v="146", "Not(A:Brand";v="24"`},
		{"Sec-Ch-Ua-Mobile", "?0"},
		{"Sec-Ch-Ua-Platform", `"macOS"`},
		{"Sec-Fetch-Dest", "empty"},
		{"Sec-Fetch-Mode", "cors"},
		{"Sec-Fetch-Site", "same-origin"},
		{"User-Agent", grokWebUserAgent},
		{"x-statsig-id", grokStatsigID()},
		{"Browser-Id", browserID},
		{"x-xai-request-id", requestID},
		{"traceparent", grokTraceparent()},
	}
}

// grokMessagePayload is the conversations/new request body. The field set is
// what the site's own client sends; several are opaque to this side but
// present on the wire.
type grokMessagePayload struct {
	Temporary                   bool           `json:"temporary"`
	ModelName                   string         `json:"modelName"`
	ModelMode                   string         `json:"modelMode,omitempty"`
	Message                     string         `json:"message"`
	FileAttachments             []any          `json:"fileAttachments"`
	ImageAttachments            []any          `json:"imageAttachments"`
	DisableSearch               bool           `json:"disableSearch"`
	EnableImageGeneration       bool           `json:"enableImageGeneration"`
	ReturnImageBytes            bool           `json:"returnImageBytes"`
	ReturnRawGrokInXaiRequest   bool           `json:"returnRawGrokInXaiRequest"`
	EnableImageStreaming        bool           `json:"enableImageStreaming"`
	ImageGenerationCount        int            `json:"imageGenerationCount"`
	ForceConcise                bool           `json:"forceConcise"`
	ToolOverrides               map[string]any `json:"toolOverrides"`
	EnableSideBySide            bool           `json:"enableSideBySide"`
	SendFinalMetadata           bool           `json:"sendFinalMetadata"`
	IsReasoning                 bool           `json:"isReasoning"`
	DisableTextFollowUps        bool           `json:"disableTextFollowUps"`
	DisableMemory               bool           `json:"disableMemory"`
	ForceSideBySide             bool           `json:"forceSideBySide"`
	IsAsyncChat                 bool           `json:"isAsyncChat"`
	DisableSelfHarmShortCircuit bool           `json:"disableSelfHarmShortCircuit"`
	DeviceEnvInfo               map[string]any `json:"deviceEnvInfo"`
	Kind                        string         `json:"kind,omitempty"`
	MediaGenInput               map[string]any `json:"mediaGenInput,omitempty"`
	ResponseMetadata            map[string]any `json:"responseMetadata,omitempty"`
}

func grokDeviceEnvInfo() map[string]any {
	return map[string]any{
		"darkModeEnabled":  false,
		"devicePixelRatio": 2,
		"screenWidth":      2056,
		"screenHeight":     1329,
		"viewportWidth":    2056,
		"viewportHeight":   1083,
	}
}

func grokChatPayload(route grokModelRoute, message string) grokMessagePayload {
	return grokMessagePayload{
		Temporary:                   true,
		ModelName:                   route.grokModel,
		ModelMode:                   route.modelMode,
		Message:                     message,
		FileAttachments:             []any{},
		ImageAttachments:            []any{},
		DisableSearch:               false,
		EnableImageGeneration:       false,
		ReturnImageBytes:            false,
		ReturnRawGrokInXaiRequest:   false,
		EnableImageStreaming:        false,
		ImageGenerationCount:        0,
		ForceConcise:                false,
		ToolOverrides:               map[string]any{},
		EnableSideBySide:            true,
		SendFinalMetadata:           true,
		IsReasoning:                 false,
		DisableTextFollowUps:        false,
		DisableMemory:               true,
		ForceSideBySide:             false,
		IsAsyncChat:                 false,
		DisableSelfHarmShortCircuit: false,
		DeviceEnvInfo:               grokDeviceEnvInfo(),
	}
}

// grokParseMessages flattens the OpenAI messages into Grok's single-message
// format for a turn without client tools: every turn is prefixed with its
// role except the last user turn, which rides bare.
func grokParseMessages(messages []any) string {
	type turn struct {
		role string
		text string
	}
	extracted := make([]turn, 0, len(messages))
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		if msg == nil {
			continue
		}
		role, _ := msg["role"].(string)
		if role == "" {
			role = "user"
		}
		if role == "developer" {
			role = "system"
		}
		text := grokExtractTextContent(msg)
		if strings.TrimSpace(text) == "" {
			continue
		}
		extracted = append(extracted, turn{role: role, text: text})
	}
	lastUserIdx := -1
	for i := len(extracted) - 1; i >= 0; i-- {
		if extracted[i].role == "user" {
			lastUserIdx = i
			break
		}
	}
	parts := make([]string, 0, len(extracted))
	for i, t := range extracted {
		if i == lastUserIdx {
			parts = append(parts, t.text)
		} else {
			parts = append(parts, t.role+": "+t.text)
		}
	}
	return strings.Join(parts, "\n\n")
}
