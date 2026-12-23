package media

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"regexp"
	"strings"

	"9router/proxy/internal/translator"
)

type probeBody struct {
	raw    []byte
	object map[string]jsontext.Value
}

func parseProbeBody(raw []byte) probeBody {
	// Cline and Clinepass wrap a non-streaming reply in {"success":true,"data":…}.
	// The wrapper carries no choices, so without unwrapping a working provider
	// reads as an empty completion.
	raw = translator.UnwrapClineEnvelope(raw)
	body := probeBody{raw: raw}
	if json.Unmarshal(raw, &body.object) != nil {
		body.object = nil
	}
	return body
}

func (b probeBody) hasEmbedding() bool {
	items, ok := b.array("data")
	if !ok {
		return false
	}
	var vectors []struct {
		Embedding []float64 `json:"embedding"`
	}
	if json.Unmarshal(items, &vectors) != nil {
		return false
	}
	return len(vectors) > 0 && len(vectors[0].Embedding) > 0
}

func (b probeBody) hasImages() bool {
	items, ok := b.array("data")
	if !ok {
		return false
	}
	var entries []struct {
		URL     string         `json:"url"`
		B64JSON jsontext.Value `json:"b64_json"`
	}
	if json.Unmarshal(items, &entries) != nil || len(entries) == 0 {
		return false
	}
	first := entries[0]
	return first.URL != "" || len(first.B64JSON) > 0
}

func (b probeBody) hasVideoJob() bool {
	if b.hasImages() {
		return true
	}
	return b.fieldString("id") != "" ||
		b.fieldString("video_url") != "" ||
		b.fieldString("url") != "" ||
		b.fieldString("status") != ""
}

func (b probeBody) hasAudio() bool {
	if b.object == nil {
		// An audio/wav body is the answer: the handler streams the recording
		// itself, so there is no JSON envelope to read a field out of.
		return len(bytes.TrimSpace(b.raw)) > 0
	}
	return b.fieldString("audio") != ""
}

func (b probeBody) hasText() bool {
	return strings.TrimSpace(b.fieldString("text")) != ""
}

func (b probeBody) hasAnswers() bool {
	for _, key := range []string{"answers", "fields", "values", "result"} {
		raw, ok := b.field(key)
		if !ok {
			continue
		}
		if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		if raw[0] == '{' {
			var obj map[string]jsontext.Value
			if json.Unmarshal(raw, &obj) == nil {
				if len(obj) > 0 {
					return true
				}
				continue
			}
		}
		return true
	}
	return false
}

func (b probeBody) errorMessage() (string, bool) {
	raw, ok := b.field("error")
	if !ok || len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", false
	}
	if msg := b.fieldString("error"); msg != "" {
		return msg, true
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message, true
	}
	return string(raw), true
}

type providerStatus struct {
	status string
	text   string
}

// providerStatusError reports a provider that answered 200 carrying a status of
// its own that is not success — a gateway in front of it reporting the upstream
// failure without changing the status line.
func (b probeBody) providerStatusError() (providerStatus, bool) {
	status := b.fieldString("status")
	switch status {
	case "", "200", "0":
		return providerStatus{}, false
	}
	for _, key := range []string{"msg", "message"} {
		if msg := b.fieldString(key); msg != "" {
			return providerStatus{status: status, text: msg}, true
		}
	}
	return providerStatus{}, false
}

func (b probeBody) field(key string) (jsontext.Value, bool) {
	if b.object == nil {
		return nil, false
	}
	raw, ok := b.object[key]
	return raw, ok
}

func (b probeBody) fieldString(key string) string {
	raw, ok := b.field(key)
	if !ok {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

type probeChoice struct {
	content      string
	reasoning    string
	toolCalls    []jsontext.Value
	finishReason string
}

func (b probeBody) firstChoice() (probeChoice, bool) {
	choices, ok := b.array("choices")
	if !ok {
		return probeChoice{}, false
	}
	var items []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content          any              `json:"content"`
			Reasoning        jsontext.Value   `json:"reasoning"`
			ReasoningContent jsontext.Value   `json:"reasoning_content"`
			Thinking         jsontext.Value   `json:"thinking"`
			ThinkingContent  jsontext.Value   `json:"thinking_content"`
			ToolCalls        []jsontext.Value `json:"tool_calls"`
		} `json:"message"`
	}
	if json.Unmarshal(choices, &items) != nil || len(items) == 0 {
		return probeChoice{}, false
	}

	first := items[0]
	choice := probeChoice{
		finishReason: first.FinishReason,
		content:      probeText(first.Message.Content),
		toolCalls:    first.Message.ToolCalls,
	}
	for _, raw := range []jsontext.Value{
		first.Message.Reasoning,
		first.Message.ReasoningContent,
		first.Message.Thinking,
		first.Message.ThinkingContent,
	} {
		if text := jsonTextString(raw); text != "" {
			choice.reasoning = text
			break
		}
	}
	return choice, true
}

func jsonTextString(raw jsontext.Value) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func (c probeChoice) reasoningOnly() bool {
	return c.reasoning != "" && strings.TrimSpace(c.content) == "" && len(c.toolCalls) == 0
}

func probeText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var text strings.Builder
		for _, block := range v {
			m, ok := block.(map[string]any)
			if !ok {
				continue
			}
			if str, ok := m["text"].(string); ok {
				text.WriteString(str)
			}
		}
		return text.String()
	}
	return ""
}

func (b probeBody) array(key string) (jsontext.Value, bool) {
	raw, ok := b.field(key)
	if !ok || len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	return raw, true
}

// probeErrorText picks the most specific message out of an error payload: the
// gateway's {"error":{"message":…}} envelope first, then the flatter shapes a
// provider or a proxied error page produces, and the raw body last. Raw HTML
// error pages (upstream 4xx/5xx or a proxied Cloudflare/WAF page) are collapsed
// to plain text so the dashboard never renders a '<!DOCTYPE html>' chip.
func probeErrorText(raw []byte, parsed probeBody) string {
	if msg, ok := parsed.errorMessage(); ok {
		return msg
	}
	for _, key := range []string{"msg", "message", "detail"} {
		if msg := parsed.fieldString(key); msg != "" {
			return msg
		}
	}
	return sanitizeHTMLBody(strings.TrimSpace(string(raw)))
}

func sanitizeHTMLBody(s string) string {
	if !looksLikeHTML(s) {
		return s
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "cloudflare") && strings.Contains(lower, "attention required") {
		return "Cloudflare WAF challenge (Attention Required!)"
	}
	if title := extractTitle(s); title != "" {
		return title
	}
	return stripTags(s)
}

func looksLikeHTML(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html")
}

func extractTitle(s string) string {
	lower := strings.ToLower(s)
	const open = "<title>"
	start := strings.Index(lower, open)
	if start == -1 {
		return ""
	}
	start += len(open)
	end := strings.Index(lower[start:], "</title>")
	if end == -1 {
		return ""
	}
	return strings.TrimSpace(s[start : start+end])
}

var htmlTag = regexp.MustCompile(`<[^>]*>`)

func stripTags(s string) string {
	return strings.Join(strings.Fields(htmlTag.ReplaceAllString(s, " ")), " ")
}

func probeDetail(detail string) string {
	detail = truncateDetail(detail, probeTextLimit)
	if detail == "" {
		return ""
	}
	return ": " + detail
}

func truncateDetail(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}
